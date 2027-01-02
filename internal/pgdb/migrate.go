package pgdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Migrate applies the *.sql files in dir of fsys (embedded in the service binary) that
// are not yet recorded in schema_migrations, in name order, each in its own transaction.
// A session advisory lock lets every pod run it at start-up safely; only one applies.
// An applied file that has since changed is an error: migrations are append-only.
func Migrate(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS, dir string) error {
	names, err := fs.Glob(fsys, path.Join(dir, "*.sql"))
	if err != nil {
		return err
	}
	slices.Sort(names)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	// The pool's statement timeout is for requests: a migration, or the wait for the pod
	// that runs it, may take longer.
	if _, err := conn.Exec(ctx, "SET statement_timeout = 0"); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), "RESET statement_timeout") }()
	const lock = "SELECT pg_advisory_lock(hashtext(current_schema() || ':schema_migrations'))"
	if _, err := conn.Exec(ctx, lock); err != nil {
		return fmt.Errorf("migrate: lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock(hashtext(current_schema() || ':schema_migrations'))")
	}()

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	applied := map[string]string{}
	rows, _ := conn.Query(ctx, "SELECT version, checksum FROM schema_migrations")
	var v, sum string
	if _, err := pgx.ForEachRow(rows, []any{&v, &sum}, func() error { applied[v] = sum; return nil }); err != nil {
		return fmt.Errorf("migrate: read applied: %w", err)
	}
	for _, name := range names {
		body, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		version := strings.TrimSuffix(path.Base(name), ".sql")
		h := sha256.Sum256(body)
		checksum := hex.EncodeToString(h[:])
		if prev, ok := applied[version]; ok {
			if prev != checksum {
				return fmt.Errorf("migrate: %s changed after it was applied; add a new migration instead", version)
			}
			continue
		}
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(body)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version, checksum) VALUES ($1, $2)", version, checksum)
			return err
		})
		if err != nil {
			return fmt.Errorf("migrate: %s: %w", version, err)
		}
		slog.InfoContext(ctx, "migration applied", "migration", version)
	}
	return nil
}
