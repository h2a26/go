package pgdb

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
)

// Periodic runs fn every interval on exactly one replica: the leader holds a session
// advisory lock keyed by the schema and name on a dedicated connection; standbys try
// again each interval and take over when the leader's connection ends. fn's errors are
// logged and retried next interval. Periodic returns when ctx ends.
func Periodic(ctx context.Context, pool *pgxpool.Pool, name string, interval time.Duration, fn func(context.Context) error) error {
	for {
		if err := lead(ctx, pool, name, interval, fn); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "periodic job lost its connection", "job", name, obs.Err(err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

func lead(ctx context.Context, pool *pgxpool.Pool, name string, interval time.Duration, fn func(context.Context) error) error {
	conn, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig.Copy())
	if err != nil {
		return err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var leader bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtext(current_schema() || ':' || $1))", name).Scan(&leader); err != nil {
		return err
	}
	if !leader {
		return nil
	}
	slog.InfoContext(ctx, "periodic job leading", "job", name)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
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
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		if err := conn.Ping(ctx); err != nil { // the lock went with the connection
			return err
		}
	}
}
