package sharepage_test

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/h2a26/go/services/rider-bff/internal/sharepage"
)

type answer struct {
	status int
	header http.Header
	body   string
}

func get(t *testing.T, path string) answer {
	t.Helper()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	rec := httptest.NewRecorder()
	h, err := sharepage.Handler(next, "https://map.test/")
	if err != nil {
		t.Fatal(err)
	}
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	res := rec.Result()
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer{res.StatusCode, res.Header, string(b)}
}

// The page says nothing about the trip itself, is not kept or indexed, sends no address to
// other sites and loads nothing from them.
func TestPage(t *testing.T) {
	res := get(t, "/s/AAAAAAAAAAAAAAAAAAAAAA")
	if res.status != http.StatusOK || !strings.HasPrefix(res.header.Get("Content-Type"), "text/html") {
		t.Fatalf("page %d %s", res.status, res.header.Get("Content-Type"))
	}
	for k, want := range map[string]string{"Cache-Control": "no-store", "Referrer-Policy": "no-referrer",
		"X-Robots-Tag": "noindex, nofollow", "X-Content-Type-Options": "nosniff"} {
		if got := res.header.Get(k); got != want {
			t.Errorf("%s %q, want %q", k, got, want)
		}
	}
	csp := res.header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || strings.Count(csp, "http") != 1 || strings.Contains(csp, "unsafe") ||
		!strings.Contains(csp, "connect-src 'self' https://map.test;") {
		t.Errorf("Content-Security-Policy %q", csp)
	}
	if strings.Contains(res.body, "AAAAAAAA") {
		t.Error("the page repeats the link's secret")
	}
	files := regexp.MustCompile(`(?:src|href)="([^"]+)"`).FindAllStringSubmatch(res.body, -1)
	if len(files) != 4 {
		t.Fatalf("%d references, want the style, the script, the map's credit and 999", len(files))
	}
	for _, f := range files {
		if f[1] == "tel:999" || f[1] == "https://www.openstreetmap.org/copyright" {
			continue
		}
		if res := get(t, f[1]); res.status != http.StatusOK || res.body == "" || strings.Contains(res.body, "://") {
			t.Errorf("%s: %d, or it names another site", f[1], res.status)
		}
	}
}

// Everything the script loads is here, and the libraries' names carry their version, because
// browsers keep them for a year.
func TestMapFiles(t *testing.T) {
	js := get(t, "/s/assets/page.js").body
	files := regexp.MustCompile(`'(/s/assets/[^'$]+)'`).FindAllStringSubmatch(js, -1)
	if len(files) != 4 {
		t.Fatalf("%d files, want the map's code, its worker, the tile reader and the style", len(files))
	}
	for _, f := range files {
		res := get(t, f[1])
		if res.status != http.StatusOK || res.body == "" {
			t.Errorf("%s: %d", f[1], res.status)
		}
		lib := strings.Contains(f[1], "/lib/")
		if lib != strings.Contains(res.header.Get("Cache-Control"), "immutable") || lib != regexp.MustCompile(`-\d+\.\d+\.\d+\.`).MatchString(f[1]) {
			t.Errorf("%s: Cache-Control %q", f[1], res.header.Get("Cache-Control"))
		}
	}
	for _, c := range []string{"white", "silver", "grey", "black", "red", "blue", "brown", "green"} {
		if res := get(t, "/s/assets/cars/"+c+".png"); res.header.Get("Content-Type") != "image/png" {
			t.Errorf("no picture of a %s car", c)
		}
	}
	if res := get(t, "/s/assets/lib/licences.txt"); !strings.Contains(res.body, "MapLibre contributors") {
		t.Error("the libraries' licences are not served")
	}
}

// The page's colours are the design's (design/figma/tokens.json), the map's included.
func TestColoursAreTheDesigns(t *testing.T) {
	b, err := os.ReadFile("../../../../design/figma/tokens.json")
	if err != nil {
		t.Fatal(err)
	}
	var tokens struct {
		Colour map[string]string `json:"colour"`
	}
	if err := json.Unmarshal(b, &tokens); err != nil {
		t.Fatal(err)
	}
	ours := map[string]bool{"#fff": true}
	for _, c := range tokens.Colour {
		ours[c] = true
	}
	for _, f := range []string{"/s/AAAAAAAAAAAAAAAAAAAAAA", "/s/assets/page.css", "/s/assets/page.js", "/s/assets/map.json"} {
		found := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`).FindAllString(get(t, f).body, -1)
		if len(found) == 0 {
			t.Errorf("no colours in %s", f)
		}
		for _, c := range found {
			if !ours[c] {
				t.Errorf("%s: %s is not in the design's colours", f, c)
			}
		}
	}
}

func TestCompressed(t *testing.T) {
	h, err := sharepage.Handler(http.NotFoundHandler(), "")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/s/assets/lib/maplibre-gl-6.23.1.mjs", nil)
	req.Header.Set("Accept-Encoding", "gzip, br")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	size := rec.Body.Len()
	z, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(z); err != nil || len(b) < 3*size || rec.Header().Get("Vary") != "Accept-Encoding" {
		t.Errorf("%d bytes sent for %d, %v", size, len(b), err)
	}
}

func TestMapAddress(t *testing.T) {
	for _, bad := range []string{"map.test", "javascript:alert(1)", "https://map.test; script-src *", `https://map.test/"><script>`} {
		if _, err := sharepage.Handler(http.NotFoundHandler(), bad); err == nil {
			t.Errorf("%q was taken as the map's address", bad)
		}
	}
}

func TestOtherPaths(t *testing.T) {
	if res := get(t, "/s/assets/page.html"); res.status != http.StatusNotFound {
		t.Errorf("an unlisted file: %d", res.status)
	}
	for _, p := range []string{"/v1/s/AAAAAAAAAAAAAAAAAAAAAA", "/v1/trips/active"} {
		if res := get(t, p); res.status != http.StatusTeapot {
			t.Errorf("%s did not reach the API: %d", p, res.status)
		}
	}
}
