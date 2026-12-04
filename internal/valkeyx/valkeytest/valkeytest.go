// Package valkeytest gives integration tests a client on the local Compose stack's Valkey.
// Tests are skipped unless TEST_VALKEY_ADDR is set (make test-integration sets it). Tests
// share the instance, so they must use keys of their own (random ids), not flush it.
package valkeytest

import (
	"context"
	"os"
	"testing"

	"github.com/valkey-io/valkey-go"

	"github.com/h2a26/go/internal/valkeyx"
)

// Client returns a client closed when the test ends.
func Client(t testing.TB) valkey.Client {
	t.Helper()
	addr := os.Getenv("TEST_VALKEY_ADDR")
	if addr == "" {
		t.Skip("TEST_VALKEY_ADDR not set; run `make up` and `make test-integration`")
	}
	cl, err := valkeyx.Open(context.Background(), valkeyx.Config{Addrs: []string{addr}})
	if err != nil {
		t.Fatalf("valkeytest: %v", err)
	}
	t.Cleanup(cl.Close)
	return cl
}
