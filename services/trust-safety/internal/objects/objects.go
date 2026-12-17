// Package objects is the local evidence object store (trust-safety TSD §13.4): the table
// evidence_objects stands in for the S3 bucket under the trust-safety KMS key.
package objects

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/services/trust-safety/internal/app"
)

// Postgres is app.Objects in the service's own database.
type Postgres struct{ Pool *pgxpool.Pool }

var _ app.Objects = Postgres{}

// Put implements app.Objects; a second put of the key replaces the content.
func (p Postgres) Put(ctx context.Context, key string, b []byte) error {
	_, err := p.Pool.Exec(ctx, `INSERT INTO evidence_objects (object_key, content) VALUES ($1, $2)
		ON CONFLICT (object_key) DO UPDATE SET content = excluded.content`, key, b)
	return err
}

// ErrMissing is an object that is not there.
var ErrMissing = errors.New("evidence object missing")

// Get implements app.Objects.
func (p Postgres) Get(ctx context.Context, key string) ([]byte, error) {
	var b []byte
	err := p.Pool.QueryRow(ctx, `SELECT content FROM evidence_objects WHERE object_key = $1`, key).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrMissing
	}
	return b, err
}

// Delete implements app.Objects.
func (p Postgres) Delete(ctx context.Context, key string) error {
	_, err := p.Pool.Exec(ctx, `DELETE FROM evidence_objects WHERE object_key = $1`, key)
	return err
}
