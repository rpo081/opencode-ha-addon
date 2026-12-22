package addon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"time"

	"opencode-ha/web"
)

const (
	// AddonVersion is the version reported by the status API and user agent.
	// Keep it in sync with config.yaml.
	AddonVersion = "1.0.0"

	addonPath = "/_opencode"
)

// serviceWorkerPassthrough replaces OpenCode's caching service worker when the
// web app is served through the add-on. It has no fetch handler, so every
// request goes straight to the add-on and repair/offline pages stay visible.
const serviceWorkerPassthrough = `// Served by the OpenCode Home Assistant add-on.
// OpenCode's caching service worker is disabled behind Home Assistant ingress
// so that the add-on's connection, repair, and offline pages always win.
self.addEventListener("install", () => {
  self.skipWaiting();
});
self.addEventListener("activate", (event) => {
  event.waitUntil((async () => {
    try {
      const keys = await caches.keys();
      await Promise.all(keys.filter((key) => key.startsWith("rune-v2")).map((key) => caches.delete(key)));
    } catch (_) {}
    try {
      await self.clients.claim();
    } catch (_) {}
  })());
});
`

// Config configures a Server. Store and Upstream are required.
type Config struct {
	Store      *Store
	Upstream   *UpstreamClient
	Logger     *slog.Logger
	AllowedIPs []netip.Addr // extra client IPs besides loopback and 172.30.32.2
	Now        func() time.Time
}

// Server is the HTTP handler of the add-on: setup API, embedded pages, and
// the authenticated reverse proxy to the paired OpenCode server.
type Server struct {
	store    *Store
	upstream *UpstreamClient
	proxy    *reverseProxy
	logger   *slog.Logger
	now      func() time.Time
	allowed  map[netip.Addr]struct{}
}

// NewServer constructs the add-on HTTP handler.
func NewServer(cfg Config) *Server {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	allowed := map[netip.Addr]struct{}{
		netip.MustParseAddr("172.30.32.2"): {},
	}
	for _, addr := range cfg.AllowedIPs {
		allowed[addr.Unmap()] = struct{}{}
	}
	s := &Server{
		store:    cfg.Store,
		upstream: cfg.Upstream,
		logger:   logger,
		now:      now,
		allowed:  allowed,
	}
	s.proxy = newReverseProxy(s)
	return s
}

// ServeHTTP only accepts connections from the Supervisor, loopback, and
// explicitly configured addresses. The add-on publishes no port, so normal
// installations only ever see Supervisor traffic.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.clientAllowed(r.RemoteAddr) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	switch {
	case r.URL.Path == addonPath || strings.HasPrefix(r.URL.Path, addonPath+"/"):
		s.serveAddon(w, r)
	default:
		s.serveApp(w, r)
	}
}

func (s *Server) clientAllowed(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() {
		return true
	}
	_, ok := s.allowed[addr]
	return ok
}

func (s *Server) serveAddon(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch p {
	case addonPath, addonPath + "/", addonPath + "/setup":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeMethodNotAllowed(w, "GET, HEAD")
			return
		}
		s.serveSetupPage(w, r)
	case addonPath + "/api/status":
		if r.Method != http.MethodGet {
			writeMethodNotAllowed(w, "GET")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": s.publicStatus()})
	case addonPath + "/api/connect":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, "POST")
			return
		}
		s.handleConnect(w, r)
	case addonPath + "/api/disconnect":
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, "POST")
			return
		}
		s.handleDisconnect(w, r)
	case addonPath + "/embed.js":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeMethodNotAllowed(w, "GET, HEAD")
			return
		}
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(web.EmbedJS())
		}
	case addonPath + "/healthz":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeMethodNotAllowed(w, "GET, HEAD")
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, "ok\n")
		}
	default:
		writeJSONError(w, http.StatusNotFound, "not_found", "Unknown add-on endpoint.")
	}
}

func (s *Server) serveSetupPage(w http.ResponseWriter, r *http.Request) {
	writeSetupPage(w, r, externalPrefix(r), http.StatusOK)
}

func (s *Server) serveApp(w http.ResponseWriter, r *http.Request) {
	conn := s.store.Snapshot()
	if conn == nil {
		if isNavigationRequest(r) {
			s.serveSetupPage(w, r)
			return
		}
		writeJSONErrorDetail(w, http.StatusUnauthorized, "not_paired", "No OpenCode server is paired yet.", externalPrefix(r)+addonPath+"/")
		return
	}
	if conn.NeedsRepair {
		if isNavigationRequest(r) {
			s.serveSetupPage(w, r)
			return
		}
		writeJSONError(w, http.StatusUnauthorized, "needs_repair", "The OpenCode server rejected the stored connection. Pair again.")
		return
	}
	// The upstream web app registers a service worker that caches the shell
	// and serves it whenever the network returns a non-2xx response. Under
	// Home Assistant ingress that would hide the add-on's repair and offline
	// pages. Serve a handler-less replacement instead: it takes over from any
	// older caching worker, clears its caches, and then gets out of the way of
	// every network request without causing a console error.
	if r.URL.Path == "/sw.js" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, serviceWorkerPassthrough)
		}
		return
	}
	base, err := url.Parse(conn.BaseURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		s.logger.Error("stored connection has an invalid server URL", "base_url", conn.BaseURL)
		writeJSONError(w, http.StatusInternalServerError, "invalid_state", "The stored server URL is invalid. Pair again.")
		return
	}
	pc := &proxyRequest{
		conn:     conn,
		base:     base,
		prefix:   externalPrefix(r),
		path:     r.URL.Path,
		navigate: isNavigationRequest(r),
	}
	ctx := context.WithValue(r.Context(), proxyContextKey{}, pc)
	s.proxy.ServeHTTP(w, r.WithContext(ctx))
}

type connectRequest struct {
	Mode      string `json:"mode"`
	ServerURL string `json:"server_url"`
	Pairing   string `json:"pairing"`
	Password  string `json:"password"`
}

func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	if !validAddonPost(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxControlBody)
	var req connectRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "The request body is not valid JSON.")
		return
	}
	if err := ensureJSONEOF(dec); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "The request body contains unexpected data.")
		return
	}

	var (
		target   PairTarget
		baseURL  string
		secret   string
		authMode string
		info     ServerInfo
		cerr     *ConnectError
	)

	switch req.Mode {
	case "pair":
		target, cerr = ResolvePairTarget(req.ServerURL, req.Pairing)
		if cerr != nil {
			s.failConnect(w, cerr, "")
			return
		}
		baseURL = target.ServerURL
		authMode = "pair"

		redeemCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		secret, cerr = s.upstream.RedeemPairCode(redeemCtx, baseURL, target.Code)
		cancel()
		if cerr != nil {
			s.failConnect(w, cerr, baseURL)
			return
		}
	case "password":
		baseURL, _, cerr = NormalizeServerURL(req.ServerURL)
		if cerr != nil {
			s.failConnect(w, cerr, "")
			return
		}
		if !validSecret(req.Password) {
			s.failConnect(w, connectErr("invalid_request", "Enter the server password."), baseURL)
			return
		}
		secret = req.Password
		authMode = "password"
	default:
		s.failConnect(w, connectErr("invalid_request", "Unknown connection mode."), "")
		return
	}

	infoCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	info, cerr = s.upstream.FetchInfo(infoCtx, baseURL, secret)
	cancel()
	if cerr != nil {
		s.failConnect(w, cerr, baseURL)
		return
	}

	uiCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	cerr = s.upstream.CheckWebUI(uiCtx, baseURL, secret)
	cancel()
	if cerr != nil {
		s.failConnect(w, cerr, baseURL)
		return
	}

	if _, err := s.store.SetConnection(baseURL, authMode, secret, info, s.now()); err != nil {
		s.logger.Error("could not persist connection", "base_url", baseURL, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "server_error", "The connection could not be saved in the add-on data directory.")
		return
	}
	s.logger.Info("connected to OpenCode server", "base_url", baseURL, "auth_mode", authMode, "server_version", info.Version)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": s.publicStatus()})
}

func (s *Server) failConnect(w http.ResponseWriter, cerr *ConnectError, baseURL string) {
	status := http.StatusBadRequest
	switch cerr.Code {
	case "upstream_unreachable", "upstream_tls":
		status = http.StatusBadGateway
	case "upstream_timeout":
		status = http.StatusGatewayTimeout
	case "server_error":
		status = http.StatusInternalServerError
	}
	if baseURL != "" {
		s.logger.Warn("connection attempt failed", "base_url", baseURL, "code", cerr.Code, "detail", cerr.Detail)
	} else {
		s.logger.Warn("connection attempt failed", "code", cerr.Code)
	}
	writeJSON(w, status, map[string]any{
		"ok": false,
		"error": map[string]any{
			"code":    cerr.Code,
			"message": cerr.Message,
			"detail":  cerr.Detail,
		},
	})
}

func (s *Server) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	if !validAddonPost(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxControlBody)
	var body struct{}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSONError(w, http.StatusBadRequest, "invalid_request", "The request body is not valid JSON.")
		return
	}
	if err := s.store.Clear(); err != nil {
		s.logger.Error("could not clear connection", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "server_error", "The stored connection could not be removed.")
		return
	}
	s.logger.Info("disconnected from OpenCode server")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": s.publicStatus()})
}

type publicStatus struct {
	Paired       bool        `json:"paired"`
	NeedsRepair  bool        `json:"needs_repair,omitempty"`
	RepairReason string      `json:"repair_reason,omitempty"`
	ServerURL    string      `json:"server_url,omitempty"`
	AuthMode     string      `json:"auth_mode,omitempty"`
	PairedAt     string      `json:"paired_at,omitempty"`
	Server       *ServerInfo `json:"server,omitempty"`
	AddonVersion string      `json:"addon_version"`
}

func (s *Server) publicStatus() publicStatus {
	out := publicStatus{AddonVersion: AddonVersion}
	conn := s.store.Snapshot()
	if conn == nil {
		return out
	}
	out.Paired = true
	out.NeedsRepair = conn.NeedsRepair
	out.RepairReason = conn.RepairReason
	out.ServerURL = conn.BaseURL
	out.AuthMode = conn.AuthMode
	out.PairedAt = conn.PairedAt.UTC().Format(time.RFC3339)
	info := conn.Server
	info.URLs = append([]string(nil), conn.Server.URLs...)
	out.Server = &info
	return out
}

func validAddonPost(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("X-OpenCode-Addon") != "1" {
		writeJSONError(w, http.StatusForbidden, "forbidden", "Missing add-on request header.")
		return false
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeJSONError(w, http.StatusUnsupportedMediaType, "invalid_request", "Expected application/json.")
		return false
	}
	return true
}

func ensureJSONEOF(dec *json.Decoder) error {
	var extra any
	err := dec.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err == nil {
		return errors.New("unexpected trailing JSON value")
	}
	return err
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		http.Error(w, `{"ok":false,"error":{"code":"server_error","message":"Encoding failed."}}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"ok":    false,
		"error": map[string]any{"code": code, "message": message},
	})
}

func writeJSONErrorDetail(w http.ResponseWriter, status int, code, message, detail string) {
	writeJSON(w, status, map[string]any{
		"ok":    false,
		"error": map[string]any{"code": code, "message": message, "detail": detail},
	})
}

func writeMethodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed.")
}

func isNavigationRequest(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

// externalPrefix returns the path under which Home Assistant exposes this
// add-on, as reported by the Supervisor. It is used only to build links and
// redirects that point back into the add-on, never for upstream requests.
func externalPrefix(r *http.Request) string {
	raw := r.Header.Get("X-Forwarded-Prefix")
	if raw == "" {
		raw = r.Header.Get("X-Ingress-Path")
	}
	if raw == "" {
		return ""
	}
	if i := strings.IndexByte(raw, ','); i >= 0 {
		raw = raw[:i]
	}
	raw = strings.TrimSpace(raw)
	if len(raw) == 0 || len(raw) > 512 || raw[0] != '/' || strings.Contains(raw, "..") {
		return ""
	}
	for _, c := range raw {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '/', c == '-', c == '_', c == '.', c == '~':
		default:
			return ""
		}
	}
	clean := path.Clean(raw)
	if clean == "/" || clean == "." || !strings.HasPrefix(clean, "/") {
		return ""
	}
	return clean
}
