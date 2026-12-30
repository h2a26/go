package devstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/h2a26/go/internal/fieldcrypt"
	"github.com/h2a26/go/services/driver-supply/internal/app"
)

const key = "0123456789abcdef0123456789abcdef"

func setup(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	crypto, err := fieldcrypt.NewLocal("driver-supply", []byte("devstore-test-secret-0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s := &Store{Dir: t.TempDir(), Crypto: crypto, Now: func() time.Time { return now }}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	s.BaseURL = srv.URL
	return s, &now
}

func send(t *testing.T, method string, u app.SignedURL, body []byte, change func(*http.Request)) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, u.URL, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range u.Headers {
		req.Header.Set(h[0], h[1])
	}
	if change != nil {
		change(req)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

func TestSignedPutAndGet(t *testing.T) {
	s, now := setup(t)
	ctx := context.Background()
	photo := []byte("\xff\xd8 a photo of a licence")
	sum := sha256.Sum256(photo)
	put, err := s.SignPut(ctx, key, "image/jpeg", int64(len(photo)), sum[:], 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := s.Stat(ctx, key); ok || err != nil {
		t.Fatalf("before the upload: %v %v", ok, err)
	}
	// Only the photo that was signed, with its type, is taken.
	if c, _ := send(t, "PUT", put, []byte("another photo of same len"), nil); c == 200 {
		t.Fatal("took other content")
	}
	if c, _ := send(t, "PUT", put, photo, func(r *http.Request) { r.Header.Set("Content-Type", "text/html") }); c != 403 {
		t.Fatalf("other type: %d", c)
	}
	if c, _ := send(t, "GET", put, nil, nil); c != 403 {
		t.Fatalf("read with a PUT link: %d", c)
	}
	other := app.SignedURL{URL: strings.Replace(put.URL, key, strings.Repeat("a", 32), 1), Headers: put.Headers}
	if c, _ := send(t, "PUT", other, photo, nil); c != 403 {
		t.Fatalf("other key: %d", c)
	}
	if c, b := send(t, "PUT", put, photo, nil); c != 200 {
		t.Fatalf("upload: %d %s", c, b)
	}
	size, got, ok, err := s.Stat(ctx, key)
	if err != nil || !ok || size != int64(len(photo)) || !bytes.Equal(got, sum[:]) {
		t.Fatalf("stat: %d %v %v", size, ok, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(s.Dir, key)); bytes.Contains(raw, []byte("licence")) {
		t.Fatal("the file is not sealed")
	}

	get, err := s.SignGet(ctx, key, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if c, b := send(t, "GET", get, nil, nil); c != 200 || !bytes.Equal(b, photo) {
		t.Fatalf("read: %d", c)
	}
	*now = now.Add(6 * time.Minute)
	if c, _ := send(t, "GET", get, nil, nil); c != 403 {
		t.Fatalf("an old link still works: %d", c)
	}
	if err := s.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := s.Stat(ctx, key); ok {
		t.Fatal("still there after delete")
	}
	if s.Delete(ctx, key) != nil || s.Delete(ctx, "../x") == nil {
		t.Fatal("delete again must pass; a bad key must not")
	}
}
