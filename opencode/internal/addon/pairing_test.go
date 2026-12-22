package addon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeServerURL(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"http://192.168.1.5:4096/", "http://192.168.1.5:4096"},
		{"192.168.1.5:4096", "http://192.168.1.5:4096"},
		{"192.168.1.5", "http://192.168.1.5"},
		{"opencode:4096", "http://opencode:4096"},
		{"opencode.local:4096", "http://opencode.local:4096"},
		{"opencode.example.com:4096", "https://opencode.example.com:4096"},
		{"https://opencode.example.com/", "https://opencode.example.com"},
		{"https://opencode.example.com/prefix/", "https://opencode.example.com/prefix"},
		{"https://opencode.example.com/a/../b", "https://opencode.example.com/b"},
		{"http://[::1]:4096/", "http://[::1]:4096"},
		{"http://localhost:4096///", "http://localhost:4096"},
		{"  http://server:4096  ", "http://server:4096"},
	}
	for _, tc := range valid {
		got, u, cerr := NormalizeServerURL(tc.in)
		if cerr != nil {
			t.Errorf("NormalizeServerURL(%q) error: %v", tc.in, cerr)
			continue
		}
		if got != tc.want {
			t.Errorf("NormalizeServerURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if u == nil || u.Host == "" {
			t.Errorf("NormalizeServerURL(%q) returned no URL", tc.in)
		}
	}

	invalid := []struct {
		in   string
		code string
	}{
		{"", "server_url_required"},
		{"   ", "server_url_required"},
		{"ftp://host", "invalid_server_url"},
		{"http://user:pass@host", "invalid_server_url"},
		{"http://@host", "invalid_server_url"},
		{"http://host/?x=1", "invalid_server_url"},
		{"http://host/#frag", "invalid_server_url"},
		{"http://host:99999", "invalid_server_url"},
		{"http://host:abc", "invalid_server_url"},
		{"http://", "invalid_server_url"},
		{"http://host with space", "invalid_server_url"},
		{"http://ho\nst", "invalid_server_url"},
		{"http://" + strings.Repeat("a", 2050), "invalid_server_url"},
		{"/relative", "invalid_server_url"},
	}
	for _, tc := range invalid {
		_, _, cerr := NormalizeServerURL(tc.in)
		if cerr == nil {
			t.Errorf("NormalizeServerURL(%q) unexpectedly succeeded", tc.in)
			continue
		}
		if cerr.Code != tc.code {
			t.Errorf("NormalizeServerURL(%q) code = %q, want %q", tc.in, cerr.Code, tc.code)
		}
	}
}

func TestResolvePairTarget(t *testing.T) {
	const code = "d7eBYW_KQ9UXPsLnHNuoKQ"
	tests := []struct {
		name       string
		serverURL  string
		pairing    string
		wantBase   string
		wantCode   string
		wantErrCod string
	}{
		{
			name:     "full reachable link",
			pairing:  "http://192.168.1.20:4096/auth/connect/" + code,
			wantBase: "http://192.168.1.20:4096",
			wantCode: code,
		},
		{
			name:      "link host overridden",
			serverURL: "http://10.0.0.2:4096",
			pairing:   "http://127.0.0.1:4096/auth/connect/" + code,
			wantBase:  "http://10.0.0.2:4096",
			wantCode:  code,
		},
		{
			name:     "link with base path and trailing slash",
			pairing:  "https://example.com/opencode/auth/connect/" + code + "/",
			wantBase: "https://example.com/opencode",
			wantCode: code,
		},
		{
			name:     "scheme-less link with single-label host",
			pairing:  "opencode:4096/auth/connect/" + code,
			wantBase: "http://opencode:4096",
			wantCode: code,
		},
		{
			name:      "bare code with URL",
			serverURL: "https://example.com/",
			pairing:   "  " + code + "\n",
			wantBase:  "https://example.com",
			wantCode:  code,
		},
		{
			name:       "bare code without URL",
			pairing:    code,
			wantErrCod: "server_url_required",
		},
		{
			name:       "loopback link without override",
			pairing:    "http://127.0.0.1:49374/auth/connect/" + code,
			wantErrCod: "loopback_link",
		},
		{
			name:       "localhost link without override",
			pairing:    "http://localhost:49374/auth/connect/" + code,
			wantErrCod: "loopback_link",
		},
		{
			name:       "invalid code",
			serverURL:  "http://server:4096",
			pairing:    "short",
			wantErrCod: "invalid_pairing",
		},
		{
			name:       "code with slash",
			serverURL:  "http://server:4096",
			pairing:    "abc/defghijkl",
			wantErrCod: "invalid_pairing",
		},
		{
			name:       "url without connect path",
			pairing:    "https://example.com/login",
			wantErrCod: "invalid_pairing",
		},
		{
			name:       "empty pairing",
			serverURL:  "http://server:4096",
			pairing:    "",
			wantErrCod: "invalid_pairing",
		},
		{
			name:       "bad override URL",
			serverURL:  "ftp://server",
			pairing:    "https://example.com/auth/connect/" + code,
			wantErrCod: "invalid_server_url",
		},
		{
			name:     "QR payload with reachable URL",
			pairing:  `{"code":"` + code + `","urls":["http://127.0.0.1:4096","http://192.168.1.20:4096"]}`,
			wantBase: "http://192.168.1.20:4096",
			wantCode: code,
		},
		{
			name:       "QR payload with only loopback",
			pairing:    `{"code":"` + code + `","urls":["http://127.0.0.1:4096"]}`,
			wantErrCod: "loopback_link",
		},
		{
			name:      "QR payload loopback with override",
			serverURL: "http://opencode:4096",
			pairing:   `{"code":"` + code + `","urls":["http://127.0.0.1:4096"]}`,
			wantBase:  "http://opencode:4096",
			wantCode:  code,
		},
		{
			name:       "QR payload without URL",
			pairing:    `{"code":"` + code + `","urls":[]}`,
			wantErrCod: "server_url_required",
		},
		{
			name:       "QR payload invalid JSON",
			pairing:    `{"code":`,
			wantErrCod: "invalid_pairing",
		},
		{
			name:       "QR payload invalid code",
			pairing:    `{"code":"x","urls":["http://192.168.1.20:4096"]}`,
			wantErrCod: "invalid_pairing",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, cerr := ResolvePairTarget(tc.serverURL, tc.pairing)
			if tc.wantErrCod != "" {
				if cerr == nil || cerr.Code != tc.wantErrCod {
					t.Fatalf("ResolvePairTarget() error = %v, want code %q", cerr, tc.wantErrCod)
				}
				return
			}
			if cerr != nil {
				t.Fatalf("ResolvePairTarget() unexpected error: %v", cerr)
			}
			if got.ServerURL != tc.wantBase || got.Code != tc.wantCode {
				t.Fatalf("ResolvePairTarget() = %+v, want base %q code %q", got, tc.wantBase, tc.wantCode)
			}
		})
	}
}

func TestRedeemPairCode(t *testing.T) {
	var redirectHits atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	var handler http.HandlerFunc
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(w, r)
	}))
	defer srv.Close()
	client, err := NewUpstreamClient("")
	if err != nil {
		t.Fatal(err)
	}

	run := func(code string) (string, *ConnectError) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return client.RedeemPairCode(ctx, srv.URL, code)
	}

	handler = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth/connect/goodcode123" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("Accept") != "application/json" {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("pairing request must not send authorization")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"1234.abcdef"}`))
	}
	token, cerr := run("goodcode123")
	if cerr != nil || token != "1234.abcdef" {
		t.Fatalf("RedeemPairCode = %q, %v", token, cerr)
	}

	handler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"token":"wrapped.token"}}`))
	}
	if token, cerr := run("wrapped"); cerr != nil || token != "wrapped.token" {
		t.Fatalf("wrapped RedeemPairCode = %q, %v", token, cerr)
	}

	handler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"_tag":"UnauthorizedError"}`))
	}
	if _, cerr := run("expired"); cerr == nil || cerr.Code != "pair_expired" {
		t.Fatalf("401 mapping = %v, want pair_expired", cerr)
	}

	handler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
	}
	if _, cerr := run("forbidden"); cerr == nil || cerr.Code != "pair_forbidden" {
		t.Fatalf("403 mapping = %v, want pair_forbidden", cerr)
	}

	handler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusNotFound)
	}
	if _, cerr := run("notfound"); cerr == nil || cerr.Code != "pair_failed" {
		t.Fatalf("404 mapping = %v, want pair_failed", cerr)
	}

	handler = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL+"/steal", http.StatusFound)
	}
	if _, cerr := run("redirect"); cerr == nil || cerr.Code != "upstream_redirect" {
		t.Fatalf("redirect mapping = %v, want upstream_redirect", cerr)
	}
	if redirectHits.Load() != 0 {
		t.Fatalf("pairing request followed a redirect to another host")
	}

	handler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html>not json</html>`))
	}
	if _, cerr := run("html"); cerr == nil || cerr.Code != "upstream_not_opencode" {
		t.Fatalf("non-JSON mapping = %v, want upstream_not_opencode", cerr)
	}

	handler = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":""}`))
	}
	if _, cerr := run("emptytoken"); cerr == nil || cerr.Code != "upstream_not_opencode" {
		t.Fatalf("empty token mapping = %v, want upstream_not_opencode", cerr)
	}

	handler = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"token":"` + strings.Repeat("a", 5000) + `"}`))
	}
	if _, cerr := run("hugetoken"); cerr == nil || cerr.Code != "upstream_not_opencode" {
		t.Fatalf("huge token mapping = %v, want upstream_not_opencode", cerr)
	}

	// A closed server yields upstream_unreachable.
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, cerr := client.RedeemPairCode(ctx, deadURL, "anything123"); cerr == nil || cerr.Code != "upstream_unreachable" {
		t.Fatalf("unreachable mapping = %v, want upstream_unreachable", cerr)
	}
}

func TestFetchInfoAndWebUIChecks(t *testing.T) {
	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != basicAuthHeader("secret-token") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/info":
			if mode.Load() == 1 {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte("<html>login</html>"))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version": "2.6.7", "hostname": "box", "urls": []string{"http://box:4096"},
			})
		case "/":
			if mode.Load() == 2 {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
				return
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html><html><body>OpenCode</body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client, _ := NewUpstreamClient("")
	ctx := context.Background()

	info, cerr := client.FetchInfo(ctx, srv.URL, "secret-token")
	if cerr != nil || info.Version != "2.6.7" || info.Hostname != "box" || len(info.URLs) != 1 {
		t.Fatalf("FetchInfo = %+v, %v", info, cerr)
	}
	if _, cerr := client.FetchInfo(ctx, srv.URL, "wrong"); cerr == nil || cerr.Code != "upstream_unauthorized" {
		t.Fatalf("FetchInfo wrong secret = %v", cerr)
	}
	mode.Store(1)
	if _, cerr := client.FetchInfo(ctx, srv.URL, "secret-token"); cerr == nil || cerr.Code != "upstream_not_opencode" {
		t.Fatalf("FetchInfo HTML = %v", cerr)
	}
	mode.Store(0)
	if cerr := client.CheckWebUI(ctx, srv.URL, "secret-token"); cerr != nil {
		t.Fatalf("CheckWebUI = %v", cerr)
	}
	mode.Store(2)
	if cerr := client.CheckWebUI(ctx, srv.URL, "secret-token"); cerr == nil || cerr.Code != "no_web_ui" {
		t.Fatalf("CheckWebUI JSON = %v", cerr)
	}
}

func TestCheckWebUIRejectsNonHTMLRootAndRedirect(t *testing.T) {
	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 0:
			http.Redirect(w, r, "/elsewhere", http.StatusMovedPermanently)
		case 1:
			w.WriteHeader(http.StatusNotFound)
		case 2:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("just text without markup"))
		}
	}))
	defer srv.Close()
	client, _ := NewUpstreamClient("")
	ctx := context.Background()
	want := []string{"upstream_redirect", "no_web_ui", "no_web_ui"}
	for i, code := range want {
		mode.Store(int32(i))
		cerr := client.CheckWebUI(ctx, srv.URL, "x")
		if cerr == nil || cerr.Code != code {
			t.Errorf("mode %d: CheckWebUI = %v, want %s", i, cerr, code)
		}
	}
}

func makeTLSFixture(t *testing.T) (caPEM []byte, serverCert tls.Certificate) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTmpl, caCert, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	serverPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER})
	keyDER, err := x509.MarshalECPrivateKey(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	serverCert, err = tls.X509KeyPair(serverPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return caPEM, serverCert
}

func TestCustomCAForHTTPSUpstream(t *testing.T) {
	caPEM, serverCert := makeTLSFixture(t)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/info" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":"2.6.7","urls":[]}`))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!doctype html><html></html>"))
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}}
	srv.StartTLS()
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	untrusted, err := NewUpstreamClient("")
	if err != nil {
		t.Fatal(err)
	}
	if _, cerr := untrusted.FetchInfo(ctx, srv.URL, "secret"); cerr == nil || cerr.Code != "upstream_tls" {
		t.Fatalf("FetchInfo without CA = %v, want upstream_tls", cerr)
	}

	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	trusted, err := NewUpstreamClient(caFile)
	if err != nil {
		t.Fatalf("NewUpstreamClient with CA: %v", err)
	}
	info, cerr := trusted.FetchInfo(ctx, srv.URL, "secret")
	if cerr != nil || info.Version != "2.6.7" {
		t.Fatalf("FetchInfo with CA = %+v, %v", info, cerr)
	}
	if cerr := trusted.CheckWebUI(ctx, srv.URL, "secret"); cerr != nil {
		t.Fatalf("CheckWebUI with CA = %v", cerr)
	}

	badFile := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(badFile, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewUpstreamClient(badFile); err == nil {
		t.Fatal("NewUpstreamClient accepted an invalid CA file")
	}
	if _, err := NewUpstreamClient(filepath.Join(t.TempDir(), "missing.pem")); err == nil {
		t.Fatal("NewUpstreamClient accepted a missing CA file")
	}
}
