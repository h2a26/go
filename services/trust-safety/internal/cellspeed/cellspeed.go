// Package cellspeed keeps the recent average speed of moving drivers per H3 res-9 cell, the
// jam test of ride check's long stop (trust-safety TSD §5.3, §13.6). Each instance sums the
// pings it reads and adds the sums to Valkey every 10 s, so the instances' samples merge into
// one average per cell and minute.
package cellspeed

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/uber/h3-go/v4"
	"github.com/valkey-io/valkey-go"

	"github.com/h2a26/go/internal/geo"
)

const (
	res = 9
	// ttl keeps the current and the previous minute.
	ttl = 3 * time.Minute
	// minSamples moving pings make a cell's average count (§13.6).
	minSamples = 10
	// jamKmh: a cell slower than this on average is jammed (§5.3).
	jamKmh = 10.0
)

type agg struct {
	sum   float64
	count int64
}

// Cells sums speeds per cell and minute until Flush.
type Cells struct {
	VK valkey.Client

	mu  sync.Mutex
	acc map[string]*agg // key: cellspd:{cell}:{minute}
}

// New returns Cells over a Valkey client.
func New(vk valkey.Client) *Cells { return &Cells{VK: vk, acc: map[string]*agg{}} }

// Cell is p's H3 res-9 cell, hex.
func Cell(p geo.Point) string {
	c, err := h3.LatLngToCell(h3.LatLng{Lat: p.Lat, Lng: p.Lng}, res)
	if err != nil {
		return ""
	}
	return c.String()
}

func key(cell string, minute int64) string {
	return "cellspd:" + cell + ":" + strconv.FormatInt(minute, 10)
}

// Add counts one ping; stopped ones are left out, so a stopped car never makes its own cell
// look jammed.
func (c *Cells) Add(p geo.Point, speedKmh float64, at time.Time) {
	if speedKmh <= 0 {
		return
	}
	cell := Cell(p)
	if cell == "" {
		return
	}
	k := key(cell, at.Unix()/60)
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.acc[k]
	if !ok {
		a = &agg{}
		c.acc[k] = a
	}
	a.sum += speedKmh
	a.count++
}

// Flush adds the sums so far to Valkey. On failure the sums are dropped: cell speeds are a
// sample, and a lost 10 s makes a jam a little less likely to be seen, never a check missed.
func (c *Cells) Flush(ctx context.Context) error {
	c.mu.Lock()
	acc := c.acc
	c.acc = map[string]*agg{}
	c.mu.Unlock()
	if len(acc) == 0 {
		return nil
	}
	cmds := make(valkey.Commands, 0, 3*len(acc))
	for k, a := range acc {
		cmds = append(cmds,
			c.VK.B().Hincrbyfloat().Key(k).Field("sum").Increment(a.sum).Build(),
			c.VK.B().Hincrby().Key(k).Field("count").Increment(a.count).Build(),
			c.VK.B().Expire().Key(k).Seconds(int64(ttl.Seconds())).Build())
	}
	for _, r := range c.VK.DoMulti(ctx, cmds...) {
		if err := r.Error(); err != nil {
			return err
		}
	}
	return nil
}

// Jammed says whether the cell at p averaged under 10 km/h over this and the previous
// minute with enough moving samples. An error reads as not jammed: the check then prompts.
func (c *Cells) Jammed(ctx context.Context, p geo.Point, at time.Time) bool {
	cell := Cell(p)
	if cell == "" {
		return false
	}
	m := at.Unix() / 60
	var sum float64
	var count int64
	for _, k := range []string{key(cell, m), key(cell, m-1)} {
		vals, err := c.VK.Do(ctx, c.VK.B().Hmget().Key(k).Field("sum", "count").Build()).ToArray()
		if err != nil || len(vals) != 2 {
			continue
		}
		if s, err := vals[0].AsFloat64(); err == nil {
			sum += s
		}
		if n, err := vals[1].AsInt64(); err == nil {
			count += n
		}
	}
	return count >= minSamples && sum/float64(count) < jamKmh
}
