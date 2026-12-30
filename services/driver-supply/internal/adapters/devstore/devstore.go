// Package devstore is the local stand-in for the S3 bucket driver-documents (driver-supply
// TSD §5.8): signed PUT and GET URLs with S3's behaviour, and files sealed on disk. main
// refuses it outside ENV=local.
package devstore

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/h2a26/go/services/driver-supply/internal/app"
)

// Checksum is the header S3 checks an upload's SHA-256 with.
const Checksum = "X-Amz-Checksum-Sha256"

// Crypto seals the files and keys the signatures (internal/fieldcrypt).
type Crypto interface {
	Seal(plain []byte, aad string) ([]byte, error)
	Open(sealed []byte, aad string) ([]byte, error)
	Index(purpose string, parts ...string) []byte
}

// Store keeps photos in Dir and signs URLs under BaseURL, where its handler is served.
type Store struct {
	Dir, BaseURL string
	Crypto       Crypto
	Now          func() time.Time
}

var _ app.ObjectStore = (*Store)(nil)

var validKey = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) sign(method, key, expires, contentType, size, sum string) string {
	m := hmac.New(sha256.New, s.Crypto.Index("devstore"))
	m.Write([]byte(strings.Join([]string{method, key, expires, contentType, size, sum}, "\n")))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *Store) url(method, key, contentType, size, sum string, until time.Time) string {
	exp := strconv.FormatInt(until.Unix(), 10)
	q := url.Values{"expires": {exp}, "signature": {s.sign(method, key, exp, contentType, size, sum)}}
	return strings.TrimSuffix(s.BaseURL, "/") + "/" + key + "?" + q.Encode()
}

// SignPut implements app.ObjectStore.
func (s *Store) SignPut(_ context.Context, key, contentType string, size int64, sum []byte, ttl time.Duration) (app.SignedURL, error) {
	until, b64 := s.now().Add(ttl), base64.StdEncoding.EncodeToString(sum)
	return app.SignedURL{URL: s.url(http.MethodPut, key, contentType, strconv.FormatInt(size, 10), b64, until), ExpiresAt: until,
		Headers: [][2]string{{"Content-Type", contentType}, {Checksum, b64}}}, nil
}

// SignGet implements app.ObjectStore.
func (s *Store) SignGet(_ context.Context, key string, ttl time.Duration) (app.SignedURL, error) {
	until := s.now().Add(ttl)
	return app.SignedURL{URL: s.url(http.MethodGet, key, "", "", "", until), ExpiresAt: until}, nil
}

func (s *Store) read(key string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(s.Dir, key))
	if err != nil {
		return nil, err
	}
	return s.Crypto.Open(b, "document/"+key)
}

// Stat implements app.ObjectStore.
func (s *Store) Stat(_ context.Context, key string) (int64, []byte, bool, error) {
	b, err := s.read(key)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil, false, nil
	}
	if err != nil {
		return 0, nil, false, err
	}
	sum := sha256.Sum256(b)
	return int64(len(b)), sum[:], true, nil
}

// Delete implements app.ObjectStore; a missing object is fine.
func (s *Store) Delete(_ context.Context, key string) error {
	if !validKey.MatchString(key) {
		return errors.New("devstore: bad key")
	}
	if err := os.Remove(filepath.Join(s.Dir, key)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// ServeHTTP takes the signed PUTs and GETs.
func (s *Store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key, q := strings.TrimPrefix(r.URL.Path, "/"), r.URL.Query()
	contentType, size, sum := "", "", ""
	switch r.Method {
	case http.MethodPut:
		contentType, size, sum = r.Header.Get("Content-Type"), strconv.FormatInt(r.ContentLength, 10), r.Header.Get(Checksum)
	case http.MethodGet:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	exp, _ := strconv.ParseInt(q.Get("expires"), 10, 64)
	want := s.sign(r.Method, key, q.Get("expires"), contentType, size, sum)
	if !validKey.MatchString(key) || !hmac.Equal([]byte(want), []byte(q.Get("signature"))) || s.now().Unix() > exp {
		http.Error(w, "the signature does not match, or the link is too old", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPut {
		s.put(w, r, key, sum)
		return
	}
	b, err := s.read(key)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
}

func (s *Store) put(w http.ResponseWriter, r *http.Request, key, sum string) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, r.ContentLength))
	if err != nil {
		http.Error(w, "the photo did not arrive whole", http.StatusBadRequest)
		return
	}
	got := sha256.Sum256(b)
	if base64.StdEncoding.EncodeToString(got[:]) != sum {
		http.Error(w, "the checksum does not match", http.StatusBadRequest)
		return
	}
	sealed, err := s.Crypto.Seal(b, "document/"+key)
	if err == nil {
		err = os.MkdirAll(s.Dir, 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(s.Dir, key), sealed, 0o600)
	}
	if err != nil {
		http.Error(w, "not stored", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}
