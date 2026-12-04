package pgdb_test

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/internal/pgdb/pgtest"
)

func TestMigrateIsIdempotentAndAppendOnly(t *testing.T) {
	pool := pgtest.Pool(t, nil)
	ctx := context.Background()
	fsys := fstest.MapFS{
		"0001_a.sql": {Data: []byte("CREATE TABLE a (id int PRIMARY KEY);")},
		"0002_b.sql": {Data: []byte("INSERT INTO a VALUES (1);")},
	}
	for range 2 {
		if err := pgdb.Migrate(ctx, pool, fsys, "."); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM a").Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows %d, %v: a migration ran twice", n, err)
	}
	fsys["0002_b.sql"] = &fstest.MapFile{Data: []byte("INSERT INTO a VALUES (2);")}
	if err := pgdb.Migrate(ctx, pool, fsys, "."); err == nil || !strings.Contains(err.Error(), "changed after it was applied") {
		t.Fatalf("edited migration accepted: %v", err)
	}
}
