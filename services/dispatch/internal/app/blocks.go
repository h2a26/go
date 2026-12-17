package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/h2a26/go/internal/obs"
)

// Blocks per matching round (DSP-BR-06; trust-safety TSD §5.5, §13.8): trust-safety is asked
// every round with a 50 ms deadline, so a block made a minute ago already counts. Its answers
// are kept per rider and used, up to an hour old, only when it does not answer in time.
const (
	blocksDeadline = 50 * time.Millisecond
	blocksMaxAge   = time.Hour
	blocksKept     = 100_000 // riders; the oldest half goes when full
)

type blockCopy struct {
	ids map[string]bool
	at  time.Time
}

type blockCopies struct {
	mu sync.Mutex
	m  map[string]blockCopy
}

func (b *blockCopies) put(rider string, c blockCopy) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.m) >= blocksKept {
		cut := c.at.Add(-blocksMaxAge / 2)
		for k, v := range b.m {
			if v.at.Before(cut) {
				delete(b.m, k)
			}
		}
	}
	b.m[rider] = c
}

func (b *blockCopies) get(rider string) (blockCopy, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.m[rider]
	return c, ok
}

// blocked is the set of drivers the rider is blocked with; empty when it cannot be known.
func (s *Service) blocked(ctx context.Context, riderID string) map[string]bool {
	if s.Blocks == nil || riderID == "" {
		return nil
	}
	now := s.now()
	bctx, cancel := context.WithTimeout(ctx, blocksDeadline)
	ids, err := s.Blocks.Blocked(bctx, riderID)
	cancel()
	if err == nil {
		set := make(map[string]bool, len(ids))
		for _, id := range ids {
			set[id] = true
		}
		s.blocks.put(riderID, blockCopy{ids: set, at: now})
		return set
	}
	if c, ok := s.blocks.get(riderID); ok && now.Sub(c.at) <= blocksMaxAge {
		s.m.blocksDown.Add(ctx, 1, metric.WithAttributes(attribute.String("used", "copy")))
		return c.ids
	}
	// Matching goes on: stopping it for every rider is worse than a rare missed block (§13.8).
	s.m.blocksDown.Add(ctx, 1, metric.WithAttributes(attribute.String("used", "none")))
	slog.WarnContext(ctx, "blocks unavailable; matching without them", obs.Err(err))
	return nil
}
