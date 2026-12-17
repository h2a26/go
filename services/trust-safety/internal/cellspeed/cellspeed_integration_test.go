//go:build integration

package cellspeed_test

import (
	"context"
	"testing"
	"time"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/internal/valkeyx/valkeytest"
	"github.com/h2a26/go/services/trust-safety/internal/cellspeed"
)

// TSD §5.3, §13.6: a cell is jammed when enough moving pings average under 10 km/h; stopped
// pings are left out, and two instances' sums merge.
func TestJammed(t *testing.T) {
	vk := valkeytest.Client(t)
	ctx := context.Background()
	// A random spot so earlier runs' keys do not count.
	p := geo.Point{Lat: 3 + float64(time.Now().UnixNano()%100000)/1e6, Lng: 101.6}
	at := time.Now()
	a, b := cellspeed.New(vk), cellspeed.New(vk)
	for range 20 {
		a.Add(p, 0, at) // stopped: ignored
	}
	if err := a.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if a.Jammed(ctx, p, at) {
		t.Fatal("stopped pings made a jam")
	}
	for range 5 {
		a.Add(p, 6, at)
		b.Add(p, 8, at)
	}
	if err := a.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if a.Jammed(ctx, p, at) {
		t.Fatal("jammed on 5 samples")
	}
	if err := b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if !a.Jammed(ctx, p, at) {
		t.Fatal("10 samples at 7 km/h are a jam")
	}
	if !a.Jammed(ctx, p, at.Add(time.Minute)) {
		t.Fatal("the previous minute does not count")
	}
	for range 30 {
		b.Add(p, 40, at)
	}
	if err := b.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if a.Jammed(ctx, p, at) {
		t.Fatal("traffic moving at 40 km/h is a jam")
	}
}
