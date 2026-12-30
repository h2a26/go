package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/driver-supply/internal/app"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// Photos of papers (TSD §5.8) and appeals (§5.9).

const selectPhoto = `SELECT id::text, driver_id::text, coalesce(vehicle_id::text, ''), coalesce(document_id::text, ''), kind, page,
	object_key, size_bytes, sha256, created_at FROM document_photos`

func photos(rows pgx.Rows, err error) ([]domain.Photo, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Photo, error) {
		var p domain.Photo
		var kind string
		err := r.Scan(&p.ID, &p.DriverID, &p.VehicleID, &p.DocumentID, &kind, &p.Page, &p.ObjectKey, &p.Size, &p.SHA256, &p.CreatedAt)
		p.Kind = domain.DocKind(kind)
		return p, err
	})
}

// UnusedPhotosBefore implements app.Store.
func (s Store) UnusedPhotosBefore(ctx context.Context, t time.Time, limit int) ([]domain.Photo, error) {
	return photos(s.Pool.Query(ctx, selectPhoto+` WHERE document_id IS NULL AND created_at < $1 ORDER BY created_at LIMIT $2`, t, limit))
}

// DeletePhoto implements app.Store.
func (s Store) DeletePhoto(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM document_photos WHERE id = $1 AND document_id IS NULL`, id)
	return err
}

// OpenAppeals implements app.Store.
func (s Store) OpenAppeals(ctx context.Context, limit int) ([]app.AppealRow, error) {
	rows, err := s.Pool.Query(ctx, `SELECT p.id::text, p.driver_id::text, p.text_enc, p.created_at,
		a.id::text, a.action, a.reason_code, a.evidence_category, coalesce(a.case_id::text, ''), a.actor, a.appeal_until, a.created_at
		FROM appeals p JOIN driver_actions a ON a.id = p.action_id
		WHERE p.state = 'OPEN' ORDER BY p.created_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (app.AppealRow, error) {
		var o app.AppealRow
		var kind string
		var until *time.Time
		p, a := &o.Appeal, &o.Action
		err := r.Scan(&p.ID, &p.DriverID, &o.TextEnc, &p.CreatedAt, &a.ID, &kind, &a.Reason, &a.Evidence, &a.CaseID, &a.Actor, &until, &a.At)
		p.ActionID, p.State = a.ID, domain.AppealOpen
		a.DriverID, a.Kind, a.AppealUntil = p.DriverID, domain.ActionKind(kind), val(until)
		return o, err
	})
}

func (x txn) SupersedeWaiting(ctx context.Context, d domain.Document) error {
	_, err := x.tx.Exec(ctx, `UPDATE documents SET state = 'SUPERSEDED'
		WHERE driver_id = $1 AND kind = $2 AND vehicle_id IS NOT DISTINCT FROM nullif($3, '')::uuid AND state IN ('UPLOADED', 'REJECTED')`,
		d.DriverID, string(d.Kind), d.VehicleID)
	return err
}

func (x txn) InsertPhoto(ctx context.Context, p domain.Photo) error {
	_, err := x.tx.Exec(ctx, `INSERT INTO document_photos (id, driver_id, kind, vehicle_id, page, object_key, size_bytes, sha256, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		p.ID, p.DriverID, string(p.Kind), text(p.VehicleID), p.Page, p.ObjectKey, p.Size, p.SHA256, p.CreatedAt)
	return err
}

func (x txn) UnusedPhotos(ctx context.Context, driverID string, ids []string) ([]domain.Photo, error) {
	return photos(x.tx.Query(ctx, selectPhoto+` WHERE driver_id = $1 AND id = ANY($2::uuid[]) AND document_id IS NULL`, driverID, ids))
}

func (x txn) UsePhotos(ctx context.Context, documentID, driverID string, ids []string) (bool, error) {
	tag, err := x.tx.Exec(ctx, `UPDATE document_photos SET document_id = $1
		WHERE driver_id = $2 AND id = ANY($3::uuid[]) AND document_id IS NULL`, documentID, driverID, ids)
	return err == nil && tag.RowsAffected() == int64(len(ids)), err
}

func (x txn) DocumentPhotos(ctx context.Context, documentID string) ([]domain.Photo, error) {
	return photos(x.tx.Query(ctx, selectPhoto+` WHERE document_id = $1`, documentID))
}

func (x txn) PlateActive(ctx context.Context, plate, exceptDriver string) (bool, error) {
	var taken bool
	err := x.tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM vehicles WHERE plate_norm = $1 AND state = 'ACTIVE' AND driver_id <> $2)`,
		plate, exceptDriver).Scan(&taken)
	return taken, err
}

const selectAppeal = `SELECT id::text, action_id::text, driver_id::text, state, created_at, decided_at FROM appeals`

func scanAppeal(r pgx.Row) (domain.Appeal, error) {
	var a domain.Appeal
	var state string
	var decided *time.Time
	err := r.Scan(&a.ID, &a.ActionID, &a.DriverID, &state, &a.CreatedAt, &decided)
	a.State, a.DecidedAt = domain.AppealState(state), val(decided)
	return a, err
}

func (x txn) Appeals(ctx context.Context, driverID string) (map[string]domain.Appeal, error) {
	rows, err := x.tx.Query(ctx, selectAppeal+` WHERE driver_id = $1`, driverID)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Appeal, error) { return scanAppeal(r) })
	out := make(map[string]domain.Appeal, len(all))
	for _, a := range all {
		out[a.ActionID] = a
	}
	return out, err
}

func (x txn) Appeal(ctx context.Context, id string) (domain.Appeal, error) {
	a, err := scanAppeal(x.tx.QueryRow(ctx, selectAppeal+` WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, apperr.New(apperr.NotFound, domain.ReasonAppealNotFound, "appeal not found")
	}
	return a, err
}

func (x txn) InsertAppeal(ctx context.Context, a domain.Appeal, textEnc []byte) error {
	_, err := x.tx.Exec(ctx, `INSERT INTO appeals (id, action_id, driver_id, text_enc, state, created_at) VALUES ($1, $2, $3, $4, $5, $6)`,
		a.ID, a.ActionID, a.DriverID, textEnc, string(a.State), a.CreatedAt)
	if pgdb.UniqueViolation(err, "appeals_action_id_key") {
		return apperr.New(apperr.AlreadyExists, domain.ReasonAppealExists, "you already asked for a review of this")
	}
	return err
}

func (x txn) CloseAppeal(ctx context.Context, actionID string, s domain.AppealState, actor, note string, now time.Time) error {
	_, err := x.tx.Exec(ctx, `UPDATE appeals SET state = $2, decided_by = $3, decision_note = nullif($4, ''), decided_at = $5
		WHERE action_id = $1 AND state = 'OPEN'`, actionID, string(s), actor, note, now)
	return err
}
