package addon

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newPairedTestServer(t *testing.T, baseURL, secret string) (*Server, *Store, *httptest.Server) {
	t.Helper()
	srv, store, _ := newTestServer(t)
	if _, err := store.SetConnection(baseURL, "pair", secret, ServerInfo{Version: "2.6.7"}, time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	addon := httptest.NewServer(srv)
	t.Cleanup(addon.Close)
	return srv, store, addon
}

func noRedirectClient() *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type upstreamCapture struct {
	Method   string
	Path     string
	RawPath  string
	RawQuery string
	Host     string
	Headers  http.Header
	Cookies  int
}

func TestProxyInjectsAuthAndStripsBrowserData(t *testing.T) {
	captured := make(chan upstreamCapture, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured <- upstreamCapture{
			Method: r.Method, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery,
			Host: r.Host, Headers: r.Header.Clone(), Cookies: len(r.Cookies()),
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	_, _, addon := newPairedTestServer(t, upstream.URL+"/base", "pair-secret")

	req, err := http.NewRequest(http.MethodGet, addon.URL+"/api/echo?x=1&y=2", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Basic YXR0YWNrZXI6YXR0YWNrZXI=")
	req.Header.Set("Cookie", "hassio_hass_session=HA-SECRET; ingress_session=abc")
	req.Header.Set("Origin", "http://ha.local:8123")
	req.Header.Set("Referer", "http://ha.local:8123/api/hassio_ingress/TOK/")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Forwarded-Prefix", "/api/hassio_ingress/TOK")
	req.Header.Set("X-Ingress-Path", "/api/hassio_ingress/TOK")
	req.Header.Set("X-Remote-User-Id", "ha-user-123")
	req.Header.Set("X-Remote-User-Name", "alice")
	req.Header.Set("X-Remote-User-Display-Name", "Alice")
	req.Header.Set("X-Hass-Source", "hass")
	req.Header.Set("X-Supervisor-Token", "supervisor-secret")
	req.Header.Set("X-Custom", "keep-me")

	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatalf("request through proxy: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	got := <-captured
	if got.Method != http.MethodGet || got.Path != "/base/api/echo" || got.RawQuery != "x=1&y=2" {
		t.Fatalf("upstream request line = %s %s?%s", got.Method, got.Path, got.RawQuery)
	}
	if got.Headers.Get("Authorization") != basicAuthHeader("pair-secret") {
		t.Fatalf("upstream Authorization = %q", got.Headers.Get("Authorization"))
	}
	if got.Cookies != 0 || got.Headers.Get("Cookie") != "" {
		t.Fatalf("cookies leaked upstream: %q", got.Headers.Get("Cookie"))
	}
	for _, name := range []string{
		"X-Ingress-Path", "X-Forwarded-Prefix", "X-Real-Ip",
		"X-Remote-User-Id", "X-Remote-User-Name", "X-Remote-User-Display-Name",
		"X-Hass-Source", "X-Supervisor-Token",
	} {
		if v := got.Headers.Get(name); v != "" {
			t.Errorf("upstream received stripped header %s=%q", name, v)
		}
	}
	if got.Headers.Get("X-Custom") != "keep-me" {
		t.Errorf("ordinary custom header was lost: %q", got.Headers.Get("X-Custom"))
	}

	origin := strings.TrimSuffix(upstream.URL, "/")
	if got.Host != strings.TrimPrefix(origin, "http://") {
		t.Errorf("upstream Host = %q, want %q", got.Host, strings.TrimPrefix(origin, "http://"))
	}
	if got.Headers.Get("Origin") != origin {
		t.Errorf("upstream Origin = %q, want %q", got.Headers.Get("Origin"), origin)
	}
	if got.Headers.Get("Referer") != origin+"/base/api/echo" {
		t.Errorf("upstream Referer = %q", got.Headers.Get("Referer"))
	}
	if got.Headers.Get("Sec-Fetch-Site") != "same-origin" {
		t.Errorf("upstream Sec-Fetch-Site = %q", got.Headers.Get("Sec-Fetch-Site"))
	}
	if got.Headers.Get("X-Forwarded-For") == "" {
		t.Errorf("upstream X-Forwarded-For missing")
	}
}

func TestProxyResponseHeaderAndRedirectRewriting(t *testing.T) {
	var upstreamURL string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/base/headers":
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Set-Cookie", "opencode-session=secret; Path=/; HttpOnly")
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
			w.Header().Set("Alt-Svc", `h3=":443"`)
			w.Header().Set("Clear-Site-Data", `"*"`)
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("WWW-Authenticate", `Basic realm="upstream"`)
			w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; img-src data:")
			w.Header().Set("Content-Security-Policy-Report-Only", "frame-ancestors https://evil.example")
			w.Header().Set("X-Upstream-Keep", "yes")
			_, _ = w.Write([]byte("ok"))
		case "/base/redirect-root":
			http.Redirect(w, r, "/foo?x=1", http.StatusFound)
		case "/base/redirect-abs":
			http.Redirect(w, r, upstreamURL+"/base/bar?y=2#frag", http.StatusTemporaryRedirect)
		case "/base/redirect-proto":
			w.Header().Set("Location", "//"+strings.TrimPrefix(upstreamURL, "http://")+"/base/proto?p=1")
			w.WriteHeader(http.StatusFound)
		case "/base/redirect-external":
			http.Redirect(w, r, "https://idp.example/auth?q=1", http.StatusFound)
		case "/base/redirect-rel":
			// Write the header directly: http.Redirect would resolve it to an
			// absolute path before it reaches the proxy.
			w.Header().Set("Location", "next?z=3")
			w.WriteHeader(http.StatusFound)
		case "/base/redirect-base":
			http.Redirect(w, r, upstreamURL+"/base/", http.StatusFound)
		case "/base/redirect-outside-base":
			http.Redirect(w, r, "/other", http.StatusFound)
		case "/base/refresh":
			w.Header().Set("Refresh", "0; url=/baz?q=1")
			_, _ = w.Write([]byte("refreshing"))
		case "/base/content-location":
			w.Header().Set("Content-Location", "/base/doc.txt")
			_, _ = w.Write([]byte("doc"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	upstreamURL = upstream.URL

	_, _, addon := newPairedTestServer(t, upstream.URL+"/base", "secret")
	client := noRedirectClient()
	const prefix = "/api/hassio_ingress/TOK"
	withPrefix := func(path string) string {
		req, _ := http.NewRequest(http.MethodGet, addon.URL+path, nil)
		req.Header.Set("X-Forwarded-Prefix", prefix)
		req.Header.Set("Accept", "text/html")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp.Header.Get("Location")
	}

	// Header cleanup.
	req, _ := http.NewRequest(http.MethodGet, addon.URL+"/headers", nil)
	req.Header.Set("X-Forwarded-Prefix", prefix)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "ok" {
		t.Fatalf("headers body = %q", body)
	}
	for _, name := range []string{
		"Set-Cookie", "Strict-Transport-Security", "Alt-Svc", "Clear-Site-Data",
		"X-Frame-Options", "WWW-Authenticate", "Content-Security-Policy-Report-Only",
	} {
		if v := resp.Header.Values(name); len(v) != 0 {
			t.Errorf("response leaked stripped header %s=%v", name, v)
		}
	}
	if got := resp.Header.Get("Content-Security-Policy"); got != "default-src 'self'; img-src data:" {
		t.Errorf("CSP = %q", got)
	}
	if got := resp.Header.Get("X-Upstream-Keep"); got != "yes" {
		t.Errorf("ordinary upstream header lost: %q", got)
	}

	locationCases := []struct {
		path string
		want string
	}{
		{"/redirect-root", prefix + "/foo?x=1"},
		{"/redirect-abs", prefix + "/bar?y=2#frag"},
		{"/redirect-proto", prefix + "/proto?p=1"},
		{"/redirect-external", "https://idp.example/auth?q=1"},
		{"/redirect-rel", "next?z=3"},
		{"/redirect-base", prefix + "/"},
		{"/redirect-outside-base", prefix + "/other"},
	}
	for _, tc := range locationCases {
		if got := withPrefix(tc.path); got != tc.want {
			t.Errorf("Location for %s = %q, want %q", tc.path, got, tc.want)
		}
	}
	// Without an ingress prefix, rewritten locations stay root-relative.
	req, _ = http.NewRequest(http.MethodGet, addon.URL+"/redirect-root", nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got := resp.Header.Get("Location"); got != "/foo?x=1" {
		t.Errorf("Location without prefix = %q", got)
	}

	// Refresh and Content-Location use the same mapping.
	req, _ = http.NewRequest(http.MethodGet, addon.URL+"/refresh", nil)
	req.Header.Set("X-Forwarded-Prefix", prefix)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got := resp.Header.Get("Refresh"); got != "0; url="+prefix+"/baz?q=1" {
		t.Errorf("Refresh = %q", got)
	}
	req, _ = http.NewRequest(http.MethodGet, addon.URL+"/content-location", nil)
	req.Header.Set("X-Forwarded-Prefix", prefix)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got := resp.Header.Get("Content-Location"); got != prefix+"/doc.txt" {
		t.Errorf("Content-Location = %q", got)
	}
}

func TestProxyKeepsEncodedPath(t *testing.T) {
	got := make(chan upstreamCapture, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- upstreamCapture{Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()
	_, _, addon := newPairedTestServer(t, upstream.URL+"/base", "secret")

	req, err := http.NewRequest(http.MethodGet, addon.URL+"/api/foo%2Fbar?q=a%20b", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	c := <-got
	if c.RawPath != "/base/api/foo%2Fbar" {
		t.Fatalf("upstream RawPath = %q, want /base/api/foo%%2Fbar (Path=%q)", c.RawPath, c.Path)
	}
	if c.RawQuery != "q=a%20b" {
		t.Fatalf("upstream query = %q", c.RawQuery)
	}
}

func TestProxy401MarksRepair(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("WWW-Authenticate", `Basic realm="Secure Area"`)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"_tag":"UnauthorizedError","message":"Authentication required"}`))
	}))
	defer upstream.Close()
	_, store, addon := newPairedTestServer(t, upstream.URL, "stale-token")
	const prefix = "/api/hassio_ingress/TOK"

	// API request gets structured repair error and marks the connection.
	req, _ := http.NewRequest(http.MethodGet, addon.URL+"/api/info", nil)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Forwarded-Prefix", prefix)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), `"needs_repair"`) {
		t.Fatalf("401 API response = %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("WWW-Authenticate") != "" {
		t.Fatal("upstream WWW-Authenticate challenge reached the browser")
	}
	if snap := store.Snapshot(); snap == nil || !snap.NeedsRepair {
		t.Fatalf("store not marked for repair: %+v", snap)
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream hits = %d, want 1", hits.Load())
	}

	// While in repair state, navigation shows the setup page and no request
	// reaches the server.
	req, _ = http.NewRequest(http.MethodGet, addon.URL+"/", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("X-Forwarded-Prefix", prefix)
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `data-addon-base="`+prefix+`/_opencode"`) {
		t.Fatalf("repair navigation = %d, setup page missing", resp.StatusCode)
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream was called during repair state (hits=%d)", hits.Load())
	}

	// Fresh connection: a navigation that directly hits a 401 gets the setup
	// page instead of an upstream challenge.
	if _, err := store.SetConnection(upstream.URL, "pair", "another-stale-token", ServerInfo{Version: "2.6.7"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	req, _ = http.NewRequest(http.MethodGet, addon.URL+"/", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("X-Forwarded-Prefix", prefix)
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `data-addon-base="`+prefix+`/_opencode"`) || resp.Header.Get("WWW-Authenticate") != "" {
		t.Fatalf("401 navigation = %d headers=%v", resp.StatusCode, resp.Header)
	}
	if snap := store.Snapshot(); snap == nil || !snap.NeedsRepair {
		t.Fatal("fresh connection was not marked for repair")
	}
}

func TestProxyUpstreamUnreachable(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	_, store, addon := newPairedTestServer(t, deadURL, "secret")
	const prefix = "/api/hassio_ingress/TOK"

	// Navigation receives a friendly offline page.
	req, _ := http.NewRequest(http.MethodGet, addon.URL+"/", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("X-Forwarded-Prefix", prefix)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("offline navigation = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	html := string(body)
	if !strings.Contains(html, `data-addon-base="`+prefix+`/_opencode"`) || !strings.Contains(html, deadURL) || !strings.Contains(html, "Erneut versuchen") {
		t.Fatalf("offline page lacks expected content")
	}
	if snap := store.Snapshot(); snap == nil || snap.NeedsRepair {
		t.Fatalf("temporary outage must not mark repair: %+v", snap)
	}

	// API receives structured JSON.
	req, _ = http.NewRequest(http.MethodGet, addon.URL+"/api/info", nil)
	req.Header.Set("Accept", "application/json")
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || resp.StatusCode != http.StatusBadGateway || payload.Error.Code != "upstream_unreachable" {
		t.Fatalf("offline API = %d %s", resp.StatusCode, body)
	}
}

func TestOfflinePageEscapesServerURL(t *testing.T) {
	page := string(webOfflinePage("/api/hassio_ingress/TOK", `http://x/"><script>alert(1)</script>`))
	if strings.Contains(page, `"><script>alert(1)`) {
		t.Fatalf("offline page reflected an unescaped server URL")
	}
	if !strings.Contains(page, "&lt;script&gt;") {
		t.Fatalf("escaped server URL missing from offline page")
	}
}

func TestProxyStreamsEventsWithoutBuffering(t *testing.T) {
	firstFlushed := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/event" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: one\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		close(firstFlushed)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: two\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()
	_, _, addon := newPairedTestServer(t, upstream.URL, "secret")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, addon.URL+"/api/event", nil)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE request: %v", err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("SSE content type = %q", ct)
	}

	select {
	case <-firstFlushed:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream never flushed the first event")
	}

	reader := bufio.NewReader(resp.Body)
	lineCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		line, err := reader.ReadString('\n')
		if err != nil {
			errCh <- err
			return
		}
		lineCh <- line
	}()
	select {
	case line := <-lineCh:
		if line != "data: one\n" {
			t.Fatalf("first SSE line = %q", line)
		}
	case err := <-errCh:
		t.Fatalf("reading first SSE event: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("first SSE event was buffered by the proxy")
	}

	unblock()
	restCh := make(chan string, 1)
	go func() {
		var sb strings.Builder
		for i := 0; i < 4; i++ {
			line, err := reader.ReadString('\n')
			if err != nil {
				break
			}
			if line == "\n" || line == "\r\n" {
				continue
			}
			sb.WriteString(line)
		}
		restCh <- sb.String()
	}()
	select {
	case rest := <-restCh:
		if !strings.Contains(rest, "data: two") {
			t.Fatalf("second SSE event missing: %q", rest)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("second SSE event did not arrive")
	}
}

func TestProxyServesNonCachingServiceWorker(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`self.addEventListener("fetch", () => {})`))
	}))
	defer upstream.Close()
	_, _, addon := newPairedTestServer(t, upstream.URL, "secret")

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		req, _ := http.NewRequest(method, addon.URL+"/sw.js", nil)
		resp, err := noRedirectClient().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/javascript") {
			t.Fatalf("%s /sw.js = %d headers=%v", method, resp.StatusCode, resp.Header)
		}
		if strings.Contains(string(body), `addEventListener("fetch"`) {
			t.Fatalf("%s /sw.js still installs a fetch handler", method)
		}
		if method == http.MethodGet && string(body) != serviceWorkerPassthrough {
			t.Fatalf("GET /sw.js body differs from passthrough worker")
		}
		if method == http.MethodHead && len(body) != 0 {
			t.Fatalf("HEAD /sw.js returned a body")
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("upstream service worker was requested %d times", hits.Load())
	}
}

func TestProxyInjectsManageButtonIntoHTMLNavigation(t *testing.T) {
	htmlBody := `<!doctype html><html><head><title>OpenCode</title></head><body><div id="app"></div></body></html>`
	gzipBody := func() []byte {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write([]byte(htmlBody))
		_ = zw.Close()
		return buf.Bytes()
	}()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("ETag", `"upstream-etag"`)
			_, _ = w.Write([]byte(htmlBody))
		case "/gz":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("ETag", `"gz-etag"`)
			w.Header().Set("Content-Length", strconv.Itoa(len(gzipBody)))
			_, _ = w.Write(gzipBody)
		case "/no-close-tag":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body>fragment`))
		case "/api/thing":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(htmlBody))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	_, _, addon := newPairedTestServer(t, upstream.URL, "secret")
	const prefix = "/api/hassio_ingress/TOK"
	const wantTag = `<script src="` + prefix + `/_opencode/embed.js" defer data-opencode-addon="manage"></script>`

	// Regular navigation gets the button script, an updated length, and no
	// stale ETag (the document was modified).
	req, _ := http.NewRequest(http.MethodGet, addon.URL+"/", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("X-Forwarded-Prefix", prefix)
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), wantTag) {
		t.Fatalf("injected HTML missing script tag: %s", body)
	}
	if !strings.HasSuffix(string(body), `</script></body></html>`) {
		t.Fatalf("script tag was not inserted before </html>: %s", body)
	}
	if resp.Header.Get("ETag") != "" {
		t.Fatalf("modified HTML kept upstream ETag %q", resp.Header.Get("ETag"))
	}
	if got := resp.Header.Get("Content-Length"); got != strconv.Itoa(len(body)) {
		t.Fatalf("Content-Length = %q, want %d", got, len(body))
	}

	// Gzip-compressed HTML is decoded, injected, and returned without encoding.
	req, _ = http.NewRequest(http.MethodGet, addon.URL+"/gz", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("X-Forwarded-Prefix", prefix)
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.Header.Get("Content-Encoding") != "" || !strings.Contains(string(body), wantTag) {
		t.Fatalf("gzip HTML injection failed: encoding=%q body=%s", resp.Header.Get("Content-Encoding"), body)
	}

	// HTML without a closing tag stays untouched.
	req, _ = http.NewRequest(http.MethodGet, addon.URL+"/no-close-tag", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("X-Forwarded-Prefix", prefix)
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != `<html><body>fragment` {
		t.Fatalf("fragment HTML was modified: %q", body)
	}

	// Non-navigation fetches of HTML (artifact previews, frames, fetch) are not touched.
	req, _ = http.NewRequest(http.MethodGet, addon.URL+"/api/thing", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Sec-Fetch-Mode", "iframe")
	req.Header.Set("X-Forwarded-Prefix", prefix)
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if strings.Contains(string(body), "embed.js") {
		t.Fatalf("non-navigation HTML was modified: %s", body)
	}

	// Without an ingress prefix the script URL is root-relative.
	req, _ = http.NewRequest(http.MethodGet, addon.URL+"/", nil)
	req.Header.Set("Accept", "text/html")
	resp, err = noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), `src="/_opencode/embed.js"`) {
		t.Fatalf("root-relative script URL missing: %s", body)
	}
}

func TestProxyOversizedHTMLIsPassedThroughUntouched(t *testing.T) {
	// Larger than maxHTMLBytes: no injection is attempted and the complete
	// body must still reach the client (not just the buffered prefix).
	big := append([]byte("<html><body>"), bytes.Repeat([]byte("a"), maxHTMLBytes+100)...)
	big = append(big, []byte("</body></html>")...)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Length", strconv.Itoa(len(big)))
		_, _ = w.Write(big)
	}))
	defer upstream.Close()
	_, _, addon := newPairedTestServer(t, upstream.URL, "secret")

	req, _ := http.NewRequest(http.MethodGet, addon.URL+"/", nil)
	req.Header.Set("Accept", "text/html")
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("reading oversized HTML through proxy: %v", err)
	}
	if len(body) != len(big) || !bytes.Equal(body, big) {
		t.Fatalf("oversized HTML was truncated or modified: got %d bytes, want %d", len(body), len(big))
	}
}

func TestProxyDocumentNavigationRequestsIdentityEncoding(t *testing.T) {
	seen := make(chan string, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Accept-Encoding")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body></body></html>`))
	}))
	defer upstream.Close()
	_, _, addon := newPairedTestServer(t, upstream.URL, "secret")
	client := noRedirectClient()

	get := func(path, accept, encoding string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, addon.URL+path, nil)
		req.Header.Set("Accept", accept)
		req.Header.Set("Accept-Encoding", encoding)
		req.Header.Set("X-Forwarded-Prefix", "/api/hassio_ingress/TOK")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	get("/", "text/html", "gzip, deflate, br")
	if got := <-seen; got != "identity" {
		t.Errorf("document navigation forwarded Accept-Encoding %q, want identity", got)
	}
	get("/app.js", "*/*", "br")
	if got := <-seen; got != "br" {
		t.Errorf("asset request forwarded Accept-Encoding %q, want br", got)
	}
	get("/api/info", "text/html", "br")
	if got := <-seen; got != "br" {
		t.Errorf("API request forwarded Accept-Encoding %q, want br", got)
	}
}

func TestStripFrameAncestors(t *testing.T) {
	cases := []struct{ in, want string }{
		{"default-src 'self'; frame-ancestors 'none'; img-src data:", "default-src 'self'; img-src data:"},
		{"frame-ancestors *", ""},
		{"frame-ancestors 'self'; script-src 'self'", "script-src 'self'"},
		{"frame-src 'self'; frame-ancestors https://a.example https://b.example", "frame-src 'self'"},
		{"default-src 'self'", "default-src 'self'"},
	}
	for _, tc := range cases {
		if got := stripFrameAncestors(tc.in); got != tc.want {
			t.Errorf("stripFrameAncestors(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRewriteRefresh(t *testing.T) {
	pc := &proxyRequest{
		base:   mustURL(t, "http://upstream:4096"),
		prefix: "/api/hassio_ingress/TOK",
	}
	cases := []struct{ in, want string }{
		{"0; url=/baz", "0; url=/api/hassio_ingress/TOK/baz"},
		{"5;URL='/baz?q=1'", "5;URL='/api/hassio_ingress/TOK/baz?q=1'"},
		{`3; url="http://upstream:4096/x"`, `3; url="/api/hassio_ingress/TOK/x"`},
		{"10", "10"},
	}
	for _, tc := range cases {
		if got := rewriteRefresh(tc.in, pc); got != tc.want {
			t.Errorf("rewriteRefresh(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRewriteLocationExternalAndBasePath(t *testing.T) {
	pc := &proxyRequest{
		base:   mustURL(t, "https://example.com/opencode"),
		prefix: "/api/hassio_ingress/TOK",
	}
	cases := []struct{ in, want string }{
		{"/opencode/session?x=1", "/api/hassio_ingress/TOK/session?x=1"},
		{"/opencode", "/api/hassio_ingress/TOK/"},
		{"/opencode/", "/api/hassio_ingress/TOK/"},
		{"/other", "/api/hassio_ingress/TOK/other"},
		{"https://example.com/opencode/a/b?q=2", "/api/hassio_ingress/TOK/a/b?q=2"},
		{"https://other.example/x", "https://other.example/x"},
		{"http://example.com/opencode/x", "http://example.com/opencode/x"},
		{"//example.com/opencode/y", "/api/hassio_ingress/TOK/y"},
		{"//other.example/y", "//other.example/y"},
		{"relative/path", "relative/path"},
		{"?q=1", "?q=1"},
		{"#frag", "#frag"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := rewriteLocation(tc.in, pc); got != tc.want {
			t.Errorf("rewriteLocation(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestJoinTargetPath(t *testing.T) {
	cases := []struct {
		base, in, wantPath, wantRaw string
	}{
		{"http://h", "/api/info", "/api/info", ""},
		{"http://h/base", "/api/info", "/base/api/info", ""},
		{"http://h/base/", "/", "/base/", ""},
		{"http://h/base", "/api/foo%2Fbar", "/base/api/foo/bar", "/base/api/foo%2Fbar"},
		{"http://h", "/api/foo%2Fbar", "/api/foo/bar", "/api/foo%2Fbar"},
	}
	for _, tc := range cases {
		base := mustURL(t, tc.base)
		in := mustURL(t, "http://client"+tc.in)
		// Re-parse with the encoded path intact (url.Parse keeps RawPath).
		path, raw := joinTargetPath(base, in)
		if path != tc.wantPath || raw != tc.wantRaw {
			t.Errorf("joinTargetPath(%s, %s) = %q, %q; want %q, %q", tc.base, tc.in, path, raw, tc.wantPath, tc.wantRaw)
		}
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	return u
}
