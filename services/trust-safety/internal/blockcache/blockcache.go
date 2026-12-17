// Package blockcache is blk:{rider_id} in Valkey (trust-safety TSD §3, §13.8): a read-through
// cache of a rider's blocks for GetBlocks, dropped when a block is added. A failure reads as
// a miss, so the table answers.
package blockcache

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/valkey-io/valkey-go"

	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/trust-safety/internal/app"
)

const (
	ttl = 10 * time.Minute
	// none marks a cached list, so a rider with no blocks is a hit too.
	none = "-"
)

// Cache implements app.BlockCache.
type Cache struct{ VK valkey.Client }

var _ app.BlockCache = Cache{}

func key(riderID string) string { return "blk:" + riderID }

// Get implements app.BlockCache.
func (c Cache) Get(ctx context.Context, riderID string) ([]string, bool) {
	ids, err := c.VK.Do(ctx, c.VK.B().Smembers().Key(key(riderID)).Build()).AsStrSlice()
	if err != nil || !slices.Contains(ids, none) {
		return nil, false
	}
	out := slices.DeleteFunc(ids, func(s string) bool { return s == none })
	slices.Sort(out)
	return out, true
}

// Set implements app.BlockCache.
func (c Cache) Set(ctx context.Context, riderID string, ids []string) {
	k := key(riderID)
	cmds := valkey.Commands{c.VK.B().Multi().Build(), c.VK.B().Del().Key(k).Build(),
		c.VK.B().Sadd().Key(k).Member(append([]string{none}, ids...)...).Build(),
		c.VK.B().Expire().Key(k).Seconds(int64(ttl.Seconds())).Build(), c.VK.B().Exec().Build()}
	for _, r := range c.VK.DoMulti(ctx, cmds...) {
		if err := r.Error(); err != nil {
			slog.WarnContext(ctx, "blocks not cached", obs.Err(err))
			return
		}
	}
}

// Drop implements app.BlockCache. If it fails the cached list lives until its expiry, so
// the error is logged loudly.
func (c Cache) Drop(ctx context.Context, riderID string) {
	if err := c.VK.Do(ctx, c.VK.B().Del().Key(key(riderID)).Build()).Error(); err != nil {
		slog.ErrorContext(ctx, "blocks cache not dropped; a new block waits for the cache expiry", obs.Err(err))
	}
}
