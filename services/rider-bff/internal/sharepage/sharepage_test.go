package sharepage_test

import (
	"io"
	"net/http"
	"net/http/httptest"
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
	sharepage.Handler(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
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
	if !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "http") || strings.Contains(csp, "unsafe") {
		t.Errorf("Content-Security-Policy %q", csp)
	}
	if strings.Contains(res.body, "AAAAAAAA") {
		t.Error("the page repeats the link's secret")
	}
	files := regexp.MustCompile(`(?:src|href)="([^"]+)"`).FindAllStringSubmatch(res.body, -1)
	if len(files) != 3 {
		t.Fatalf("%d references, want the style, the script and 999", len(files))
	}
	for _, f := range files {
		if f[1] == "tel:999" {
			continue
		}
		if res := get(t, f[1]); res.status != http.StatusOK || res.body == "" || strings.Contains(res.body, "://") {
			t.Errorf("%s: %d, or it names another site", f[1], res.status)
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
