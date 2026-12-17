//go:build integration

package blockcache_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/valkeyx/valkeytest"
	"github.com/h2a26/go/services/trust-safety/internal/blockcache"
)

// TSD §13.8: an empty list is a hit; Set replaces; Drop makes the next read a miss.
func TestCache(t *testing.T) {
	c, ctx, r := blockcache.Cache{VK: valkeytest.Client(t)}, context.Background(), uuid.NewString()
	if _, ok := c.Get(ctx, r); ok {
		t.Fatal("hit before Set")
	}
	c.Set(ctx, r, nil)
	if ids, ok := c.Get(ctx, r); !ok || len(ids) != 0 {
		t.Fatalf("empty list: %v %v", ids, ok)
	}
	c.Set(ctx, r, []string{"d2", "d1"})
	if ids, ok := c.Get(ctx, r); !ok || len(ids) != 2 || ids[0] != "d1" {
		t.Fatalf("list: %v %v", ids, ok)
	}
	c.Drop(ctx, r)
	if _, ok := c.Get(ctx, r); ok {
		t.Fatal("hit after Drop")
	}
}
