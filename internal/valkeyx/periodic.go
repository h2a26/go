package valkeyx

import (
	"context"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/valkey-io/valkey-go"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
)

// Lease timing: a leader renews every LeaseRenew; a standby takes over at most LeaseTTL
// after the leader stops renewing.
const (
	LeaseTTL   = 15 * time.Second
	LeaseRenew = 5 * time.Second
)

var (
	renewLease = valkey.NewLuaScript(`if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('PEXPIRE', KEYS[1], ARGV[2]) end
return 0`)
	releaseLease = valkey.NewLuaScript(`if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('DEL', KEYS[1]) end
return 0`)
)

// Periodic runs fn every interval on one process at a time, for services without a
// database (pgdb.Periodic is the PostgreSQL equivalent). The leader holds lease:{name}
// in Valkey, a token with a TTL that it renews; standbys try to take it every
// LeaseRenew. fn runs at once on taking the lease, then every interval while it is
// held; its errors are logged and it runs again next interval. A Valkey lease is not a
// fence: after a long pause a former leader may finish one run alongside the new one,
// so fn must be safe to run twice. Periodic releases the lease and returns when ctx ends.
func Periodic(ctx context.Context, cl valkey.Client, name string, interval time.Duration, fn func(context.Context) error) error {
	key := "lease:{" + name + "}"
	token := uuid.NewString()
	var leading atomic.Bool
	renewed := make(chan struct{}, 1)
	released := make(chan struct{})
	defer func() { <-released }() // the lease is free before Periodic returns

	go func() {
		defer close(released)
		t := time.NewTicker(LeaseRenew)
		defer t.Stop()
		for {
			ok, err := hold(ctx, cl, key, token, leading.Load())
			if err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "periodic job lease check failed", "job", name, obs.Err(err))
			}
			was := leading.Swap(ok)
			switch {
			case ok && !was:
				slog.InfoContext(ctx, "periodic job leading", "job", name)
				select {
				case renewed <- struct{}{}:
				default:
				}
			case !ok && was:
				slog.WarnContext(ctx, "periodic job lost its lease", "job", name)
			}
			select {
			case <-ctx.Done():
				if leading.Load() {
					rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
					_ = releaseLease.Exec(rctx, cl, []string{key}, []string{token}).Error()
					cancel()
				}
				return
			case <-t.C:
			}
		}
	}()

	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-renewed: // just became leader: run now
		case <-t.C:
		}
		if !leading.Load() {
			continue
		}
		_ = obs.RunJob(ctx, name, func(ctx context.Context) error {
			err := fn(ctx)
			switch {
			case err == nil || ctx.Err() != nil:
			case apperr.KindOf(err) == apperr.Unavailable:
				// A dependency still starting or briefly down: the next tick retries.
				slog.WarnContext(ctx, "periodic job deferred", "job", name, obs.Err(err))
			default:
				slog.ErrorContext(ctx, "periodic job failed", "job", name, obs.Err(err))
			}
			return err
		})
	}
}

// hold takes the lease, or renews it when this process leads.
func hold(ctx context.Context, cl valkey.Client, key, token string, leading bool) (bool, error) {
	if leading {
		n, err := renewLease.Exec(ctx, cl, []string{key}, []string{token, strconv.FormatInt(LeaseTTL.Milliseconds(), 10)}).AsInt64()
		return n == 1, err
	}
	err := cl.Do(ctx, cl.B().Set().Key(key).Value(token).Nx().PxMilliseconds(LeaseTTL.Milliseconds()).Build()).Error()
	if valkey.IsValkeyNil(err) {
		return false, nil
	}
	return err == nil, err
}
