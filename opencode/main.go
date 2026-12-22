// Command opencode-ha is the Home Assistant add-on backend. It pairs with a
// single OpenCode V2 server using the official pairing flow and reverse
// proxies that server's web interface through Home Assistant ingress.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"opencode-ha/internal/addon"
)

type options struct {
	CACertificate string `json:"ca_certificate"`
}

func main() {
	port := flag.String("port", envOr("PORT", "8099"), "TCP port to listen on")
	dataDir := flag.String("data-dir", envOr("DATA_DIR", "/data"), "persistent data directory")
	flag.Parse()

	logger := newLogger(envOr("LOG_LEVEL", "info"))
	if err := run(logger, *port, *dataDir); err != nil {
		logger.Error("add-on stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger, port, dataDir string) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}

	opts, err := readOptions(filepath.Join(dataDir, "options.json"))
	if err != nil {
		return err
	}
	caFile := strings.TrimSpace(opts.CACertificate)
	if caFile != "" {
		caFile, err = validateCAFile(caFile, "/ssl")
		if err != nil {
			return err
		}
	}

	store, err := addon.NewStore(filepath.Join(dataDir, "state.json"))
	if err != nil {
		return fmt.Errorf("load connection state: %w", err)
	}
	upstream, err := addon.NewUpstreamClient(caFile)
	if err != nil {
		return err
	}

	var extraIPs []netip.Addr
	for _, raw := range strings.Split(os.Getenv("ALLOWED_CLIENT_IPS"), ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		addr, err := netip.ParseAddr(raw)
		if err != nil {
			return fmt.Errorf("ALLOWED_CLIENT_IPS contains an invalid address %q", raw)
		}
		extraIPs = append(extraIPs, addr)
	}

	handler := addon.NewServer(addon.Config{
		Store:      store,
		Upstream:   upstream,
		Logger:     logger,
		AllowedIPs: extraIPs,
	})

	httpServer := &http.Server{
		Addr:              ":" + port,
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		// No ReadTimeout or WriteTimeout: uploads, SSE streams, and terminal
		// WebSockets are long-lived and must not be cut off by the server.
		MaxHeaderBytes: 1 << 20,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("OpenCode Home Assistant add-on listening",
			"version", addon.AddonVersion,
			"address", httpServer.Addr,
			"data_dir", dataDir,
			"custom_ca", caFile != "",
		)
		err := httpServer.ListenAndServe()
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			_ = httpServer.Close()
		}
		return nil
	}
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: lvl}))
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func readOptions(path string) (options, error) {
	var opts options
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return opts, nil
	}
	if err != nil {
		return opts, fmt.Errorf("read add-on options: %w", err)
	}
	if len(raw) > 64<<10 {
		return opts, fmt.Errorf("add-on options file %s is unexpectedly large", path)
	}
	if err := json.Unmarshal(raw, &opts); err != nil {
		return opts, fmt.Errorf("parse add-on options: %w", err)
	}
	return opts, nil
}

// validateCAFile restricts custom CA certificates to the read-only /ssl share
// and resolves symlinks before checking the location.
func validateCAFile(filePath, allowedRoot string) (string, error) {
	if !filepath.IsAbs(filePath) {
		return "", fmt.Errorf("ca_certificate must be an absolute path inside %s", allowedRoot)
	}
	clean := filepath.Clean(filePath)
	root := filepath.Clean(allowedRoot)
	if !strings.HasPrefix(clean, root+string(filepath.Separator)) {
		return "", fmt.Errorf("ca_certificate must point to a file inside %s", root)
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", fmt.Errorf("ca_certificate %s: %w", clean, err)
	}
	if !strings.HasPrefix(resolved, root+string(filepath.Separator)) {
		return "", fmt.Errorf("ca_certificate must resolve to a file inside %s", root)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("ca_certificate %s: %w", clean, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("ca_certificate %s is not a regular file", clean)
	}
	return resolved, nil
}
