package addon

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"html"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"opencode-ha/web"
)

type proxyContextKey struct{}

var errUpstreamAuth = errors.New("upstream rejected the stored credentials")

// proxyRequest is the immutable per-request snapshot handed to the reverse
// proxy callbacks.
type proxyRequest struct {
	conn     *Connection
	base     *url.URL
	prefix   string
	path     string
	navigate bool
}

func proxyRequestFrom(ctx context.Context) *proxyRequest {
	pc, _ := ctx.Value(proxyContextKey{}).(*proxyRequest)
	return pc
}

// isAppDocument reports whether the incoming path belongs to the OpenCode web
// app shell rather than an API route (artifact previews live under /api and
// may also be loaded as HTML documents in iframes).
func (pc *proxyRequest) isAppDocument() bool {
	return !strings.HasPrefix(pc.path, "/api/") && !strings.HasPrefix(pc.path, "/auth/") && pc.path != "/openapi.json"
}

type reverseProxy struct {
	*httputil.ReverseProxy
	server *Server
}

func newReverseProxy(s *Server) *reverseProxy {
	rp := &reverseProxy{server: s}
	rp.ReverseProxy = &httputil.ReverseProxy{
		Rewrite:        rp.rewrite,
		ModifyResponse: rp.modifyResponse,
		ErrorHandler:   rp.errorHandler,
		// Flush every write immediately so SSE event streams and terminal
		// WebSockets never sit in proxy buffers.
		FlushInterval: -1,
		Transport:     s.upstream.Transport(),
		ErrorLog:      log.New(&slogWriter{logger: s.logger}, "", 0),
	}
	return rp
}

type slogWriter struct {
	logger *slog.Logger
}

func (w *slogWriter) Write(p []byte) (int, error) {
	// Do not log the raw message: net/http may include request URLs (and thus
	// short-lived tickets) in proxy errors. ErrorHandler logs sanitized context.
	if len(p) > 0 {
		w.logger.Debug("reverse proxy internal error")
	}
	return len(p), nil
}

func (rp *reverseProxy) rewrite(pr *httputil.ProxyRequest) {
	pc := proxyRequestFrom(pr.In.Context())
	if pc == nil {
		return
	}
	in, out := pr.In, pr.Out

	out.URL.Scheme = pc.base.Scheme
	out.URL.Host = pc.base.Host
	out.URL.Path, out.URL.RawPath = joinTargetPath(pc.base, in.URL)
	out.URL.RawQuery = in.URL.RawQuery
	out.URL.ForceQuery = in.URL.ForceQuery
	out.URL.Fragment = ""
	out.Host = pc.base.Host

	// Never hand browser cookies, Home Assistant session material, or add-on
	// credentials to the upstream server.
	for _, name := range []string{
		"Cookie",
		"Authorization",
		"Proxy-Authorization",
		"X-Forwarded-Prefix",
		"X-Ingress-Path",
		"X-Forwarded-For",
		"X-Forwarded-Host",
		"X-Forwarded-Proto",
		"X-Real-Ip",
	} {
		out.Header.Del(name)
	}
	for name := range out.Header {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "x-remote-user-") ||
			strings.HasPrefix(lower, "x-ingress-") ||
			strings.HasPrefix(lower, "x-hass-") ||
			strings.HasPrefix(lower, "x-supervisor-") {
			out.Header.Del(name)
		}
	}

	out.Header.Set("Authorization", basicAuthHeader(pc.conn.Secret))

	upstreamOrigin := pc.base.Scheme + "://" + pc.base.Host
	if out.Header.Get("Origin") != "" {
		out.Header.Set("Origin", upstreamOrigin)
	}
	if out.Header.Get("Referer") != "" {
		out.Header.Set("Referer", upstreamOrigin+out.URL.EscapedPath())
	}
	if out.Header.Get("Sec-Fetch-Site") != "" {
		out.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	// Ask for the app document uncompressed so the manage tab can be injected
	// without a Brotli decoder. Assets keep the browser's Accept-Encoding, so
	// only the small HTML shell is affected.
	if pc.navigate && pc.isAppDocument() {
		out.Header.Set("Accept-Encoding", "identity")
	}
	pr.SetXForwarded()
}

func joinTargetPath(base *url.URL, in *url.URL) (string, string) {
	basePath := strings.TrimSuffix(base.Path, "/")
	inPath := in.Path
	if inPath == "" {
		inPath = "/"
	}
	joined := basePath + inPath

	raw := ""
	if in.RawPath != "" {
		baseEsc := strings.TrimSuffix(base.EscapedPath(), "/")
		if basePath == "" {
			baseEsc = ""
		}
		candidate := baseEsc + in.RawPath
		if unescaped, err := url.PathUnescape(candidate); err == nil && unescaped == joined {
			raw = candidate
		}
	}
	return joined, raw
}

func (rp *reverseProxy) modifyResponse(resp *http.Response) error {
	pc := proxyRequestFrom(resp.Request.Context())
	if pc == nil {
		return nil
	}
	if resp.StatusCode == http.StatusUnauthorized {
		_ = resp.Body.Close()
		return errUpstreamAuth
	}

	h := resp.Header
	// These headers would either leak upstream state to the Home Assistant
	// origin, trigger browser credential prompts, or wipe Home Assistant site
	// data. Upstream redirects are rewritten below.
	for _, name := range []string{
		"Set-Cookie",
		"Strict-Transport-Security",
		"Alt-Svc",
		"Clear-Site-Data",
		"WWW-Authenticate",
		"Proxy-Authenticate",
		"X-Frame-Options",
	} {
		h.Del(name)
	}
	for _, name := range []string{"Content-Security-Policy", "Content-Security-Policy-Report-Only"} {
		values := h.Values(name)
		if len(values) == 0 {
			continue
		}
		h.Del(name)
		for _, value := range values {
			if cleaned := stripFrameAncestors(value); cleaned != "" {
				h.Add(name, cleaned)
			}
		}
	}
	if loc := h.Get("Location"); loc != "" {
		h.Set("Location", rewriteLocation(loc, pc))
	}
	if loc := h.Get("Content-Location"); loc != "" {
		h.Set("Content-Location", rewriteLocation(loc, pc))
	}
	if refresh := h.Get("Refresh"); refresh != "" {
		h.Set("Refresh", rewriteRefresh(refresh, pc))
	}

	// Add a small connection-manager tab to real document navigations. The
	// upstream UI has no notion of the add-on, so without it users could not
	// reach disconnect/re-pair once the app is open. Non-navigation and API
	// responses are never touched.
	if pc.navigate && pc.isAppDocument() && resp.StatusCode == http.StatusOK && resp.Request.Method == http.MethodGet &&
		strings.HasPrefix(strings.ToLower(h.Get("Content-Type")), "text/html") {
		if err := injectManageButton(resp, pc); err != nil {
			return err
		}
	}
	return nil
}

const maxHTMLBytes = 8 << 20

type multiReadCloser struct {
	io.Reader
	io.Closer
}

// injectManageButton inserts a same-origin script before </body> (or </html>).
// It buffers only HTML documents (never assets or API responses) and handles
// identity and gzip encodings. Anything unexpected leaves the original
// response untouched.
func injectManageButton(resp *http.Response, pc *proxyRequest) error {
	encoding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	if encoding != "" && encoding != "identity" && encoding != "gzip" {
		return nil
	}

	originalBody := resp.Body
	raw, err := io.ReadAll(io.LimitReader(originalBody, maxHTMLBytes+1))
	if err != nil {
		_ = originalBody.Close()
		return err
	}
	if len(raw) > maxHTMLBytes {
		// Too large to rewrite: forward the already-read prefix followed by the
		// untouched remainder so the client still receives the complete body.
		resp.Body = &multiReadCloser{Reader: io.MultiReader(bytes.NewReader(raw), originalBody), Closer: originalBody}
		return nil
	}
	_ = originalBody.Close()
	restore := func() {
		resp.Body = io.NopCloser(bytes.NewReader(raw))
	}

	document := raw
	if encoding == "gzip" {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			restore()
			return nil
		}
		data, readErr := io.ReadAll(io.LimitReader(zr, maxHTMLBytes+1))
		closeErr := zr.Close()
		if readErr != nil || closeErr != nil || len(data) > maxHTMLBytes {
			restore()
			return nil
		}
		document = data
	}

	lower := strings.ToLower(string(document))
	idx := strings.LastIndex(lower, "</html")
	if idx < 0 {
		restore()
		return nil
	}
	// Prefer the end of the body so the document keeps its normal structure.
	if bodyIdx := strings.LastIndex(lower, "</body"); bodyIdx >= 0 && bodyIdx < idx {
		idx = bodyIdx
	}

	src := pc.prefix + addonPath + "/embed.js"
	tag := `<script src="` + html.EscapeString(src) + `" defer data-opencode-addon="manage"></script>`
	modified := make([]byte, 0, len(document)+len(tag))
	modified = append(modified, document[:idx]...)
	modified = append(modified, tag...)
	modified = append(modified, document[idx:]...)

	resp.Body = io.NopCloser(bytes.NewReader(modified))
	resp.ContentLength = int64(len(modified))
	resp.TransferEncoding = nil
	resp.Header.Set("Content-Length", strconv.Itoa(len(modified)))
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("ETag")
	resp.Header.Del("Last-Modified")
	resp.Header.Del("Content-MD5")
	resp.Header.Del("Digest")
	return nil
}

func (rp *reverseProxy) errorHandler(w http.ResponseWriter, r *http.Request, err error) {
	pc := proxyRequestFrom(r.Context())
	if errors.Is(err, errUpstreamAuth) {
		if pc == nil {
			return
		}
		if r.Context().Err() != nil {
			return
		}
		changed, saveErr := rp.server.store.MarkRepair(pc.conn.Generation, "rejected")
		if saveErr != nil {
			rp.server.logger.Error("could not persist repair state", "base_url", pc.conn.BaseURL, "error", saveErr)
		}
		if changed {
			rp.server.logger.Warn("OpenCode server rejected the stored credentials; pairing must be renewed", "base_url", pc.conn.BaseURL)
		}
		if pc.navigate {
			writeSetupPage(w, r, pc.prefix, http.StatusOK)
		} else {
			writeJSONError(w, http.StatusUnauthorized, "needs_repair", "The OpenCode server rejected the stored connection. Pair again.")
		}
		return
	}

	if r.Context().Err() != nil || errors.Is(err, context.Canceled) {
		return
	}

	cause := rootCause(err)
	timeout := false
	var netErr net.Error
	if errors.As(cause, &netErr) && netErr.Timeout() {
		timeout = true
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		timeout = true
	}

	attrs := []any{"method", r.Method, "path", r.URL.Path, "error", cause.Error()}
	if pc != nil {
		attrs = append(attrs, "base_url", pc.conn.BaseURL)
	}
	rp.server.logger.Warn("upstream request failed", attrs...)

	status := http.StatusBadGateway
	code := "upstream_unreachable"
	if timeout {
		status = http.StatusGatewayTimeout
		code = "upstream_timeout"
	}
	if pc != nil && pc.navigate {
		writeOfflinePage(w, r, pc.prefix, pc.conn.BaseURL, status)
		return
	}
	writeJSONError(w, status, code, "The paired OpenCode server could not be reached.")
}

func webSetupPage(prefix string) []byte {
	return web.Setup(prefix+addonPath, prefix+"/")
}

func webOfflinePage(prefix, serverURL string) []byte {
	return web.Offline(prefix+addonPath, prefix+"/", serverURL)
}

func writeSetupPage(w http.ResponseWriter, r *http.Request, prefix string, status int) {
	body := webSetupPage(prefix)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func writeOfflinePage(w http.ResponseWriter, r *http.Request, prefix, serverURL string, status int) {
	body := webOfflinePage(prefix, serverURL)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// stripFrameAncestors removes only the frame-ancestors directive from a CSP,
// because Home Assistant embeds the proxied app in an ingress iframe while the
// rest of the upstream policy stays intact.
func stripFrameAncestors(csp string) string {
	parts := strings.Split(csp, ";")
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if lower == "frame-ancestors" || strings.HasPrefix(lower, "frame-ancestors ") || strings.HasPrefix(lower, "frame-ancestors\t") {
			continue
		}
		kept = append(kept, trimmed)
	}
	return strings.Join(kept, "; ")
}

func mapUpstreamPath(escapedPath, baseEscapedPath string) string {
	if escapedPath == "" {
		escapedPath = "/"
	}
	if baseEscapedPath == "" {
		return escapedPath
	}
	if escapedPath == baseEscapedPath {
		return "/"
	}
	if strings.HasPrefix(escapedPath, baseEscapedPath+"/") {
		return strings.TrimPrefix(escapedPath, baseEscapedPath)
	}
	return escapedPath
}

func buildExternalPath(prefix, escapedPath, rawQuery string, forceQuery bool, escapedFragment string) string {
	if escapedPath == "" {
		escapedPath = "/"
	}
	if !strings.HasPrefix(escapedPath, "/") {
		escapedPath = "/" + escapedPath
	}
	out := prefix + escapedPath
	if rawQuery != "" || forceQuery {
		out += "?" + rawQuery
	}
	if escapedFragment != "" {
		out += "#" + escapedFragment
	}
	return out
}

// rewriteLocation maps redirects from the upstream origin and base path back
// onto the add-on's externally visible ingress path. External redirects are
// left untouched.
func rewriteLocation(location string, pc *proxyRequest) string {
	if location == "" || pc == nil {
		return location
	}
	u, err := url.Parse(location)
	if err != nil {
		return location
	}
	base := pc.base

	switch {
	case u.IsAbs():
		if !strings.EqualFold(u.Scheme, base.Scheme) || !strings.EqualFold(u.Host, base.Host) {
			return location
		}
		mapped := mapUpstreamPath(u.EscapedPath(), strings.TrimSuffix(base.EscapedPath(), "/"))
		return buildExternalPath(pc.prefix, mapped, u.RawQuery, u.ForceQuery, u.EscapedFragment())
	case u.Host != "":
		// Protocol-relative URL (//host/path).
		if !strings.EqualFold(u.Host, base.Host) {
			return location
		}
		mapped := mapUpstreamPath(u.EscapedPath(), strings.TrimSuffix(base.EscapedPath(), "/"))
		return buildExternalPath(pc.prefix, mapped, u.RawQuery, u.ForceQuery, u.EscapedFragment())
	case strings.HasPrefix(location, "/"):
		mapped := mapUpstreamPath(u.EscapedPath(), strings.TrimSuffix(base.EscapedPath(), "/"))
		return buildExternalPath(pc.prefix, mapped, u.RawQuery, u.ForceQuery, u.EscapedFragment())
	default:
		// Relative references and query/fragment-only redirects already
		// resolve against the current ingress URL in the browser.
		return location
	}
}

var refreshURLPattern = regexp.MustCompile(`(?is)^(.*?url\s*=\s*)(.+)$`)

func rewriteRefresh(refresh string, pc *proxyRequest) string {
	m := refreshURLPattern.FindStringSubmatch(refresh)
	if m == nil {
		return refresh
	}
	prefix, target := m[1], strings.TrimSpace(m[2])
	quote := ""
	if len(target) >= 2 && (target[0] == '"' || target[0] == '\'') && target[len(target)-1] == target[0] {
		quote = string(target[0])
		target = target[1 : len(target)-1]
	}
	return prefix + quote + rewriteLocation(target, pc) + quote
}
