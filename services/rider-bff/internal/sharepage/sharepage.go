// Package sharepage is the web page behind a shared link (SAF-FR-04, trust-safety TSD §5.2 and
// §13.14). The page is the same for every trip and link: its script reads the trip from
// GET /v1/s/{token}, which checks the link and has the rate limit.
package sharepage

import (
	"embed"
	"net/http"
)

//go:embed www
var www embed.FS

// policy lets the page load only what this server sends: the link is a secret and the car's
// place is personal data, so no other company's code or address is on the page.
const policy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

var assets = map[string]string{
	"page.css": "text/css; charset=utf-8",
	"page.js":  "text/javascript; charset=utf-8",
}

// Handler serves the page and its files under /s/, and everything else through next.
func Handler(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /s/{token}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store") // the address holds the link's secret
		write(w, "page.html", "text/html; charset=utf-8")
	})
	mux.HandleFunc("GET /s/assets/{file}", func(w http.ResponseWriter, r *http.Request) {
		typ, ok := assets[r.PathValue("file")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=300")
		write(w, r.PathValue("file"), typ)
	})
	mux.Handle("/", next)
	return mux
}

func write(w http.ResponseWriter, file, contentType string) {
	b, err := www.ReadFile("www/" + file)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Security-Policy", policy)
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	_, _ = w.Write(b)
}
