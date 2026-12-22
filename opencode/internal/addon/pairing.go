package addon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	maxControlBody    = 64 << 10
	maxTokenLength    = 4096
	defaultUserAgent  = "opencode-ha-addon/" + AddonVersion
	opencodeBasicUser = "opencode"
)

var pairCodePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)

// ConnectError is a structured, browser-safe failure. Detail is a short
// technical explanation without credentials.
type ConnectError struct {
	Code    string
	Message string
	Detail  string
}

func (e *ConnectError) Error() string {
	if e.Detail != "" {
		return e.Code + ": " + e.Message + " (" + e.Detail + ")"
	}
	return e.Code + ": " + e.Message
}

func connectErr(code, message string) *ConnectError {
	return &ConnectError{Code: code, Message: message}
}

func connectErrDetail(code, message, detail string) *ConnectError {
	return &ConnectError{Code: code, Message: message, Detail: detail}
}

// PairTarget is the validated result of parsing the setup form.
type PairTarget struct {
	ServerURL string
	Code      string
}

// NormalizeServerURL validates and canonicalizes an OpenCode server base URL.
// It accepts http and https, an optional path prefix, and no credentials,
// query, or fragment. A missing scheme is inferred: local names and IP
// addresses default to http, public host names to https.
func NormalizeServerURL(raw string) (string, *url.URL, *ConnectError) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil, connectErr("server_url_required", "Enter the URL of the OpenCode server.")
	}
	if len(raw) > 2048 {
		return "", nil, connectErr("invalid_server_url", "The server URL is too long.")
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f {
			return "", nil, connectErr("invalid_server_url", "The server URL must not contain spaces or control characters.")
		}
	}
	if !strings.Contains(raw, "://") {
		probe, err := url.Parse("//" + raw)
		if err != nil || probe.Hostname() == "" {
			return "", nil, connectErr("invalid_server_url", "The server URL is not valid.")
		}
		scheme := "https"
		host := strings.ToLower(probe.Hostname())
		// IP addresses, local names, and single-label container host names
		// practically never have a public TLS certificate.
		if isLoopbackHost(host) || isLocalName(host) || net.ParseIP(host) != nil || !strings.Contains(host, ".") {
			scheme = "http"
		}
		raw = scheme + "://" + raw
	}

	u, err := url.Parse(raw)
	if err != nil {
		return "", nil, connectErr("invalid_server_url", "The server URL is not valid.")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", nil, connectErr("invalid_server_url", "Only http:// and https:// server URLs are supported.")
	}
	if u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return "", nil, connectErr("invalid_server_url", "The server URL has no valid host.")
	}
	if u.User != nil {
		return "", nil, connectErr("invalid_server_url", "Do not put credentials in the server URL.")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", nil, connectErr("invalid_server_url", "The server URL must not contain a query string or fragment.")
	}
	if p := u.Port(); p != "" {
		port, err := net.LookupPort("tcp", p)
		if err != nil || port < 1 || port > 65535 {
			return "", nil, connectErr("invalid_server_url", "The server URL has an invalid port.")
		}
	}

	clean := path.Clean("/" + u.Path)
	if clean == "/" {
		clean = ""
	} else {
		clean = strings.TrimSuffix(clean, "/")
	}
	u.Path = clean
	u.RawPath = ""
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""

	normalized := u.Scheme + "://" + u.Host + u.EscapedPath()
	return normalized, u, nil
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.Trim(host, "[]"))
	h = strings.TrimSuffix(h, ".")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func isLocalName(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	return h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local")
}

// ResolvePairTarget accepts a pairing link, a bare pairing code, or the JSON
// payload printed in the CLI QR code, plus an optional server URL override.
// The override is what makes links containing 127.0.0.1 usable from the
// add-on container, which cannot reach the user's workstation's loopback.
func ResolvePairTarget(serverURLInput, pairingInput string) (PairTarget, *ConnectError) {
	pairing := strings.TrimSpace(pairingInput)
	serverInput := strings.TrimSpace(serverURLInput)

	if pairing == "" {
		return PairTarget{}, connectErr("invalid_pairing", "Paste a pairing link or pairing code.")
	}
	if len(pairing) > 4096 {
		return PairTarget{}, connectErr("invalid_pairing", "The pairing input is too long.")
	}

	var code, linkBase string
	usedLink := false

	switch {
	case strings.HasPrefix(pairing, "{"):
		var payload struct {
			Code string   `json:"code"`
			URLs []string `json:"urls"`
			URL  string   `json:"url"`
		}
		if err := json.Unmarshal([]byte(pairing), &payload); err != nil {
			return PairTarget{}, connectErr("invalid_pairing", "The pasted pairing data is neither a link nor a QR payload.")
		}
		code = strings.TrimSpace(payload.Code)
		candidates := payload.URLs
		if len(candidates) == 0 && payload.URL != "" {
			candidates = []string{payload.URL}
		}
		for _, candidate := range candidates {
			normalized, u, cerr := NormalizeServerURL(candidate)
			if cerr != nil {
				continue
			}
			if !isLoopbackHost(u.Hostname()) {
				linkBase = normalized
				break
			}
		}
		if linkBase != "" {
			usedLink = true
		}
		if serverInput == "" && linkBase == "" && len(candidates) > 0 {
			return PairTarget{}, connectErr("loopback_link", "The pairing data only contains local addresses. Enter the server URL that the add-on can reach.")
		}
	case strings.Contains(pairing, "/auth/connect/"):
		link := pairing
		if !strings.Contains(link, "://") {
			// A scheme-less link such as host:4096/auth/connect/code.
			link = "https://" + link
			if probe, err := url.Parse(link); err == nil {
				h := strings.ToLower(probe.Hostname())
				if isLoopbackHost(h) || isLocalName(h) || net.ParseIP(h) != nil || !strings.Contains(h, ".") {
					link = "http://" + pairing
				}
			}
		}
		u, err := url.Parse(link)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return PairTarget{}, connectErr("invalid_pairing", "The pairing link is not a valid http(s) URL.")
		}
		const marker = "/auth/connect/"
		idx := strings.LastIndex(u.Path, marker)
		if idx < 0 {
			return PairTarget{}, connectErr("invalid_pairing", "The pairing link has no /auth/connect/ path.")
		}
		code = strings.Trim(u.Path[idx+len(marker):], "/")
		basePath := strings.TrimSuffix(u.Path[:idx], "/")
		linkBase = u.Scheme + "://" + u.Host + basePath
		usedLink = true
	case strings.Contains(pairing, "://"):
		return PairTarget{}, connectErr("invalid_pairing", "This URL is not an OpenCode pairing link. It must contain /auth/connect/<code>.")
	default:
		code = pairing
	}

	code = strings.TrimSpace(code)
	if !pairCodePattern.MatchString(code) {
		return PairTarget{}, connectErr("invalid_pairing", "The pairing code or link is not valid.")
	}

	baseInput := serverInput
	if baseInput == "" {
		if !usedLink || linkBase == "" {
			return PairTarget{}, connectErr("server_url_required", "Enter the server URL as well, because a pairing code alone does not contain an address.")
		}
		baseInput = linkBase
	}

	normalized, u, cerr := NormalizeServerURL(baseInput)
	if cerr != nil {
		return PairTarget{}, cerr
	}
	if serverInput == "" && isLoopbackHost(u.Hostname()) {
		return PairTarget{}, connectErr("loopback_link", "The pairing link points to localhost, which the add-on cannot reach. Enter the server's LAN or public URL above.")
	}
	return PairTarget{ServerURL: normalized, Code: code}, nil
}

// UpstreamClient talks to OpenCode servers for pairing and verification. It
// never follows redirects, so pairing codes and passwords are not forwarded to
// a different host.
type UpstreamClient struct {
	transport *http.Transport
	api       *http.Client
}

// NewUpstreamClient builds the shared TLS configuration and HTTP transport.
// caFile is optional; when set, its PEM certificates are added to the system
// roots for all upstream connections.
func NewUpstreamClient(caFile string) (*UpstreamClient, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pemData, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read CA certificate %s: %w", caFile, err)
		}
		if len(pemData) > 1<<20 {
			return nil, fmt.Errorf("CA certificate %s is too large", caFile)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemData) {
			return nil, fmt.Errorf("CA certificate %s contains no usable PEM certificate", caFile)
		}
		tlsConfig.RootCAs = pool
	}

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		TLSClientConfig:       tlsConfig,
	}

	api := &http.Client{
		Transport: transport,
		Timeout:   35 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &UpstreamClient{transport: transport, api: api}, nil
}

// Transport returns the shared upstream transport for the reverse proxy.
func (c *UpstreamClient) Transport() http.RoundTripper {
	return c.transport
}

func basicAuthHeader(secret string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(opencodeBasicUser+":"+secret))
}

func (c *UpstreamClient) newRequest(ctx context.Context, method, target, secret, accept string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", defaultUserAgent)
	if secret != "" {
		req.Header.Set("Authorization", basicAuthHeader(secret))
	}
	return req, nil
}

func (c *UpstreamClient) RedeemPairCode(ctx context.Context, baseURL, code string) (string, *ConnectError) {
	endpoint := baseURL + "/auth/connect/" + url.PathEscape(code)
	req, err := c.newRequest(ctx, http.MethodGet, endpoint, "", "application/json")
	if err != nil {
		return "", connectErr("invalid_server_url", "The server URL is not valid.")
	}
	resp, err := c.api.Do(req)
	if err != nil {
		return "", upstreamNetworkError(err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusOK:
		// Continue below.
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusGone:
		return "", connectErr("pair_expired", "The pairing link is expired or has already been used. Create a new link with `opencode pair`.")
	case resp.StatusCode == http.StatusForbidden:
		return "", connectErr("pair_forbidden", "The server forbids pairing. Check its remote-access policy.")
	case resp.StatusCode == http.StatusNotFound:
		return "", connectErr("pair_failed", "The server did not recognize the pairing endpoint. Is this an OpenCode V2 server?")
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return "", redirectError(resp)
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return "", connectErrDetail("pair_failed", "The server could not create a pairing session right now.", fmt.Sprintf("HTTP %d", resp.StatusCode))
	default:
		return "", connectErrDetail("pair_failed", "The server rejected the pairing request.", fmt.Sprintf("HTTP %d", resp.StatusCode))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxControlBody+1))
	if err != nil {
		return "", connectErr("pair_failed", "The server response could not be read.")
	}
	if len(body) > maxControlBody {
		return "", connectErr("pair_failed", "The server response was unexpectedly large.")
	}
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); ct != "" && !strings.Contains(ct, "json") {
		return "", connectErr("upstream_not_opencode", "The server did not answer like an OpenCode server.")
	}
	var payload struct {
		Token string `json:"token"`
		Data  *struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", connectErr("upstream_not_opencode", "The server did not answer like an OpenCode server.")
	}
	token := strings.TrimSpace(payload.Token)
	if token == "" && payload.Data != nil {
		token = strings.TrimSpace(payload.Data.Token)
	}
	if !validSecret(token) {
		return "", connectErr("upstream_not_opencode", "The server's pairing response contained no usable session token.")
	}
	return token, nil
}

func (c *UpstreamClient) FetchInfo(ctx context.Context, baseURL, secret string) (ServerInfo, *ConnectError) {
	req, err := c.newRequest(ctx, http.MethodGet, baseURL+"/api/info", secret, "application/json")
	if err != nil {
		return ServerInfo{}, connectErr("invalid_server_url", "The server URL is not valid.")
	}
	resp, err := c.api.Do(req)
	if err != nil {
		return ServerInfo{}, upstreamNetworkError(err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return ServerInfo{}, connectErr("upstream_unauthorized", "The server rejected the credentials.")
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return ServerInfo{}, redirectError(resp)
	default:
		return ServerInfo{}, connectErrDetail("upstream_not_opencode", "The server did not answer /api/info like an OpenCode V2 server.", fmt.Sprintf("HTTP %d", resp.StatusCode))
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ServerInfo{}, connectErr("upstream_not_opencode", "The server's /api/info response could not be read.")
	}
	var payload struct {
		Version  string   `json:"version"`
		Hostname string   `json:"hostname"`
		URLs     []string `json:"urls"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ServerInfo{}, connectErr("upstream_not_opencode", "The server's /api/info response was not valid JSON.")
	}
	if strings.TrimSpace(payload.Version) == "" {
		return ServerInfo{}, connectErr("upstream_not_opencode", "The server did not identify itself as OpenCode V2.")
	}
	info := ServerInfo{
		Version:  truncateString(strings.TrimSpace(payload.Version), 128),
		Hostname: truncateString(strings.TrimSpace(payload.Hostname), 255),
	}
	for _, candidate := range payload.URLs {
		if len(info.URLs) >= 20 {
			break
		}
		if candidate = strings.TrimSpace(candidate); candidate != "" {
			info.URLs = append(info.URLs, truncateString(candidate, 512))
		}
	}
	return info, nil
}

// CheckWebUI makes sure the server actually serves the OpenCode web app that
// this add-on proxies. An API-only server cannot be used meaningfully.
func (c *UpstreamClient) CheckWebUI(ctx context.Context, baseURL, secret string) *ConnectError {
	req, err := c.newRequest(ctx, http.MethodGet, baseURL+"/", secret, "text/html,application/xhtml+xml")
	if err != nil {
		return connectErr("invalid_server_url", "The server URL is not valid.")
	}
	resp, err := c.api.Do(req)
	if err != nil {
		return upstreamNetworkError(err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return connectErr("upstream_unauthorized", "The server rejected the credentials.")
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return redirectError(resp)
	default:
		return connectErr("no_web_ui", "The server does not serve the OpenCode web interface. The add-on needs a V2 server with its web UI enabled.")
	}
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); !strings.Contains(ct, "text/html") {
		return connectErr("no_web_ui", "The server does not serve the OpenCode web interface at its root URL.")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	if err != nil {
		return connectErr("no_web_ui", "The server's web interface could not be read.")
	}
	lower := strings.ToLower(string(body))
	if !strings.Contains(lower, "<html") && !strings.Contains(lower, "<!doctype html") {
		return connectErr("no_web_ui", "The server does not serve the OpenCode web interface at its root URL.")
	}
	return nil
}

func validSecret(secret string) bool {
	if secret == "" || len(secret) > maxTokenLength {
		return false
	}
	for _, r := range secret {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func redirectError(resp *http.Response) *ConnectError {
	detail := fmt.Sprintf("HTTP %d", resp.StatusCode)
	if loc := resp.Header.Get("Location"); loc != "" {
		detail += " → " + truncateString(loc, 300)
	}
	return connectErrDetail("upstream_redirect", "The server redirected the request. Enter the final server URL (for example the https:// address) directly.", detail)
}

func upstreamNetworkError(err error) *ConnectError {
	detail := rootCause(err).Error()
	code := "upstream_unreachable"
	message := "The OpenCode server could not be reached."

	var unknownAuthority x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	var certInvalid x509.CertificateInvalidError
	if errors.As(err, &unknownAuthority) || errors.As(err, &hostnameErr) || errors.As(err, &certInvalid) {
		code = "upstream_tls"
		message = "The server's TLS certificate is not trusted. Add its CA certificate in the add-on configuration if it is self-signed."
	} else if errors.Is(err, context.DeadlineExceeded) {
		code = "upstream_timeout"
		message = "The OpenCode server did not answer in time."
	} else {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			code = "upstream_timeout"
			message = "The OpenCode server did not answer in time."
		} else if strings.Contains(strings.ToLower(detail), "tls") || strings.Contains(strings.ToLower(detail), "certificate") {
			code = "upstream_tls"
			message = "The TLS connection to the server failed. Check the server URL and its certificate."
		}
	}
	return connectErrDetail(code, message, truncateString(detail, 300))
}

func rootCause(err error) error {
	for {
		switch e := err.(type) {
		case *url.Error:
			if e.Err == nil {
				return err
			}
			err = e.Err
		default:
			return err
		}
	}
}

func truncateString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
