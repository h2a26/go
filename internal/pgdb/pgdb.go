// Package pgdb opens PostgreSQL pools, runs transactions and applies a service's
// embedded migrations, the same way in every service (conventions §2, §4).
package pgdb

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

// Options configure Open.
type Options struct {
	// MaxConns caps the pool (default 10 per pod: 3–12 pods share one writer).
	MaxConns int32
	// StatementTimeout bounds every statement server-side (default 5 s).
	StatementTimeout time.Duration
}

// Open connects to url, traces every query, and pings once so a bad URL fails at start-up.
func Open(ctx context.Context, url string, o Options) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("pgdb: parse url: %w", err)
	}
	if o.MaxConns <= 0 {
		o.MaxConns = 10
	}
	if o.StatementTimeout <= 0 {
		o.StatementTimeout = 5 * time.Second
	}
	cfg.MaxConns = o.MaxConns
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.ConnConfig.Tracer = tracer{otel.Tracer("github.com/h2a26/go/internal/pgdb"), cfg.ConnConfig.Database}
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = fmt.Sprint(o.StatementTimeout.Milliseconds())
	cfg.ConnConfig.RuntimeParams["timezone"] = "UTC"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("pgdb: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pgdb: ping %s: %w", cfg.ConnConfig.Host, err)
	}
	observePool(pool, cfg.ConnConfig.Database)
	return pool, nil
}

// observePool publishes the pool's state as gauges, read at each metric export: connections in use
// and idle against the cap, and how often and how long callers waited for one (a pool too small,
// or connections held too long).
func observePool(pool *pgxpool.Pool, db string) {
	m := otel.Meter("github.com/h2a26/go/internal/pgdb")
	conns, err1 := m.Int64ObservableGauge("rh_db_pool_connections",
		metric.WithDescription("Connections in the pool by state (acquired, idle, max)"))
	waits, err2 := m.Int64ObservableCounter("rh_db_pool_acquire_waits",
		metric.WithDescription("Acquires that had to wait for a connection"))
	waited, err3 := m.Float64ObservableCounter("rh_db_pool_acquire_wait_seconds",
		metric.WithDescription("Time spent waiting for a connection"), metric.WithUnit("s"))
	if err := errors.Join(err1, err2, err3); err != nil {
		otel.Handle(err)
		return
	}
	dbAttr := attribute.String("db", db)
	state := func(s string) metric.ObserveOption {
		return metric.WithAttributes(dbAttr, attribute.String("state", s))
	}
	_, err := m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		st := pool.Stat()
		o.ObserveInt64(conns, int64(st.AcquiredConns()), state("acquired"))
		o.ObserveInt64(conns, int64(st.IdleConns()), state("idle"))
		o.ObserveInt64(conns, int64(st.MaxConns()), state("max"))
		o.ObserveInt64(waits, st.EmptyAcquireCount(), metric.WithAttributes(dbAttr))
		o.ObserveFloat64(waited, st.EmptyAcquireWaitTime().Seconds(), metric.WithAttributes(dbAttr))
		return nil
	}, conns, waits, waited)
	if err != nil {
		otel.Handle(err)
	}
}

// InTx runs fn in a READ COMMITTED transaction and commits it. A serialization failure
// or deadlock is retried up to 3 times with jitter; any other error rolls back and is
// returned as is, so fn's apperr reasons reach the caller unchanged.
func InTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		if err = pgx.BeginFunc(ctx, pool, fn); err == nil || !retryable(err) {
			return err
		}
		select {
		case <-time.After(time.Duration(attempt*10+rand.IntN(20)) * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func retryable(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == "40001" || pe.Code == "40P01")
}

// UniqueViolation reports whether err is a unique violation of constraint (any
// constraint when constraint is "").
func UniqueViolation(err error, constraint string) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505" && (constraint == "" || pe.ConstraintName == constraint)
}

// tracer makes one client span per query. Only the SQL text is recorded, never the
// arguments, which may hold personal data.
type tracer struct {
	t  trace.Tracer
	db string
}

func (t tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	op := operation(d.SQL)
	ctx, _ = t.t.Start(ctx, op, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		semconv.DBSystemNamePostgreSQL, semconv.DBNamespace(t.db), semconv.DBOperationName(op), semconv.DBQueryText(d.SQL)))
	return ctx
}

func (t tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	span := trace.SpanFromContext(ctx)
	if d.Err != nil && !errors.Is(d.Err, pgx.ErrNoRows) {
		span.RecordError(d.Err)
		span.SetStatus(codes.Error, d.Err.Error())
	}
	span.End()
}

// operation is the statement's first keyword (SELECT, INSERT, …), the span name.
func operation(sql string) string {
	f := strings.Fields(sql)
	for _, w := range f {
		if strings.HasPrefix(w, "--") {
			continue
		}
		return strings.ToUpper(w)
	}
	return "SQL"
}
