// Package postgres implements driver-supply's Store on PostgreSQL with hand-written SQL
// (conventions §2). Status changes and session starts both lock the drivers row, so
// they are serialised (TSD §5.3).
package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/driver-supply/internal/app"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// Store is the app.Store on a pool.
type Store struct{ Pool *pgxpool.Pool }

var _ app.Store = Store{}

// Tx implements app.Store.
func (s Store) Tx(ctx context.Context, fn func(app.Tx) error) error {
	return pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error { return fn(txn{tx}) })
}

// OpenSessions implements app.Store.
func (s Store) OpenSessions(ctx context.Context) ([]app.Session, error) {
	rows, err := s.Pool.Query(ctx, selectSession+` WHERE ended_at IS NULL ORDER BY started_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (app.Session, error) { return scanSession(r) })
}

// ReviewQueue implements app.Store: uploaded documents, oldest first.
func (s Store) ReviewQueue(ctx context.Context, limit int) ([]domain.Document, error) {
	return docs(s.Pool.Query(ctx, selectDoc+` WHERE state = 'UPLOADED' ORDER BY created_at LIMIT $1`, limit))
}

// DocumentsExpiringOn implements app.Store.
func (s Store) DocumentsExpiringOn(ctx context.Context, day domain.Date) ([]domain.Document, error) {
	return docs(s.Pool.Query(ctx, selectDoc+` WHERE state = 'APPROVED' AND expires_on = $1::date`, day.String()))
}

// DocumentsExpiredBy implements app.Store.
func (s Store) DocumentsExpiredBy(ctx context.Context, day domain.Date) ([]domain.Document, error) {
	return docs(s.Pool.Query(ctx, selectDoc+` WHERE state = 'APPROVED' AND expires_on <= $1::date`, day.String()))
}

type txn struct{ tx pgx.Tx }

const selectDriver = `SELECT id::text, status, city, display_name, legal_name_enc IS NOT NULL, accept_cash,
	coalesce(active_vehicle_id::text, ''), training_done_at, terms_version, last_liveness_at,
	training_version, activated_at FROM drivers WHERE id = $1`

func (x txn) Driver(ctx context.Context, id string, lock bool) (domain.Driver, error) {
	q := selectDriver
	if lock {
		q += " FOR UPDATE"
	}
	var d domain.Driver
	var status string
	var training, liveness, activated *time.Time
	err := x.tx.QueryRow(ctx, q, id).Scan(&d.ID, &status, &d.City, &d.DisplayName, &d.ProfileComplete, &d.AcceptCash,
		&d.ActiveVehicleID, &training, &d.TermsVersion, &liveness, &d.TrainingVersion, &activated)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, apperr.New(apperr.NotFound, domain.ReasonDriverNotFound, "driver not found")
	}
	d.Status, d.TrainingDoneAt, d.LastLivenessAt, d.ActivatedAt = domain.Status(status), val(training), val(liveness), val(activated)
	return d, err
}

func val(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// text is NULL for an empty string.
func text(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func ptr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (x txn) CreateDriver(ctx context.Context, id string, now time.Time) (bool, error) {
	tag, err := x.tx.Exec(ctx, `INSERT INTO drivers (id, status, created_at, updated_at) VALUES ($1, 'SIGNED_UP', $2, $2)
		ON CONFLICT (id) DO NOTHING`, id, now)
	return err == nil && tag.RowsAffected() == 1, err
}

func (x txn) UpdateDriver(ctx context.Context, d domain.Driver, now time.Time) error {
	var vehicle *string
	if d.ActiveVehicleID != "" {
		vehicle = &d.ActiveVehicleID
	}
	_, err := x.tx.Exec(ctx, `UPDATE drivers SET status = $2, city = $3, display_name = $4, accept_cash = $5,
		active_vehicle_id = $6, training_done_at = $7, terms_version = $8, last_liveness_at = $9,
		training_version = $11, activated_at = $12, version = version + 1, updated_at = $10 WHERE id = $1`,
		d.ID, string(d.Status), d.City, d.DisplayName, d.AcceptCash, vehicle, ptr(d.TrainingDoneAt), d.TermsVersion,
		ptr(d.LastLivenessAt), now, d.TrainingVersion, ptr(d.ActivatedAt))
	return icTaken(err)
}

func (x txn) SetIdentity(ctx context.Context, driverID string, nameEnc, icEnc, icBidx []byte) error {
	_, err := x.tx.Exec(ctx, `UPDATE drivers SET legal_name_enc = $2, ic_number_enc = $3, ic_bidx = $4 WHERE id = $1`,
		driverID, nameEnc, icEnc, icBidx)
	return icTaken(err) // a match against a DEACTIVATED driver is allowed here and routed to review (§5.1)
}

// icTaken names the refusal of a second open account for one person; undoing a deactivation
// meets it too, when the person signed up again.
func icTaken(err error) error {
	if pgdb.UniqueViolation(err, "drivers_ic") {
		return apperr.New(apperr.AlreadyExists, domain.ReasonICTaken, "this IC is already registered to another driver")
	}
	return err
}

const selectVehicle = `SELECT id::text, driver_id::text, plate_norm, make, model, colour, coalesce(model_id, ''),
	coalesce(colour_code, ''), year, seats, tiers, coalesce(rules_version, ''), state FROM vehicles`

func (x txn) Vehicles(ctx context.Context, driverID string) ([]domain.Vehicle, error) {
	rows, err := x.tx.Query(ctx, selectVehicle+` WHERE driver_id = $1 ORDER BY created_at`, driverID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Vehicle, error) {
		var v domain.Vehicle
		var state string
		var year, seats int16
		err := r.Scan(&v.ID, &v.DriverID, &v.Plate, &v.Make, &v.Model, &v.Colour, &v.ModelID, &v.ColourCode, &year, &seats,
			&v.Tiers, &v.RulesVersion, &state)
		v.Year, v.Seats, v.State = int(year), int(seats), domain.VehicleState(state)
		return v, err
	})
}

func (x txn) InsertVehicle(ctx context.Context, v domain.Vehicle) error {
	tiers := v.Tiers
	if tiers == nil {
		tiers = []string{}
	}
	_, err := x.tx.Exec(ctx, `INSERT INTO vehicles (id, driver_id, plate_norm, make, model, colour, model_id, colour_code, year,
		seats, tiers, rules_version, state, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, nullif($7, ''), nullif($8, ''), $9, $10, $11, nullif($12, ''), $13, now())`,
		v.ID, v.DriverID, v.Plate, v.Make, v.Model, v.Colour, v.ModelID, v.ColourCode, v.Year, v.Seats, tiers, v.RulesVersion, string(v.State))
	return err
}

// SetVehicleTiers implements app.Tx.
func (x txn) SetVehicleTiers(ctx context.Context, id string, tiers []string, rulesVersion string) error {
	if tiers == nil {
		tiers = []string{}
	}
	_, err := x.tx.Exec(ctx, `UPDATE vehicles SET tiers = $2, rules_version = nullif($3, '') WHERE id = $1`, id, tiers, rulesVersion)
	return err
}

func (x txn) SetVehicleState(ctx context.Context, id string, s domain.VehicleState) error {
	_, err := x.tx.Exec(ctx, `UPDATE vehicles SET state = $2 WHERE id = $1`, id, string(s))
	if pgdb.UniqueViolation(err, "vehicles_plate_active") {
		return apperr.New(apperr.AlreadyExists, domain.ReasonPlateTaken, "this plate is active on another account")
	}
	return err
}

const selectDoc = `SELECT id::text, driver_id::text, coalesce(vehicle_id::text, ''), kind, expires_on, state,
	coalesce(reject_reason_code, ''), created_at FROM documents`

func scanDoc(r pgx.Row) (domain.Document, error) {
	var d domain.Document
	var kind, state string
	var exp *time.Time
	err := r.Scan(&d.ID, &d.DriverID, &d.VehicleID, &kind, &exp, &state, &d.RejectReason, &d.CreatedAt)
	d.Kind, d.State = domain.DocKind(kind), domain.DocState(state)
	if exp != nil {
		d.ExpiresOn = domain.Date{Y: exp.Year(), M: exp.Month(), D: exp.Day()}
	}
	return d, err
}

func docs(rows pgx.Rows, err error) ([]domain.Document, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Document, error) { return scanDoc(r) })
}

func (x txn) Documents(ctx context.Context, driverID string) ([]domain.Document, error) {
	return docs(x.tx.Query(ctx, selectDoc+` WHERE driver_id = $1 ORDER BY created_at`, driverID))
}

func (x txn) Document(ctx context.Context, id string) (domain.Document, error) {
	d, err := scanDoc(x.tx.QueryRow(ctx, selectDoc+` WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return d, apperr.New(apperr.NotFound, domain.ReasonDocumentNotFound, "document not found")
	}
	return d, err
}

func dateArg(d domain.Date) *string {
	if d.IsZero() {
		return nil
	}
	s := d.String()
	return &s
}

func (x txn) InsertDocument(ctx context.Context, d domain.Document, numberEnc []byte) error {
	var vehicle *string
	if d.VehicleID != "" {
		vehicle = &d.VehicleID
	}
	_, err := x.tx.Exec(ctx, `INSERT INTO documents (id, driver_id, vehicle_id, kind, number_enc, expires_on, state, created_at)
		VALUES ($1, $2, $3, $4, $5, $6::date, $7, $8)`,
		d.ID, d.DriverID, vehicle, string(d.Kind), numberEnc, dateArg(d.ExpiresOn), string(d.State), d.CreatedAt)
	return err
}

func (x txn) SetDocumentState(ctx context.Context, id string, s domain.DocState, reason, reviewer string) error {
	_, err := x.tx.Exec(ctx, `UPDATE documents SET state = $2, reject_reason_code = nullif($3, ''),
		reviewed_by = coalesce(nullif($4, ''), reviewed_by) WHERE id = $1`, id, string(s), reason, reviewer)
	return err
}

func (x txn) SupersedeOthers(ctx context.Context, d domain.Document) error {
	_, err := x.tx.Exec(ctx, `UPDATE documents SET state = 'SUPERSEDED'
		WHERE driver_id = $1 AND kind = $2 AND vehicle_id IS NOT DISTINCT FROM nullif($3, '')::uuid AND id <> $4
		AND state <> 'SUPERSEDED'`, d.DriverID, string(d.Kind), d.VehicleID, d.ID)
	return err
}

func (x txn) RemindOnce(ctx context.Context, documentID string, days int) (bool, error) {
	tag, err := x.tx.Exec(ctx, `INSERT INTO document_reminders (document_id, days) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
		documentID, days)
	return err == nil && tag.RowsAffected() == 1, err
}

func (x txn) Actions(ctx context.Context, driverID string) ([]domain.Action, error) {
	rows, err := x.tx.Query(ctx, `SELECT id::text, driver_id::text, action, reason_code, evidence_category,
		coalesce(case_id::text, ''), actor, coalesce(resolves_action_id::text, ''), appeal_until, created_at
		FROM driver_actions WHERE driver_id = $1 ORDER BY created_at, id`, driverID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Action, error) {
		var a domain.Action
		var kind string
		var appeal *time.Time
		err := r.Scan(&a.ID, &a.DriverID, &kind, &a.Reason, &a.Evidence, &a.CaseID, &a.Actor, &a.Resolves, &appeal, &a.At)
		a.Kind, a.AppealUntil = domain.ActionKind(kind), val(appeal)
		return a, err
	})
}

func (x txn) InsertAction(ctx context.Context, a domain.Action) error {
	var caseID, resolves *string
	if a.CaseID != "" {
		caseID = &a.CaseID
	}
	if a.Resolves != "" {
		resolves = &a.Resolves
	}
	_, err := x.tx.Exec(ctx, `INSERT INTO driver_actions (id, driver_id, action, reason_code, evidence_category, case_id,
		actor, appeal_until, resolves_action_id, created_at, params_version) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		a.ID, a.DriverID, string(a.Kind), a.Reason, a.Evidence, caseID, a.Actor, ptr(a.AppealUntil), resolves, a.At, text(a.ParamsVersion))
	if pgdb.UniqueViolation(err, "driver_actions_resolves") {
		return apperr.New(apperr.FailedPrecondition, domain.ReasonActionNotFound, "suspension already resolved")
	}
	return err
}

const selectSession = `SELECT id::text, driver_id::text, vehicle_id::text, device_id, tier_mask, cash_ok, pending_offline,
	started_at, ended_at, coalesce(end_reason, '') FROM online_sessions`

func scanSession(r pgx.Row) (app.Session, error) {
	var s app.Session
	var mask int32
	var ended *time.Time
	err := r.Scan(&s.ID, &s.DriverID, &s.VehicleID, &s.DeviceID, &mask, &s.CashOK, &s.PendingOffline, &s.StartedAt, &ended, &s.EndReason)
	s.TierMask, s.EndedAt = uint32(mask), val(ended)
	return s, err
}

func (x txn) OpenSession(ctx context.Context, driverID string) (app.Session, bool, error) {
	s, err := scanSession(x.tx.QueryRow(ctx, selectSession+` WHERE driver_id = $1 AND ended_at IS NULL`, driverID))
	if errors.Is(err, pgx.ErrNoRows) {
		return app.Session{}, false, nil
	}
	return s, err == nil, err
}

func (x txn) InsertSession(ctx context.Context, s app.Session) (app.Session, bool, error) {
	tag, err := x.tx.Exec(ctx, `INSERT INTO online_sessions (id, driver_id, vehicle_id, device_id, tier_mask, cash_ok, started_at,
		params_version) VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT (driver_id) WHERE ended_at IS NULL DO NOTHING`,
		s.ID, s.DriverID, s.VehicleID, s.DeviceID, int32(s.TierMask), s.CashOK, s.StartedAt, text(s.ParamsVersion))
	if err != nil {
		return s, false, err
	}
	if tag.RowsAffected() == 1 {
		return s, true, nil
	}
	cur, ok, err := x.OpenSession(ctx, s.DriverID)
	if err == nil && !ok {
		err = apperr.New(apperr.Unavailable, "", "session changed concurrently; retry")
	}
	return cur, false, err
}

func (x txn) EndSession(ctx context.Context, id, reason string, now time.Time) (bool, error) {
	var driverID string
	var started time.Time
	err := x.tx.QueryRow(ctx, `UPDATE online_sessions SET ended_at = $2, end_reason = $3, pending_offline = false
		WHERE id = $1 AND ended_at IS NULL RETURNING driver_id::text, started_at`, id, now, reason).Scan(&driverID, &started)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for day, d := range domain.SplitByDay(started, now) {
		if _, err := x.tx.Exec(ctx, `INSERT INTO online_hours_daily (driver_id, day, seconds) VALUES ($1, $2::date, $3)
			ON CONFLICT (driver_id, day) DO UPDATE SET seconds = online_hours_daily.seconds + EXCLUDED.seconds`,
			driverID, day.String(), int(d.Seconds())); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (x txn) SetPendingOffline(ctx context.Context, sessionID string, pending bool) error {
	_, err := x.tx.Exec(ctx, `UPDATE online_sessions SET pending_offline = $2 WHERE id = $1 AND ended_at IS NULL`, sessionID, pending)
	return err
}

func (x txn) SessionsStartedOn(ctx context.Context, driverID string, day domain.Date) (int, error) {
	var n int
	err := x.tx.QueryRow(ctx, `SELECT count(*) FROM online_sessions WHERE driver_id = $1 AND started_at >= $2 AND started_at < $3`,
		driverID, day.Time(), day.AddDays(1).Time()).Scan(&n)
	return n, err
}

// OnlineOn is the closed sessions' time on day plus the open session's part of it.
func (x txn) OnlineOn(ctx context.Context, driverID string, day domain.Date, now time.Time) (time.Duration, error) {
	var secs int
	err := x.tx.QueryRow(ctx, `SELECT coalesce(sum(seconds), 0) FROM online_hours_daily WHERE driver_id = $1 AND day = $2::date`,
		driverID, day.String()).Scan(&secs)
	if err != nil {
		return 0, err
	}
	total := time.Duration(secs) * time.Second
	if s, ok, err := x.OpenSession(ctx, driverID); err != nil {
		return 0, err
	} else if ok {
		total += domain.SplitByDay(s.StartedAt, now)[day]
	}
	return total, nil
}

// Debt implements app.Tx; no row means no debt.
func (x txn) Debt(ctx context.Context, driverID string) (app.Debt, error) {
	d := app.Debt{CashAllowed: true}
	err := x.tx.QueryRow(ctx, `SELECT cash_allowed, online_blocked FROM driver_debt WHERE driver_id = $1`, driverID).
		Scan(&d.CashAllowed, &d.OnlineBlocked)
	if errors.Is(err, pgx.ErrNoRows) {
		return app.Debt{CashAllowed: true}, nil
	}
	return d, err
}

// SetDebt implements app.Tx.
func (x txn) SetDebt(ctx context.Context, driverID string, d app.Debt, at time.Time) error {
	_, err := x.tx.Exec(ctx, `INSERT INTO driver_debt AS d (driver_id, cash_allowed, online_blocked, updated_at)
		VALUES ($1, $2, $3, $4) ON CONFLICT (driver_id) DO UPDATE
		SET cash_allowed = excluded.cash_allowed, online_blocked = excluded.online_blocked, updated_at = excluded.updated_at
		WHERE d.updated_at <= excluded.updated_at`, driverID, d.CashAllowed, d.OnlineBlocked, at)
	return err
}

func (x txn) LocalRiskFlags(ctx context.Context, driverID, deviceID string) (bool, error) {
	var any bool
	err := x.tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM risk_flags_local WHERE NOT cleared AND
		((subject_type = 'DRIVER' AND subject_id = $1) OR (subject_type = 'DEVICE' AND subject_id = $2)))`,
		driverID, deviceID).Scan(&any)
	return any, err
}

// PutRiskFlag implements app.Tx.
func (x txn) PutRiskFlag(ctx context.Context, f app.RiskFlag) (bool, string, error) {
	var actionID *string
	err := x.tx.QueryRow(ctx, `SELECT action_id::text FROM risk_flags_local WHERE flag_id = $1 FOR UPDATE`, f.ID).Scan(&actionID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, "", err
	}
	tag, err := x.tx.Exec(ctx, `INSERT INTO risk_flags_local AS r (flag_id, subject_type, subject_id, flag, action, cleared,
		updated_at, case_id) VALUES ($1, $2, $3, $4, $5, $6, $7, nullif($8, '')::uuid) ON CONFLICT (flag_id) DO UPDATE
		SET cleared = true, updated_at = excluded.updated_at WHERE excluded.cleared AND NOT r.cleared`,
		f.ID, f.SubjectType, f.SubjectID, f.Flag, f.Action, f.Cleared, f.At, f.CaseID)
	if err != nil {
		return false, "", err
	}
	a := ""
	if actionID != nil {
		a = *actionID
	}
	return tag.RowsAffected() == 1, a, nil
}

// SetRiskFlagAction implements app.Tx.
func (x txn) SetRiskFlagAction(ctx context.Context, flagID, actionID string) error {
	_, err := x.tx.Exec(ctx, `UPDATE risk_flags_local SET action_id = $2 WHERE flag_id = $1`, flagID, actionID)
	return err
}

func (x txn) InsertLiveness(ctx context.Context, l app.Liveness) error {
	_, err := x.tx.Exec(ctx, `INSERT INTO liveness_checks (id, driver_id, device_id, purpose, vendor_ref, result, at)
		VALUES ($1, $2, nullif($3, ''), $4, $5, $6, $7)`, l.ID, l.DriverID, l.DeviceID, l.Purpose, l.VendorRef, l.Result, l.At)
	return err
}

func (x txn) Liveness(ctx context.Context, id string) (app.Liveness, error) {
	var l app.Liveness
	err := x.tx.QueryRow(ctx, `SELECT id::text, driver_id::text, coalesce(device_id, ''), purpose, vendor_ref, result, at
		FROM liveness_checks WHERE id = $1`, id).Scan(&l.ID, &l.DriverID, &l.DeviceID, &l.Purpose, &l.VendorRef, &l.Result, &l.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, apperr.New(apperr.NotFound, domain.ReasonLivenessNotFound, "liveness session not found")
	}
	return l, err
}

func (x txn) SetLivenessResult(ctx context.Context, id, result string, score float64, now time.Time) error {
	_, err := x.tx.Exec(ctx, `UPDATE liveness_checks SET result = $2, score = $3, decided_at = $4 WHERE id = $1`, id, result, score, now)
	return err
}

func (x txn) Publish(ctx context.Context, events ...app.Event) error {
	msgs := make([]outbox.Message, len(events))
	for i, e := range events {
		msgs[i] = outbox.Message{Topic: app.Topic, Key: e.DriverID, Payload: e.Payload}
		if _, ok := e.Payload.(*devicev1.OutboundMessage); ok {
			msgs[i].Topic = app.TopicDevice
		}
	}
	return outbox.Write(ctx, x.tx, msgs...)
}

// LegalName implements app.Tx.
func (x txn) LegalName(ctx context.Context, driverID string) ([]byte, error) {
	var enc []byte
	err := x.tx.QueryRow(ctx, `SELECT legal_name_enc FROM drivers WHERE id = $1`, driverID).Scan(&enc)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(apperr.NotFound, domain.ReasonDriverNotFound, "driver not found")
	}
	return enc, err
}
