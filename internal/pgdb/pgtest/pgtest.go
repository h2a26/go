// Package pgtest gives integration tests a private, throwaway PostgreSQL schema on the
// local Compose stack. Tests are skipped unless TEST_DATABASE_URL is set (make
// test-integration sets it to the superuser on the trip database).
package pgtest

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/pgdb"
)

// Pool returns a pool whose search_path is a new empty schema, dropped when the test
// ends. When migrations is not nil, they are applied first.
func Pool(t testing.TB, migrations fs.FS) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; run `make up` and `make test-integration`")
	}
	ctx := context.Background()
	schema := "test_" + strings.ReplaceAll(uuid.NewString()[:13], "-", "")
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("pgtest: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("pgtest: %v", err)
	}
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	pool, err := pgdb.Open(ctx, url+sep+"search_path="+schema, pgdb.Options{MaxConns: 40})
	if err != nil {
		t.Fatalf("pgtest: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		_ = admin.Close(ctx)
	})
	if migrations != nil {
		if err := pgdb.Migrate(ctx, pool, migrations, "."); err != nil {
			t.Fatalf("pgtest: migrate: %v", err)
		}
	}
	return pool
}

// ServicePool is Pool with the migrations applied and the queries run by a new
// non-superuser role that owns the schema, as a service's own role does on the stack. A
// superuser ignores grants, so tests of privileges (ledger's append-only grants) need it.
func ServicePool(t testing.TB, migrations fs.FS) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; run `make up` and `make test-integration`")
	}
	ctx := context.Background()
	name := "test_" + strings.ReplaceAll(uuid.NewString()[:13], "-", "")
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("pgtest: %v", err)
	}
	for _, q := range []string{"CREATE ROLE " + name + " NOLOGIN", "GRANT " + name + " TO CURRENT_USER",
		"CREATE SCHEMA " + name + " AUTHORIZATION " + name} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatalf("pgtest: %s: %v", q, err)
		}
	}
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	pool, err := pgdb.Open(ctx, url+sep+"search_path="+name+"&options=-c%20role%3D"+name, pgdb.Options{MaxConns: 40})
	if err != nil {
		t.Fatalf("pgtest: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+name+" CASCADE")
		_, _ = admin.Exec(ctx, "DROP ROLE "+name)
		_ = admin.Close(ctx)
	})
	if migrations != nil {
		if err := pgdb.Migrate(ctx, pool, migrations, "."); err != nil {
			t.Fatalf("pgtest: migrate: %v", err)
		}
	}
	return pool
}

// Exec runs statements in the test schema, failing the test on error.
func Exec(t testing.TB, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("pgtest: %s: %v", sql, fmt.Sprint(err))
	}
}
