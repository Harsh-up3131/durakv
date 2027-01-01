package gateway

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"fmt"
	"net/http"
	"strings"
	"time"
)

//go:embed page
var pageFiles embed.FS

// The page may load only its own files and talk only to this site. Trusted
// types make the browser refuse to turn any text into HTML.
const pagePolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'; require-trusted-types-for 'script'"

func addPage(mux *http.ServeMux) {
	for path, name := range map[string]string{
		"/{$}":       "index.html",
		"/manual":    "manual.html",
		"/style.css": "style.css",
		"/app.js":    "app.js",
		"/icon.svg":  "icon.svg",

		"/fonts/hanken-grotesk.woff2": "fonts/hanken-grotesk.woff2",
		"/fonts/jetbrains-mono.woff2": "fonts/jetbrains-mono.woff2",
	} {
		content, err := pageFiles.ReadFile("page/" + name)
		if err != nil {
			panic(err) // a mistake in the list above
		}
		tag := fmt.Sprintf(`"%x"`, sha256.Sum256(content))
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Content-Security-Policy", pagePolicy)
			if strings.HasSuffix(name, ".woff2") {
				h.Set("Content-Type", "font/woff2") // not known on every system
			}
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Cache-Control", "no-cache") // ask each time, but download only after a change
			h.Set("ETag", tag)
			http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(content))
		})
	}
}
