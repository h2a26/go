// Package sharepage is the web page behind a shared link (SAF-FR-04, trust-safety TSD §5.2 and
// §13.14). The page is the same for every trip and link: its script reads the trip from
// GET /v1/s/{token}, which checks the link and has the rate limit.
package sharepage

import (
	"bytes"
	"compress/gzip"
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
)

//go:embed www
var www embed.FS

// policy lets the page load only what this server and our map server send: the link is a secret
// and the car's place is personal data, so no other company's code or address is on the page.
const policy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'%s; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

var types = map[string]string{
	".html": "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".mjs":  "text/javascript; charset=utf-8",
	".json": "application/json",
	".txt":  "text/plain; charset=utf-8",
	".png":  "image/png",
}

type file struct {
	typ, cache string
	raw, gz    []byte // gz is nil for pictures, which are compressed already
}

// Handler serves the page and its files under /s/, and everything else through next. mapURL is
// where the map's tiles and label fonts are (maps TSD §12); without it the page has no map.
func Handler(next http.Handler, mapURL string) (http.Handler, error) {
	csp := fmt.Sprintf(policy, "")
	if mapURL != "" {
		u, err := url.Parse(mapURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.ContainsAny(mapURL, " ;,\"'<>") {
			return nil, fmt.Errorf("the map's address must be an http(s) address, not %q", mapURL)
		}
		csp = fmt.Sprintf(policy, " "+u.Scheme+"://"+u.Host)
	}
	files, err := load(strings.TrimRight(mapURL, "/"))
	if err != nil {
		return nil, err
	}
	serve := func(w http.ResponseWriter, r *http.Request, f file) {
		h := w.Header()
		h.Set("Cache-Control", f.cache)
		h.Set("Content-Type", f.typ)
		h.Set("Content-Security-Policy", csp)
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		body := f.raw
		if f.gz != nil {
			h.Set("Vary", "Accept-Encoding")
			if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				h.Set("Content-Encoding", "gzip")
				body = f.gz
			}
		}
		_, _ = w.Write(body)
	}
	page := files["page.html"]
	delete(files, "page.html")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /s/{token}", func(w http.ResponseWriter, r *http.Request) { serve(w, r, page) })
	mux.HandleFunc("GET /s/assets/{file...}", func(w http.ResponseWriter, r *http.Request) {
		f, ok := files[r.PathValue("file")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		serve(w, r, f)
	})
	mux.Handle("/", next)
	return mux, nil
}

// load reads the files once and compresses them once: the map's code is 1.5 MB, and 0.4 MB sent.
func load(mapURL string) (map[string]file, error) {
	files := map[string]file{}
	root, err := fs.Sub(www, "www")
	if err != nil {
		return nil, err
	}
	err = fs.WalkDir(root, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		f := file{typ: types[path.Ext(name)], cache: "public, max-age=300"}
		if f.typ == "" {
			return fmt.Errorf("%s: unknown type", name)
		}
		if f.raw, err = fs.ReadFile(root, name); err != nil {
			return err
		}
		switch {
		case name == "page.html":
			f.cache = "no-store" // the address holds the link's secret
			f.raw = bytes.Replace(f.raw, []byte("{{map}}"), []byte(mapURL), 1)
		case strings.HasPrefix(name, "lib/"):
			f.cache = "public, max-age=31536000, immutable" // the name has the version
		}
		if f.typ != types[".png"] {
			var b bytes.Buffer
			z := gzip.NewWriter(&b)
			if _, err = z.Write(f.raw); err != nil {
				return err
			}
			if err = z.Close(); err != nil {
				return err
			}
			f.gz = b.Bytes()
		}
		files[name] = f
		return nil
	})
	return files, err
}
