// Package web holds the page the service serves beside its API. The page is
// a client of the /v1 API like the command line: it reads the views and the
// event stream, acts through the same endpoints, and needs no handler of its
// own.
//
// The page is built from the ftlui custom elements. The file ftlui.js under
// ftlui is the library's standalone build, copied in unchanged.
package web

import (
	"embed"
	"net/http"
	"strconv"
)

//go:embed index.html app.js style.css favicon.svg fonts ftlui
var assets embed.FS

type asset struct {
	name        string
	contentType string
}

var paths = map[string]asset{
	"/":            {"index.html", "text/html; charset=utf-8"},
	"/app.js":      {"app.js", "text/javascript; charset=utf-8"},
	"/style.css":   {"style.css", "text/css; charset=utf-8"},
	"/favicon.svg": {"favicon.svg", "image/svg+xml"},

	"/ftlui.js":         {"ftlui/ftlui.js", "text/javascript; charset=utf-8"},
	"/ftlui-tokens.css": {"ftlui/tokens.css", "text/css; charset=utf-8"},

	"/fonts/Jersey10-Regular.woff2":        {"fonts/jersey-10/Jersey10-Regular.woff2", "font/woff2"},
	"/fonts/PixelifySans-Variable.woff2":   {"fonts/pixelify-sans/PixelifySans-Variable.woff2", "font/woff2"},
	"/fonts/InstrumentSans-Variable.woff2": {"fonts/instrument-sans/InstrumentSans-Variable.woff2", "font/woff2"},
	"/fonts/JetBrainsMono-Variable.woff2":  {"fonts/jetbrains-mono/JetBrainsMono-Variable.woff2", "font/woff2"},
}

const policy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; media-src 'self' blob:; img-src 'self' data:; font-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// Serve writes the page file at r's path for a GET or HEAD request and
// reports whether it did; it writes nothing for any other request.
func Serve(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	file, ok := paths[r.URL.Path]
	if !ok {
		return false
	}
	content, err := assets.ReadFile(file.name)
	if err != nil {
		return false
	}
	h := w.Header()
	h.Set("Content-Type", file.contentType)
	h.Set("Cache-Control", "no-cache")
	h.Set("Content-Security-Policy", policy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Length", strconv.Itoa(len(content)))
	w.WriteHeader(http.StatusOK)
	w.Write(content)
	return true
}
