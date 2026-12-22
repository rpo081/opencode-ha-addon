# AGENTS.md

## What this repo is

- Home Assistant add-on repository; only `opencode/` is an add-on (`opencode/config.yaml`). Root `README.md`, `opencode/DOCS.md`, and `opencode/CHANGELOG.md` are German; UI strings are DE/EN.
- The add-on is a Go pairing client + reverse proxy for any OpenCode V2 server, not an OpenCode server or model runtime. It redeems `GET <server>/auth/connect/<code>` with `Accept: application/json` (or stores a password), then proxies that server's own web UI through Home Assistant ingress.
- Go 1.25, standard library only (`go.mod` has no dependencies). No Makefile; GitHub Actions (`.github/workflows/ci.yml`) runs gofmt/vet/tests, an arm64 cross-build, and a Docker build. Add-on builds come from `opencode/`, not the repo root.
- There is no prebuilt `image:` in `config.yaml`; Home Assistant builds on device. `opencode/.dockerignore` excludes tests, Markdown, PNGs, and translations from the build context.

## Commands (run from `opencode/`)

- Go is often not installed on the host; use Docker:
  ```bash
  docker run --rm -v "$PWD":/src -w /src golang:1.25-alpine \
    sh -c 'gofmt -l . && go vet ./... && go test ./...'
  ```
- Focused test: append `-run TestName`; package-level: `go test ./internal/addon`.
- Build image: `docker build -t opencode-ha:dev .`
- If adding a Go module, commit `go.sum` and update `Dockerfile` (it currently copies only `go.mod`/source; there is no `go mod download` layer).

## Architecture

- `main.go`: flags/env (`-port`/`PORT` 8099, `-data-dir`/`DATA_DIR` `/data`, `LOG_LEVEL`, `ALLOWED_CLIENT_IPS`), reads `options.json`, validates `ca_certificate` resolves inside `/ssl` and loads it into the TLS root pool. Insecure skip-verify is intentionally absent.
- `internal/addon/server.go`: all routes. `/_opencode/...` is the add-on management API/pages; everything else goes to the proxy. It only accepts Supervisor `172.30.32.2` and loopback (plus `ALLOWED_CLIENT_IPS`). A local Docker smoke test through a published port gets 403 unless you pass `-e ALLOWED_CLIENT_IPS=<docker bridge gateway>`.
- HA ingress strips `/api/hassio_ingress/<token>` before forwarding; the add-on sees `/...` and uses `X-Forwarded-Prefix` (fallback `X-Ingress-Path`) only to build external links/redirects. `panel_admin: true` is enforced by HA, not by this code; the add-on has no HA API permissions.
- `internal/addon/pairing.go`: URL/link/QR parsing, upstream client, no redirect following for pairing/verification, TLS/CA tests. `state.go`: one connection in `/data/state.json` mode `0600`; `Generation` must stay strictly increasing so a late 401 from an old connection cannot mark a new one for repair.
- `internal/addon/proxy.go`: reverse proxy. `FlushInterval: -1` and no server write timeout are required for SSE and terminal WebSockets.
- `web/`: embedded `setup.html`, `offline.html`, `embed.js` (see `web/embed.go`). No frontend build step. Setup page placeholders (`__ADDON_BASE__`, `__APP_BASE__`) are filled per request; UI dictionaries live in the pages.

## Deliberate proxy constraints (do not "fix" casually)

- Strip all browser `Cookie` upstream and all `Set-Cookie` downstream. Strip HA headers (`X-Remote-User-*`, `X-Hass-*`, `X-Supervisor-*`, `X-Ingress-*`, `X-Forwarded-*`) and never expose the stored secret/token in responses or logs. Always inject Basic auth `opencode:<secret>` and rewrite `Host`, `Origin`, `Referer`, `Sec-Fetch-Site` to the upstream origin. Tests assert this.
- Rewrite `Location`, `Content-Location`, and `Refresh` with the ingress prefix. Strip CSP `frame-ancestors`, `X-Frame-Options`, HSTS, `Alt-Svc`, `Clear-Site-Data`, and auth challenges. This is why `config.yaml` requires Home Assistant `2026.12.0` before trusting the prefix header.
- `/sw.js` is intentionally replaced by `serviceWorkerPassthrough` with no fetch handler, so OpenCode's caching worker cannot hide repair/offline pages or accumulate caches per ingress path.
- App-document navigation requests force `Accept-Encoding: identity`; `injectManageButton` inserts `<prefix>/_opencode/embed.js` before `</body>`/`</html>` in the HTML response. That side tab is the only in-app route to disconnect/re-pair. API responses, non-navigation HTML, and oversized HTML are intentionally left untouched.
- Any upstream `401` maps to repair state (generation-checked): navigation gets the setup page, APIs get JSON `needs_repair`; never forward `WWW-Authenticate`.
- Management POSTs (`/_opencode/api/connect`, `/_opencode/api/disconnect`) require `X-OpenCode-Addon: 1` and `Content-Type: application/json`.
- Logging must stay secret-free: no pairing input, password, token, raw reverse-proxy error text, or query strings.

## Change checklist

- Keep the version in sync across `opencode/config.yaml` (`version`), `internal/addon/server.go` (`AddonVersion`), the OCI label in `opencode/Dockerfile`, and `opencode/CHANGELOG.md`.
- Update `opencode/DOCS.md` and root `README.md` for user-visible behavior or options; keep German docs and DE/EN UI strings.
- Run the gofmt/vet/test command above. Proxy, HTML injection, or service-worker changes also need a real-browser check under an ingress-like prefix against a real OpenCode server: there is no committed browser E2E suite, and unit tests cannot catch CSP/worker/fetch failures. Docs currently state verification against OpenCode 2.6.7; only change that after re-testing.
