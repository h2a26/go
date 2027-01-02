// Package postgres implements identity's Store on PostgreSQL with hand-written SQL
// (conventions §2), and keeps the signing keys (identity TSD §5.6).
package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/identity/internal/app"
	"github.com/h2a26/go/services/identity/internal/domain"
)

// Store is the app.Store on a pool.
type Store struct{ Pool *pgxpool.Pool }

var _ app.Store = Store{}

// Tx implements app.Store.
func (s Store) Tx(ctx context.Context, fn func(app.Tx) error) error {
	return pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error { return fn(txn{tx}) })
}

type txn struct{ tx pgx.Tx }

func (x txn) UserByPhone(ctx context.Context, bidx []byte, role string) (app.User, bool, error) {
	var u app.User
	err := x.tx.QueryRow(ctx, `SELECT id::text, role, status, lang FROM users
		WHERE phone_bidx = $1 AND role = $2 AND status <> 'DELETED' FOR UPDATE`, bidx, role).
		Scan(&u.ID, &u.Role, &u.Status, &u.Lang)
	if errors.Is(err, pgx.ErrNoRows) {
		return app.User{}, false, nil
	}
	return u, err == nil, err
}

func (x txn) User(ctx context.Context, id string) (app.User, error) {
	var u app.User
	err := x.tx.QueryRow(ctx, `SELECT id::text, role, status, lang FROM users WHERE id = $1`, id).
		Scan(&u.ID, &u.Role, &u.Status, &u.Lang)
	if errors.Is(err, pgx.ErrNoRows) {
		return app.User{}, apperr.New(apperr.NotFound, "", "user not found")
	}
	return u, err
}

// Name implements app.Tx.
func (x txn) Name(ctx context.Context, userID string) ([]byte, error) {
	var enc []byte
	err := x.tx.QueryRow(ctx, `SELECT name_enc FROM profiles WHERE user_id = $1`, userID).Scan(&enc)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return enc, err
}

// SetName implements app.Tx.
func (x txn) SetName(ctx context.Context, userID string, enc []byte, now time.Time) error {
	_, err := x.tx.Exec(ctx, `INSERT INTO profiles (user_id, name_enc, updated_at) VALUES ($1, $2, $3)
		ON CONFLICT (user_id) DO UPDATE SET name_enc = excluded.name_enc, updated_at = excluded.updated_at`, userID, enc, now)
	return err
}

// UserPhone implements app.Tx.
func (x txn) UserPhone(ctx context.Context, id string) ([]byte, []byte, error) {
	var enc, bidx []byte
	err := x.tx.QueryRow(ctx, `SELECT phone_enc, phone_bidx FROM users WHERE id = $1`, id).Scan(&enc, &bidx)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, apperr.New(apperr.NotFound, "", "user not found")
	}
	return enc, bidx, err
}

// CreateUser inserts the user, or returns the one a concurrent first sign-in of the same
// phone and role committed first (created false).
func (x txn) CreateUser(ctx context.Context, u app.User, phoneEnc, bidx []byte, now time.Time) (app.User, bool, error) {
	if u.Lang == "" {
		u.Lang = "ms"
	}
	tag, err := x.tx.Exec(ctx, `INSERT INTO users (id, role, phone_enc, phone_bidx, status, lang, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (phone_bidx, role) WHERE status <> 'DELETED' DO NOTHING`, u.ID, u.Role, phoneEnc, bidx, u.Status, u.Lang, now)
	if err != nil || tag.RowsAffected() == 1 {
		return u, err == nil, err
	}
	existing, found, err := x.UserByPhone(ctx, bidx, u.Role)
	if err == nil && !found {
		err = apperr.New(apperr.Unavailable, "", "concurrent account change; retry")
	}
	return existing, false, err
}

func (x txn) LockUser(ctx context.Context, id string) error {
	tag, err := x.tx.Exec(ctx, `UPDATE users SET status = 'LOCKED' WHERE id = $1 AND status = 'ACTIVE'`, id)
	if err == nil && tag.RowsAffected() == 0 {
		_, err = x.User(ctx, id) // NotFound, or already locked (fine)
	}
	return err
}

func (x txn) Device(ctx context.Context, userID, deviceID string) (app.Device, bool, error) {
	d := app.Device{UserID: userID, ID: deviceID}
	var at *time.Time
	err := x.tx.QueryRow(ctx, `SELECT platform, coalesce(model, ''), coalesce(app_version, ''), attestation, attested_at, confirmed
		FROM devices WHERE user_id = $1 AND id = $2`, userID, deviceID).
		Scan(&d.Platform, &d.Model, &d.AppVersion, &d.Attestation, &at, &d.Confirmed)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, false, nil
	}
	if at != nil {
		d.AttestedAt = *at
	}
	return d, err == nil, err
}

func (x txn) UpsertDevice(ctx context.Context, d app.Device, now time.Time) error {
	var at *time.Time
	if !d.AttestedAt.IsZero() {
		at = &d.AttestedAt
	}
	if d.Attestation == "" {
		d.Attestation = "UNKNOWN"
	}
	_, err := x.tx.Exec(ctx, `INSERT INTO devices (id, user_id, platform, model, app_version, attestation, attested_at, confirmed, first_seen, last_seen)
		VALUES ($1, $2, $3, nullif($4, ''), nullif($5, ''), $6, $7, $8, $9, $9)
		ON CONFLICT (user_id, id) DO UPDATE SET platform = EXCLUDED.platform, model = EXCLUDED.model,
		  app_version = EXCLUDED.app_version, attestation = EXCLUDED.attestation, attested_at = EXCLUDED.attested_at,
		  confirmed = EXCLUDED.confirmed, last_seen = EXCLUDED.last_seen`,
		d.ID, d.UserID, d.Platform, d.Model, d.AppVersion, d.Attestation, at, d.Confirmed, now)
	return err
}

func (x txn) ConfirmDevice(ctx context.Context, userID, deviceID string) (bool, error) {
	tag, err := x.tx.Exec(ctx, `UPDATE devices SET confirmed = true FROM users u
		WHERE devices.user_id = $1 AND devices.id = $2 AND u.id = devices.user_id AND u.role = 'DRIVER'`, userID, deviceID)
	return err == nil && tag.RowsAffected() == 1, err
}

func (x txn) CreateFamily(ctx context.Context, f domain.Family) error {
	_, err := x.tx.Exec(ctx, `INSERT INTO token_families (id, user_id, device_id, created_at, expires_at)
		VALUES ($1, $2, $3, $4, $5)`, f.ID, f.UserID, f.DeviceID, f.CreatedAt, f.ExpiresAt)
	return err
}

const familyCols = `id::text, user_id::text, device_id, created_at, expires_at, revoked_at`

func scanFamily(row pgx.Row) (domain.Family, error) {
	var f domain.Family
	var revoked *time.Time
	err := row.Scan(&f.ID, &f.UserID, &f.DeviceID, &f.CreatedAt, &f.ExpiresAt, &revoked)
	if revoked != nil {
		f.RevokedAt = *revoked
	}
	return f, err
}

func (x txn) Family(ctx context.Context, id string) (domain.Family, bool, error) {
	f, err := scanFamily(x.tx.QueryRow(ctx, `SELECT `+familyCols+` FROM token_families WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Family{}, false, nil
	}
	return f, err == nil, err
}

// ActiveFamilies locks the user row first, so concurrent sign-ins of one user count the
// same families and the device cap holds.
func (x txn) ActiveFamilies(ctx context.Context, userID string) ([]domain.Family, error) {
	if _, err := x.tx.Exec(ctx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, userID); err != nil {
		return nil, err
	}
	rows, err := x.tx.Query(ctx, `SELECT `+familyCols+` FROM token_families
		WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > now() ORDER BY created_at, id FOR UPDATE`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Family, error) { return scanFamily(r) })
}

func (x txn) RevokeFamily(ctx context.Context, id, reason string, now time.Time) error {
	_, err := x.tx.Exec(ctx, `UPDATE token_families SET revoked_at = $2, revoke_reason = $3
		WHERE id = $1 AND revoked_at IS NULL`, id, now, reason)
	return err
}

func (x txn) InsertRefresh(ctx context.Context, r domain.Refresh, parent []byte) error {
	_, err := x.tx.Exec(ctx, `INSERT INTO refresh_tokens (hash, family_id, parent_hash, issued_at, expires_at)
		VALUES ($1, $2, $3, $4, $5)`, r.Hash, r.FamilyID, parent, r.IssuedAt, r.ExpiresAt)
	return err
}

// LockRefresh locks the token row: of two concurrent refreshes with one token, the second
// waits and then sees used_at. It locks the family too, so a refresh and the end of its
// session never cross: the new token comes first and is denied, or is not given out.
func (x txn) LockRefresh(ctx context.Context, hash []byte) (domain.Refresh, domain.Family, bool, error) {
	r := domain.Refresh{Hash: hash}
	var used, revoked *time.Time
	var f domain.Family
	err := x.tx.QueryRow(ctx, `SELECT r.family_id::text, r.issued_at, r.used_at, r.expires_at,
		  f.id::text, f.user_id::text, f.device_id, f.created_at, f.expires_at, f.revoked_at
		FROM refresh_tokens r JOIN token_families f ON f.id = r.family_id
		WHERE r.hash = $1 FOR UPDATE OF r, f`, hash).
		Scan(&r.FamilyID, &r.IssuedAt, &used, &r.ExpiresAt, &f.ID, &f.UserID, &f.DeviceID, &f.CreatedAt, &f.ExpiresAt, &revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, f, false, nil
	}
	if used != nil {
		r.UsedAt = *used
	}
	if revoked != nil {
		f.RevokedAt = *revoked
	}
	return r, f, err == nil, err
}

func (x txn) MarkUsed(ctx context.Context, hash []byte, now time.Time) error {
	_, err := x.tx.Exec(ctx, `UPDATE refresh_tokens SET used_at = $2 WHERE hash = $1 AND used_at IS NULL`, hash, now)
	return err
}

func (x txn) Publish(ctx context.Context, events ...app.Event) error {
	msgs := make([]outbox.Message, len(events))
	for i, e := range events {
		msgs[i] = outbox.Message{Topic: e.Topic, Key: e.Key, Payload: e.Payload}
	}
	return outbox.Write(ctx, x.tx, msgs...)
}
