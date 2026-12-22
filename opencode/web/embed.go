// Package web contains the self-contained setup and error pages served by the
// add-on. The pages are embedded into the binary so the container needs no
// static file assets besides its icon.
package web

import (
	"embed"
	"html"
	"strings"
)

//go:embed setup.html offline.html embed.js
var files embed.FS

// EmbedJS returns the script injected into the proxied OpenCode web app. It
// adds a small side tab that leads back to the add-on's connection manager.
func EmbedJS() []byte {
	raw, err := files.ReadFile("embed.js")
	if err != nil {
		panic("embedded file missing: embed.js")
	}
	return raw
}

func render(name string, replacements ...string) []byte {
	raw, err := files.ReadFile(name)
	if err != nil {
		panic("embedded page missing: " + name)
	}
	out := string(raw)
	for i := 0; i+1 < len(replacements); i += 2 {
		out = strings.ReplaceAll(out, replacements[i], html.EscapeString(replacements[i+1]))
	}
	return []byte(out)
}

// Setup returns the pairing and connection-management page. addonBase is the
// externally visible path of the add-on's management endpoints (for example
// /api/hassio_ingress/<token>/_opencode), appBase the externally visible path
// of the proxied OpenCode app.
func Setup(addonBase, appBase string) []byte {
	return render("setup.html",
		"__ADDON_BASE__", addonBase,
		"__APP_BASE__", appBase,
	)
}

// Offline returns the error page shown when a paired server is unreachable.
func Offline(addonBase, appBase, serverURL string) []byte {
	return render("offline.html",
		"__ADDON_BASE__", addonBase,
		"__APP_BASE__", appBase,
		"__SERVER_URL__", serverURL,
	)
}
