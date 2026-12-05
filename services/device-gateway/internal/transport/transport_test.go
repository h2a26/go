package transport

import (
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/quic-go/quic-go/http3"
)

func TestListenServesHTTP3AndHTTP2OnOnePort(t *testing.T) {
	tlsConf, _, err := SelfSigned("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.Proto) })
	s, err := Listen(Options{Addr: "127.0.0.1:0", TLS: tlsConf}, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	client := &tls.Config{InsecureSkipVerify: true} // the test's own self-signed certificate

	h3 := &http.Client{Transport: &http3.Transport{TLSClientConfig: client}}
	res, err := h3.Get("https://" + s.Addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.ProtoMajor != 3 || string(body) != "HTTP/3.0" || res.Header.Get("Alt-Svc") != "" {
		t.Fatalf("h3: %s %q alt-svc=%q", res.Proto, body, res.Header.Get("Alt-Svc"))
	}

	h2 := &http.Client{Transport: &http.Transport{TLSClientConfig: client, ForceAttemptHTTP2: true}}
	res, err = h2.Get("https://" + s.Addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(res.Body)
	res.Body.Close()
	_, port, _ := net.SplitHostPort(s.Addr)
	if res.ProtoMajor != 2 || string(body) != "HTTP/2.0" || res.Header.Get("Alt-Svc") != `h3=":`+port+`"; ma=86400` {
		t.Fatalf("h2: %s %q alt-svc=%q", res.Proto, body, res.Header.Get("Alt-Svc"))
	}
}

func TestEarlyDataOnlyForReportLocations(t *testing.T) {
	h := Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}), "h3", "")
	for path, want := range map[string]int{reportPath: http.StatusOK, "/rh.device.v1.DeviceService/Subscribe": http.StatusTooEarly} {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.TLS = &tls.ConnectionState{HandshakeComplete: false}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: %d, want %d", path, w.Code, want)
		}
	}
}

func TestCIDGenerator(t *testing.T) {
	if _, err := NewCIDGenerator("zz"); err == nil {
		t.Fatal("accepted a non-hex server ID")
	}
	g, err := NewCIDGenerator("0x0a0b")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := g.GenerateConnectionID()
	b, _ := g.GenerateConnectionID()
	if a.Len() != CIDLen || !bytes.HasPrefix(a.Bytes(), []byte{0x0a, 0x0b}) || bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatalf("%x %x", a.Bytes(), b.Bytes())
	}
}

func TestHandshakeRate(t *testing.T) {
	r := newRate(2)
	first, second, third := r.over(nil), r.over(nil), r.over(nil)
	if first || second || !third {
		t.Fatal("handshake rate limit")
	}
}
