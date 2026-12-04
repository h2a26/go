package main

import (
	"context"
	"crypto/tls"
	"testing"
	"time"

	"github.com/h2a26/go/tools/devicesim/fakegw"
	"github.com/h2a26/go/tools/internal/testjwt"
)

func TestFloodAgainstFake(t *testing.T) {
	k, _ := testjwt.Generate("k")
	v, _ := testjwt.NewVerifier(testjwt.JWKS{Keys: []testjwt.JWK{k.Public()}})
	srvTLS, _, err := fakegw.SelfSigned("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := fakegw.Listen("127.0.0.1:0", srvTLS, fakegw.New(fakegw.Config{Verifier: v}).Handler())
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	res, err := flood(context.Background(), srv.Addr, nil, 100, 500*time.Millisecond, 200*time.Millisecond, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	// The fake has no auth deadline, so connections are held until -hold.
	if res.Attempts != 50 || res.Completed != 50 || res.HeldFor.Count != 50 {
		t.Fatalf("%+v", res)
	}
}
