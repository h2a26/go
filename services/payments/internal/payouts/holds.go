package payouts

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/pgdb"
)

// Hold sources and states (PAY-BR-29).
const (
	HoldFinance          = "FINANCE"
	HoldSafety           = "SAFETY"
	HoldRisk             = "RISK"
	HoldOpen             = "OPEN"
	HoldReleaseRequested = "RELEASE_REQUESTED"
	HoldReleased         = "RELEASED"
	// TrustSafety asks to release a risk hold when its flag is cleared.
	TrustSafety = "trust-safety"
)

// Reasons.
const (
	ReasonHoldNotFound        = "HOLD_NOT_FOUND"
	ReasonHoldReleased        = "HOLD_RELEASED"
	ReasonReleaseNotRequested = "RELEASE_NOT_REQUESTED"
	ReasonSameStaff           = "SAME_STAFF"
)

// Staff roles that hold payouts (rpcpolicy: holders).
const (
	roleFinance    = "finance"
	roleSafetyLead = "safety_lead"
)

// Hold is a hold on a driver's payouts.
type Hold struct {
	ID, DriverID, Source, Reason, Note, PlacedBy, State      string
	ReleaseRequestedBy, ReleaseNote, ReleasedBy, ExternalRef string
	PlacedAt, ReleasedAt                                     time.Time
}

const holdCols = `id::text, driver_id::text, source, reason, note, placed_by, state, coalesce(release_requested_by, ''),
	coalesce(release_note, ''), coalesce(released_by, ''), coalesce(external_ref, ''), placed_at, coalesce(released_at, 'epoch')`

func scanHold(r pgx.Row) (Hold, error) {
	var h Hold
	err := r.Scan(&h.ID, &h.DriverID, &h.Source, &h.Reason, &h.Note, &h.PlacedBy, &h.State, &h.ReleaseRequestedBy,
		&h.ReleaseNote, &h.ReleasedBy, &h.ExternalRef, &h.PlacedAt, &h.ReleasedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, apperr.New(apperr.NotFound, ReasonHoldNotFound, "no such hold")
	}
	return h, err
}

func staff(ctx context.Context) (string, error) {
	id := grpcx.StaffID(ctx)
	if id == "" {
		return "", apperr.New(apperr.PermissionDenied, "", "staff only")
	}
	return id, nil
}

// PlaceHold holds a driver's payouts at once (PAY-BR-29): Finance, or the safety lead.
func (s *Service) PlaceHold(ctx context.Context, driverID, reason, note string) (Hold, error) {
	by, err := staff(ctx)
	if err != nil {
		return Hold{}, err
	}
	if _, err := uuid.Parse(driverID); err != nil {
		return Hold{}, apperr.New(apperr.Invalid, "", "driver_id is a UUID")
	}
	if reason == "" || len(reason) > 40 || len(note) > 500 {
		return Hold{}, apperr.New(apperr.Invalid, "", "a reason (at most 40) and a note (at most 500) are required")
	}
	source := HoldSafety
	if slices.Contains(grpcx.StaffRoles(ctx), roleFinance) {
		source = HoldFinance
	}
	h := Hold{ID: uuid.Must(uuid.NewV7()).String(), DriverID: driverID, Source: source, Reason: reason, Note: note, PlacedBy: by,
		State: HoldOpen, PlacedAt: s.now()}
	if _, err := s.Pool.Exec(ctx, `INSERT INTO payout_holds (id, driver_id, source, reason, note, placed_by, placed_at, state)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'OPEN')`, h.ID, driverID, source, reason, note, by, h.PlacedAt); err != nil {
		return Hold{}, err
	}
	slog.InfoContext(ctx, "payout hold placed", "hold_id", h.ID, "driver_id", driverID, "source", source, "reason", reason)
	return h, nil
}

// RequestHoldRelease is the first Finance user's half of a release.
func (s *Service) RequestHoldRelease(ctx context.Context, holdID, note string) (Hold, error) {
	by, err := staff(ctx)
	if err != nil {
		return Hold{}, err
	}
	if len(note) > 500 {
		return Hold{}, apperr.New(apperr.Invalid, "", "the note is at most 500")
	}
	return s.changeHold(ctx, holdID, func(tx pgx.Tx, h Hold) error {
		switch h.State {
		case HoldReleased:
			return apperr.New(apperr.FailedPrecondition, ReasonHoldReleased, "the hold is already released")
		case HoldReleaseRequested:
			return nil
		}
		_, err := tx.Exec(ctx, `UPDATE payout_holds SET state = 'RELEASE_REQUESTED', release_requested_by = $2, release_note = $3,
			release_requested_at = $4 WHERE id = $1`, h.ID, by, note, s.now())
		return err
	})
}

// ApproveHoldRelease releases a hold another Finance user asked to release.
func (s *Service) ApproveHoldRelease(ctx context.Context, holdID string) (Hold, error) {
	by, err := staff(ctx)
	if err != nil {
		return Hold{}, err
	}
	return s.changeHold(ctx, holdID, func(tx pgx.Tx, h Hold) error {
		switch {
		case h.State == HoldReleased:
			return apperr.New(apperr.FailedPrecondition, ReasonHoldReleased, "the hold is already released")
		case h.State != HoldReleaseRequested:
			return apperr.New(apperr.FailedPrecondition, ReasonReleaseNotRequested, "ask to release the hold first")
		case h.ReleaseRequestedBy == by:
			return apperr.New(apperr.FailedPrecondition, ReasonSameStaff, "another Finance user approves the release")
		}
		_, err := tx.Exec(ctx, `UPDATE payout_holds SET state = 'RELEASED', released_by = $2, released_at = $3 WHERE id = $1`,
			h.ID, by, s.now())
		if err == nil {
			slog.InfoContext(ctx, "payout hold released", "hold_id", h.ID, "driver_id", h.DriverID)
		}
		return err
	})
}

func (s *Service) changeHold(ctx context.Context, holdID string, f func(pgx.Tx, Hold) error) (Hold, error) {
	if _, err := uuid.Parse(holdID); err != nil {
		return Hold{}, apperr.New(apperr.NotFound, ReasonHoldNotFound, "no such hold")
	}
	var out Hold
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		h, err := scanHold(tx.QueryRow(ctx, `SELECT `+holdCols+` FROM payout_holds WHERE id = $1 FOR UPDATE`, holdID))
		if err != nil {
			return err
		}
		if err := f(tx, h); err != nil {
			return err
		}
		out, err = scanHold(tx.QueryRow(ctx, `SELECT `+holdCols+` FROM payout_holds WHERE id = $1`, holdID))
		return err
	})
	return out, err
}

// ListHolds lists holds, newest first: by driver and state when given, else those not yet
// released.
func (s *Service) ListHolds(ctx context.Context, driverID, state string, limit int) ([]Hold, error) {
	var drv any
	if driverID != "" {
		if _, err := uuid.Parse(driverID); err != nil {
			return nil, nil //nolint:nilerr // not an ID, so no holds
		}
		drv = driverID
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+holdCols+` FROM payout_holds
		WHERE ($1::uuid IS NULL OR driver_id = $1::uuid) AND (($2 = '' AND state <> 'RELEASED') OR state = $2)
		ORDER BY placed_at DESC, id DESC LIMIT $3`, drv, state, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Hold
	for rows.Next() {
		h, err := scanHold(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// RiskFlag is trust-safety's RiskFlagged with the HOLD_PAYOUT action on a driver.
type RiskFlag struct {
	FlagID, DriverID, Reason string
	Cleared                  bool
}

// ApplyRiskFlag opens a RISK hold for a flag, once; a cleared flag asks to release it, so
// one Finance user approves (the safety team's clearing is the first pair of eyes).
func (s *Service) ApplyRiskFlag(ctx context.Context, f RiskFlag) error {
	now := s.now()
	if !f.Cleared {
		reason := f.Reason
		if reason == "" {
			reason = "RISK_FLAG"
		}
		tag, err := s.Pool.Exec(ctx, `INSERT INTO payout_holds (id, driver_id, source, reason, placed_by, placed_at, state, external_ref)
			VALUES ($1, $2, 'RISK', $3, $4, $5, 'OPEN', $6) ON CONFLICT (source, external_ref) DO NOTHING`,
			uuid.Must(uuid.NewV7()), f.DriverID, truncate(reason, 40), TrustSafety, now, f.FlagID)
		if err == nil && tag.RowsAffected() > 0 {
			slog.InfoContext(ctx, "payout hold placed for a risk flag", "driver_id", f.DriverID, "flag_id", f.FlagID)
		}
		return err
	}
	_, err := s.Pool.Exec(ctx, `UPDATE payout_holds SET state = 'RELEASE_REQUESTED', release_requested_by = $2,
		release_note = 'risk flag cleared', release_requested_at = $3 WHERE source = 'RISK' AND external_ref = $1 AND state = 'OPEN'`,
		f.FlagID, TrustSafety, now)
	return err
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Payout is one driver's payout of one day, with the account it went to.
type Payout struct {
	ID, DriverID, Day, State, SkipReason, FailureReason, BankCode, Last4, ValueDate string
	Available, Netting, Amount, Fee                                                 int64
	CreatedAt, PaidAt                                                               time.Time
}

// BatchSummary is a day's batch.
type BatchSummary struct {
	Day                       string
	CreatedAt                 time.Time
	Drivers, Created, Skipped int
	Amount, Netting           int64
}

// ListPayouts lists payouts: a day's batch by driver, or the latest first; one driver's
// when driverID is set.
func (s *Service) ListPayouts(ctx context.Context, day, driverID string, limit int) ([]Payout, *BatchSummary, error) {
	var d, drv any
	if day != "" {
		if _, err := time.Parse(time.DateOnly, day); err != nil {
			return nil, nil, apperr.New(apperr.Invalid, "", "day is YYYY-MM-DD")
		}
		d = day
	}
	if driverID != "" {
		if _, err := uuid.Parse(driverID); err != nil {
			return nil, nil, apperr.New(apperr.Invalid, "", "driver_id is a UUID")
		}
		drv = driverID
	}
	rows, err := s.Pool.Query(ctx, `SELECT p.id::text, p.driver_id::text, p.day::text, p.state, coalesce(p.skip_reason, ''),
			coalesce(p.failure_reason, ''), coalesce(b.bank_code, ''), coalesce(b.last4, ''), coalesce(p.value_date::text, ''),
			p.available_minor, p.netting_minor, p.amount_minor, coalesce(p.fee_minor, 0), p.created_at, coalesce(p.paid_at, 'epoch')
		FROM payouts p LEFT JOIN bank_accounts b ON b.id = p.bank_account_id
		WHERE ($1::date IS NULL OR p.day = $1::date) AND ($2::uuid IS NULL OR p.driver_id = $2::uuid)
		ORDER BY CASE WHEN $1::date IS NULL THEN p.day END DESC, p.driver_id LIMIT $3`, d, drv, limit)
	if err != nil {
		return nil, nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Payout])
	if err != nil || day == "" {
		return out, nil, err
	}
	var b BatchSummary
	err = s.Pool.QueryRow(ctx, `SELECT day::text, created_at, drivers, created, skipped, amount_minor, netting_minor
		FROM payout_batches WHERE day = $1`, day).Scan(&b.Day, &b.CreatedAt, &b.Drivers, &b.Created, &b.Skipped, &b.Amount, &b.Netting)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil, nil
	}
	return out, &b, err
}
