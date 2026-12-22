package addon

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testPairToken = "1832524403.CU9rU6fI510j7RMW1vq9FrY4QklcKeyf8mWZ4Si7EdA"

type fakeOpenCode struct {
	t        *testing.T
	server   *httptest.Server
	mu       sync.Mutex
	codes    map[string]bool
	rootBody string
	requests []string
	infoHits atomic.Int32
}

func newFakeOpenCode(t *testing.T) *fakeOpenCode {
	f := &fakeOpenCode{
		t:        t,
		codes:    map[string]bool{},
		rootBody: "<!doctype html><html><body>OpenCode web app</body></html>",
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeOpenCode) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	f.mu.Unlock()

	switch r.URL.Path {
	case "/auth/connect/paircode123456":
		if !strings.Contains(r.Header.Get("Accept"), "application/json") {
			w.WriteHeader(http.StatusNotAcceptable)
			return
		}
		f.mu.Lock()
		ok := f.codes["paircode123456"]
		delete(f.codes, "paircode123456")
		f.mu.Unlock()
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"_tag":"UnauthorizedError","message":"Pairing link expired or already used"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"` + testPairToken + `"}`))
	case "/api/info":
		f.infoHits.Add(1)
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || (pass != testPairToken && pass != "pw-secret") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"_tag":"UnauthorizedError","message":"Authentication required"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"2.6.7","pid":42,"hostname":"test-box","urls":["http://192.168.1.20:4096"],"paths":{"tmp":"/tmp"}}`))
	case "/":
		user, pass, ok := r.BasicAuth()
		if !ok || user != "opencode" || (pass != testPairToken && pass != "pw-secret") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(f.rootBody))
	default:
		http.NotFound(w, r)
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestServer(t *testing.T) (*Server, *Store, *UpstreamClient) {
	t.Helper()
	store, err := NewStore(filepath.Join(t.TempDir(), "data", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	upstream, err := NewUpstreamClient("")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(Config{Store: store, Upstream: upstream, Logger: discardLogger(), Now: func() time.Time {
		return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	}})
	return srv, store, upstream
}

func doRequest(handler http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	req.RemoteAddr = "127.0.0.1:43210"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func postAddonJSON(handler http.Handler, target, body string) *httptest.ResponseRecorder {
	return doRequest(handler, http.MethodPost, target, body, map[string]string{
		"Content-Type":       "application/json",
		"Accept":             "application/json",
		"X-OpenCode-Addon":   "1",
		"X-Forwarded-Prefix": "/api/hassio_ingress/TESTTOKEN",
	})
}

func decodeErrorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var payload struct {
		OK    bool `json:"ok"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Detail  string `json:"detail"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("response is not JSON (%d): %q", rec.Code, rec.Body.String())
	}
	return payload.Error.Code
}

func TestConnectPairPasswordAndDisconnect(t *testing.T) {
	fake := newFakeOpenCode(t)
	srv, store, _ := newTestServer(t)

	// Seed one valid pairing code.
	fake.mu.Lock()
	fake.codes["paircode123456"] = true
	fake.mu.Unlock()

	link := "http://127.0.0.1:49374/auth/connect/paircode123456"
	body := `{"mode":"pair","server_url":"` + fake.server.URL + `","pairing":"` + link + `"}`
	rec := postAddonJSON(srv, "/_opencode/api/connect", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("connect status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), testPairToken) || strings.Contains(rec.Body.String(), `"secret"`) {
		t.Fatalf("connect response leaked the secret: %s", rec.Body.String())
	}
	var connected struct {
		OK     bool         `json:"ok"`
		Status publicStatus `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &connected); err != nil {
		t.Fatal(err)
	}
	if !connected.OK || !connected.Status.Paired || connected.Status.NeedsRepair || connected.Status.ServerURL != fake.server.URL || connected.Status.Server == nil || connected.Status.Server.Version != "2.6.7" || connected.Status.AuthMode != "pair" {
		t.Fatalf("unexpected connect status: %+v", connected.Status)
	}

	snap := store.Snapshot()
	if snap == nil || snap.Secret != testPairToken || snap.AuthMode != "pair" {
		t.Fatalf("unexpected stored connection: %+v", snap)
	}
	stateInfo, err := os.Stat(store.path)
	if err != nil {
		t.Fatal(err)
	}
	if stateInfo.Mode().Perm() != 0o600 {
		t.Fatalf("state mode = %o, want 600", stateInfo.Mode().Perm())
	}

	// The single-use code cannot be redeemed twice.
	rec = postAddonJSON(srv, "/_opencode/api/connect", body)
	if rec.Code != http.StatusBadRequest || decodeErrorCode(t, rec) != "pair_expired" {
		t.Fatalf("second redemption = %d %s", rec.Code, rec.Body.String())
	}

	// Password fallback: reject a wrong password, accept the right one.
	wrong := `{"mode":"password","server_url":"` + fake.server.URL + `","password":"wrong"}`
	rec = postAddonJSON(srv, "/_opencode/api/connect", wrong)
	if rec.Code != http.StatusBadRequest || decodeErrorCode(t, rec) != "upstream_unauthorized" {
		t.Fatalf("wrong password = %d %s", rec.Code, rec.Body.String())
	}
	if snap := store.Snapshot(); snap == nil || snap.Secret != testPairToken {
		t.Fatalf("failed password attempt changed stored connection: %+v", snap)
	}
	right := `{"mode":"password","server_url":"` + fake.server.URL + `/","password":"pw-secret"}`
	rec = postAddonJSON(srv, "/_opencode/api/connect", right)
	if rec.Code != http.StatusOK {
		t.Fatalf("password connect = %d %s", rec.Code, rec.Body.String())
	}
	if snap := store.Snapshot(); snap == nil || snap.AuthMode != "password" || snap.Secret != "pw-secret" || snap.BaseURL != fake.server.URL {
		t.Fatalf("unexpected password connection: %+v", snap)
	}

	// Status never exposes the secret.
	rec = doRequest(srv, http.MethodGet, "/_opencode/api/status", "", map[string]string{"Accept": "application/json"})
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "pw-secret") || strings.Contains(rec.Body.String(), `"secret"`) {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}

	// Disconnect removes state.
	rec = postAddonJSON(srv, "/_opencode/api/disconnect", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("disconnect = %d %s", rec.Code, rec.Body.String())
	}
	if store.Snapshot() != nil {
		t.Fatal("store still has a connection after disconnect")
	}
	if _, err := os.Stat(store.path); !os.IsNotExist(err) {
		t.Fatalf("state file still exists: %v", err)
	}
}

func TestConnectValidationAndGuards(t *testing.T) {
	fake := newFakeOpenCode(t)
	srv, _, _ := newTestServer(t)

	validBody := `{"mode":"password","server_url":"` + fake.server.URL + `","password":"pw-secret"}`

	// CSRF header required.
	rec := doRequest(srv, http.MethodPost, "/_opencode/api/connect", validBody, map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusForbidden || decodeErrorCode(t, rec) != "forbidden" {
		t.Fatalf("missing add-on header = %d %s", rec.Code, rec.Body.String())
	}
	// JSON content type required.
	rec = doRequest(srv, http.MethodPost, "/_opencode/api/connect", validBody, map[string]string{"Content-Type": "text/plain", "X-OpenCode-Addon": "1"})
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("wrong content type = %d", rec.Code)
	}
	// No CORS preflight support.
	rec = doRequest(srv, http.MethodOptions, "/_opencode/api/connect", "", map[string]string{"Origin": "https://evil.example", "Access-Control-Request-Method": "POST"})
	if rec.Code == http.StatusOK || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("OPTIONS unexpectedly allowed: %d %v", rec.Code, rec.Header())
	}
	for _, tc := range []struct {
		method, path string
		headers      map[string]string
		want         int
		allow        string
	}{
		{http.MethodGet, "/_opencode/api/connect", map[string]string{}, http.StatusMethodNotAllowed, "POST"},
		{http.MethodPost, "/_opencode/api/disconnect", map[string]string{"Content-Type": "application/json", "X-OpenCode-Addon": "1"}, http.StatusOK, ""},
		{http.MethodGet, "/_opencode/api/disconnect", map[string]string{}, http.StatusMethodNotAllowed, "POST"},
		{http.MethodPost, "/_opencode/api/status", map[string]string{}, http.StatusMethodNotAllowed, "GET"},
	} {
		rec := doRequest(srv, tc.method, tc.path, "", tc.headers)
		if rec.Code != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, rec.Code, tc.want)
		}
		if tc.allow != "" && rec.Header().Get("Allow") != tc.allow {
			t.Errorf("%s %s Allow = %q, want %q", tc.method, tc.path, rec.Header().Get("Allow"), tc.allow)
		}
	}

	// Invalid bodies.
	for _, body := range []string{
		`not json`,
		`{} {}`,
		`{"mode":"password","server_url":"` + fake.server.URL + `","password":"pw-secret","extra":1}`,
		`{"mode":"bogus"}`,
		`{"mode":"pair","pairing":""}`,
		`{"mode":"password","server_url":"` + fake.server.URL + `","password":""}`,
		`{"mode":"password","server_url":"ftp://x","password":"pw"}`,
	} {
		rec := postAddonJSON(srv, "/_opencode/api/connect", body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("body %q = %d %s, want 400", body, rec.Code, rec.Body.String())
		}
	}

	// Oversized body is rejected.
	huge := `{"mode":"pair","pairing":"` + strings.Repeat("a", maxControlBody+100) + `"}`
	rec = postAddonJSON(srv, "/_opencode/api/connect", huge)
	if rec.Code == http.StatusOK {
		t.Fatal("oversized connect body was accepted")
	}

	// Disconnect rejects unknown fields before clearing anything.
	rec = doRequest(srv, http.MethodPost, "/_opencode/api/disconnect", `{"unexpected":true}`, map[string]string{
		"Content-Type": "application/json", "X-OpenCode-Addon": "1",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("disconnect unknown field = %d", rec.Code)
	}

	// Unknown add-on path.
	rec = doRequest(srv, http.MethodGet, "/_opencode/nope", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown add-on path = %d", rec.Code)
	}
	rec = doRequest(srv, http.MethodGet, "/_opencode/healthz", "", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "ok\n" {
		t.Fatalf("healthz = %d %q", rec.Code, rec.Body.String())
	}
	rec = doRequest(srv, http.MethodGet, "/_opencode/embed.js", "", nil)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") || !strings.Contains(rec.Body.String(), "opencode-addon-manage") {
		t.Fatalf("embed.js = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	rec = doRequest(srv, http.MethodPost, "/_opencode/embed.js", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST embed.js = %d", rec.Code)
	}
}

func TestConnectUpstreamFailureMapping(t *testing.T) {
	srv, store, _ := newTestServer(t)

	// Unreachable server.
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	rec := postAddonJSON(srv, "/_opencode/api/connect", `{"mode":"password","server_url":"`+deadURL+`","password":"x"}`)
	if rec.Code != http.StatusBadGateway || decodeErrorCode(t, rec) != "upstream_unreachable" {
		t.Fatalf("unreachable = %d %s", rec.Code, rec.Body.String())
	}

	// Redirecting server (e.g. http to https) is not followed.
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example"+r.URL.Path, http.StatusPermanentRedirect)
	}))
	defer redirector.Close()
	rec = postAddonJSON(srv, "/_opencode/api/connect", `{"mode":"password","server_url":"`+redirector.URL+`","password":"x"}`)
	if rec.Code != http.StatusBadRequest || decodeErrorCode(t, rec) != "upstream_redirect" {
		t.Fatalf("redirect = %d %s", rec.Code, rec.Body.String())
	}

	// Server with an API but no web UI.
	apiOnly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/info" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"2.6.7","urls":[]}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"not":"html"}`))
	}))
	defer apiOnly.Close()
	rec = postAddonJSON(srv, "/_opencode/api/connect", `{"mode":"password","server_url":"`+apiOnly.URL+`","password":"x"}`)
	if rec.Code != http.StatusBadRequest || decodeErrorCode(t, rec) != "no_web_ui" {
		t.Fatalf("api-only = %d %s", rec.Code, rec.Body.String())
	}
	if store.Snapshot() != nil {
		t.Fatal("failed connection was stored")
	}
}

func TestUnpairedAppResponsesAndSetupPage(t *testing.T) {
	srv, _, _ := newTestServer(t)
	const prefix = "/api/hassio_ingress/TESTTOKEN"

	// Navigation shows the embedded setup page, with links that keep the ingress prefix.
	rec := doRequest(srv, http.MethodGet, "/", "", map[string]string{"Accept": "text/html", "X-Forwarded-Prefix": prefix})
	if rec.Code != http.StatusOK {
		t.Fatalf("unpaired root = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `data-addon-base="`+prefix+`/_opencode"`) ||
		!strings.Contains(rec.Body.String(), `data-app-base="`+prefix+`/"`) {
		t.Fatalf("setup page lacks ingress-aware base paths")
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected setup headers: %v", rec.Header())
	}
	if rec.Header().Get("X-Frame-Options") != "" {
		t.Fatal("setup page must be frameable by Home Assistant")
	}

	// X-Ingress-Path is the fallback for older Supervisors.
	rec = doRequest(srv, http.MethodGet, "/_opencode/", "", map[string]string{"X-Ingress-Path": "/api/hassio_ingress/OLD/"})
	if !strings.Contains(rec.Body.String(), `data-addon-base="/api/hassio_ingress/OLD/_opencode"`) {
		t.Fatalf("X-Ingress-Path fallback not applied")
	}
	// X-Forwarded-Prefix wins over X-Ingress-Path.
	rec = doRequest(srv, http.MethodGet, "/_opencode/", "", map[string]string{
		"X-Forwarded-Prefix": "/api/hassio_ingress/NEW/",
		"X-Ingress-Path":     "/api/hassio_ingress/OLD/",
	})
	if !strings.Contains(rec.Body.String(), `data-addon-base="/api/hassio_ingress/NEW/_opencode"`) {
		t.Fatalf("X-Forwarded-Prefix did not take precedence")
	}
	// Malicious prefix headers are ignored.
	rec = doRequest(srv, http.MethodGet, "/_opencode/", "", map[string]string{"X-Forwarded-Prefix": `/x/"><script>alert(1)</script>`})
	if strings.Contains(rec.Body.String(), "alert(1)") || !strings.Contains(rec.Body.String(), `data-addon-base="/_opencode"`) {
		t.Fatalf("unsafe prefix was reflected into the page")
	}

	// Non-navigation requests get structured JSON.
	rec = doRequest(srv, http.MethodGet, "/api/info", "", map[string]string{"Accept": "application/json"})
	if rec.Code != http.StatusUnauthorized || decodeErrorCode(t, rec) != "not_paired" {
		t.Fatalf("unpaired API = %d %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(srv, http.MethodPost, "/api/session", `{}`, map[string]string{"Accept": "application/json"})
	if rec.Code != http.StatusUnauthorized || decodeErrorCode(t, rec) != "not_paired" {
		t.Fatalf("unpaired POST = %d %s", rec.Code, rec.Body.String())
	}
}

func TestClientIPAllowlist(t *testing.T) {
	srv, _, _ := newTestServer(t)
	cases := []struct {
		remote string
		want   int
	}{
		{"172.30.32.2:43123", http.StatusOK},
		{"127.0.0.1:1234", http.StatusOK},
		{"[::1]:1234", http.StatusOK},
		{"172.30.32.3:43123", http.StatusForbidden},
		{"192.168.1.50:43123", http.StatusForbidden},
		{"garbage", http.StatusForbidden},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/_opencode/healthz", nil)
		req.RemoteAddr = tc.remote
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("remote %q = %d, want %d", tc.remote, rec.Code, tc.want)
		}
	}
}

func TestExternalPrefixSanitization(t *testing.T) {
	cases := []struct {
		forwarded, ingress, want string
	}{
		{"", "", ""},
		{"/api/hassio_ingress/abc", "", "/api/hassio_ingress/abc"},
		{"/api/hassio_ingress/abc/", "", "/api/hassio_ingress/abc"},
		{"", "/api/hassio_ingress/old", "/api/hassio_ingress/old"},
		{"/a/b", "/c/d", "/a/b"},
		{"/a//b", "", "/a/b"},
		{"/a/../b", "", ""},
		{"/a?x=1", "", ""},
		{"/a b", "", ""},
		{"/a%2fb", "", ""},
		{"relative", "", ""},
		{"/", "", ""},
		{"/" + strings.Repeat("a", 600), "", ""},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if tc.forwarded != "" {
			req.Header.Set("X-Forwarded-Prefix", tc.forwarded)
		}
		if tc.ingress != "" {
			req.Header.Set("X-Ingress-Path", tc.ingress)
		}
		if got := externalPrefix(req); got != tc.want {
			t.Errorf("externalPrefix(%q, %q) = %q, want %q", tc.forwarded, tc.ingress, got, tc.want)
		}
	}
}
