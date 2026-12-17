// Package postgres implements pricing's Postgres ports with hand-written SQL (conventions
// §2): promo budgets and redemptions (TSD §5.3), quote-signing public keys (§5.2) and toll
// rates. A promo budget is money, so it lives here and never only in a cache.
package postgres

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/idem"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/pricing/internal/app"
	"github.com/h2a26/go/services/pricing/internal/domain"
)

// TopicPromo is pricing.promo.lifecycle.v1, keyed by campaign.
const TopicPromo = "pricing.promo.lifecycle.v1"

// ConsumerPromo is the processed_events name of the prc-promo consumer.
const ConsumerPromo = "prc-promo"

// Redemption states.
const (
	reserved = "RESERVED"
	consumed = "CONSUMED"
	released = "RELEASED"
)

// Promos is app.Promos.
type Promos struct{ Pool *pgxpool.Pool }

var _ app.Promos = Promos{}

type eligibility struct {
	Cities []string `json:"cities,omitempty"`
	Tiers  []string `json:"tiers,omitempty"`
}

// Campaigns implements app.Promos: the active campaigns that have a code.
func (s Promos) Campaigns(ctx context.Context) ([]domain.Campaign, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, code, kind, value, coalesce(cap_minor, 0), eligibility, uses_per_rider,
		budget_minor, spent_minor, state, starts_at, ends_at FROM promo_campaigns WHERE state = 'ACTIVE' AND code IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (domain.Campaign, error) {
		var c domain.Campaign
		var id uuid.UUID
		var el []byte
		if err := r.Scan(&id, &c.Code, &c.Kind, &c.Value, &c.CapMinor, &el, &c.UsesPerRider, &c.BudgetMinor, &c.SpentMinor,
			&c.State, &c.StartsAt, &c.EndsAt); err != nil {
			return c, err
		}
		var e eligibility
		if err := json.Unmarshal(el, &e); err != nil {
			return c, err
		}
		c.ID, c.Cities, c.Tiers = id.String(), e.Cities, e.Tiers
		return c, nil
	})
}

// CreateCampaign stores an ACTIVE campaign; local development only, until the admin
// RPCs (ProposePromoCampaign, ApprovePromoCampaign with four-eyes) exist.
func (s Promos) CreateCampaign(ctx context.Context, c domain.Campaign, createdBy string) (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	el, _ := json.Marshal(eligibility{Cities: c.Cities, Tiers: c.Tiers})
	var capMinor *int64
	if c.CapMinor > 0 {
		capMinor = &c.CapMinor
	}
	_, err = s.Pool.Exec(ctx, `INSERT INTO promo_campaigns (id, code, kind, value, cap_minor, eligibility, uses_per_rider,
		budget_minor, state, starts_at, ends_at, created_by) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'ACTIVE',$9,$10,$11)`,
		id, c.Code, c.Kind, c.Value, capMinor, el, c.UsesPerRider, c.BudgetMinor, c.StartsAt, c.EndsAt, createdBy)
	return id.String(), err
}

// Spent returns a campaign's spent budget (tests and ops).
func (s Promos) Spent(ctx context.Context, campaignID string) (int64, error) {
	var v int64
	err := s.Pool.QueryRow(ctx, "SELECT spent_minor FROM promo_campaigns WHERE id = $1", campaignID).Scan(&v)
	return v, err
}

// Uses implements app.Promos.
func (s Promos) Uses(ctx context.Context, campaignID, riderID string) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM promo_redemptions WHERE campaign_id = $1 AND rider_id = $2
		AND state <> 'RELEASED'`, campaignID, riderID).Scan(&n)
	return n, err
}

// Reserve implements app.Promos (TSD §5.3). The campaign row is locked first, so claims
// on one campaign run one at a time and each sees every earlier claim's spend and
// redemption (READ COMMITTED takes a new snapshot per statement).
func (s Promos) Reserve(ctx context.Context, r app.Reservation, allowOver bool) (bool, error) {
	var over bool
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		over = false
		var budget, spent int64
		var state string
		var starts, ends time.Time
		var perRider int
		err := tx.QueryRow(ctx, `SELECT budget_minor, spent_minor, state, starts_at, ends_at, uses_per_rider
			FROM promo_campaigns WHERE id = $1 FOR UPDATE`, r.CampaignID).Scan(&budget, &spent, &state, &starts, &ends, &perRider)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(apperr.FailedPrecondition, domain.ReasonPromoInvalid, "no such campaign")
		}
		if err != nil {
			return err
		}
		var cur string
		var trip *uuid.UUID
		err = tx.QueryRow(ctx, "SELECT state, trip_id FROM promo_redemptions WHERE quote_id = $1", r.QuoteID).Scan(&cur, &trip)
		switch {
		case err == nil && cur != released:
			// Claimed already (a retry, or the consumer after a claim): reserve nothing more.
			if r.TripID != "" && trip == nil {
				_, err = tx.Exec(ctx, "UPDATE promo_redemptions SET trip_id = $2 WHERE quote_id = $1", r.QuoteID, r.TripID)
			}
			return err
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		if !allowOver {
			if state != domain.CampaignActive || r.At.Before(starts) || !r.At.Before(ends) {
				return apperr.New(apperr.FailedPrecondition, domain.ReasonPromoNoLongerValid, "campaign is not running")
			}
			var uses int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM promo_redemptions WHERE campaign_id = $1 AND rider_id = $2
				AND state <> 'RELEASED'`, r.CampaignID, r.RiderID).Scan(&uses); err != nil {
				return err
			}
			if uses >= perRider {
				return apperr.New(apperr.FailedPrecondition, domain.ReasonPromoNoLongerValid, "rider has used the promo")
			}
			if spent+r.Discount > budget {
				return apperr.New(apperr.FailedPrecondition, domain.ReasonPromoBudgetExhausted, "campaign budget exhausted")
			}
		}
		over = spent+r.Discount > budget
		if _, err := tx.Exec(ctx, "UPDATE promo_campaigns SET spent_minor = spent_minor + $2 WHERE id = $1",
			r.CampaignID, r.Discount); err != nil {
			return err
		}
		var tripID *string
		if r.TripID != "" {
			tripID = &r.TripID
		}
		if _, err := tx.Exec(ctx, `INSERT INTO promo_redemptions (quote_id, request_id, trip_id, campaign_id, rider_id,
			discount_minor, state, over_budget, created_at) VALUES ($1,$2,$3,$4,$5,$6,'RESERVED',$7,$8)
			ON CONFLICT (quote_id) DO UPDATE SET state = 'RESERVED', request_id = EXCLUDED.request_id,
			  trip_id = coalesce(EXCLUDED.trip_id, promo_redemptions.trip_id), discount_minor = EXCLUDED.discount_minor,
			  over_budget = EXCLUDED.over_budget, created_at = EXCLUDED.created_at, settled_at = NULL`,
			r.QuoteID, r.RequestID, tripID, r.CampaignID, r.RiderID, r.Discount, over, r.At); err != nil {
			return err
		}
		return outbox.Write(ctx, tx, outbox.Message{Topic: TopicPromo, Key: r.CampaignID, Payload: &pricingv1.PromoRedeemed{
			QuoteId: r.QuoteID, TripId: r.TripID, CampaignId: r.CampaignID, RiderId: r.RiderID, DiscountMinor: r.Discount,
			OverBudget: over, AtMs: r.At.UnixMilli()}})
	})
	return over, err
}

// errNoReservation rolls back AttachTrip's transaction, processed_events row included, so
// the event is looked at again once the app has made the reservation.
var errNoReservation = errors.New("no reservation")

// AttachTrip implements app.Promos. A released reservation (the orphan sweeper got there
// first) counts as none, so the app reserves it again for the booked trip.
func (s Promos) AttachTrip(ctx context.Context, eventID, quoteID, tripID string) (bool, error) {
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		first, err := idem.FirstDelivery(ctx, tx, ConsumerPromo, eventID)
		if err != nil || !first {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE promo_redemptions SET trip_id = $2 WHERE quote_id = $1 AND state <> 'RELEASED'`,
			quoteID, tripID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errNoReservation
		}
		return nil
	})
	if errors.Is(err, errNoReservation) {
		return false, nil
	}
	return err == nil, err
}

type redemption struct {
	quoteID, campaignID, riderID string
	tripID                       *uuid.UUID
	discount                     int64
}

func (r redemption) trip() string {
	if r.tripID == nil {
		return ""
	}
	return r.tripID.String()
}

// Settle implements app.Promos.
func (s Promos) Settle(ctx context.Context, eventID, tripID string, consume bool, final int64, at time.Time) error {
	return pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		first, err := idem.FirstDelivery(ctx, tx, ConsumerPromo, eventID)
		if err != nil || !first {
			return err
		}
		var r redemption
		var cid, rid uuid.UUID
		err = tx.QueryRow(ctx, `SELECT quote_id, campaign_id, rider_id, trip_id, discount_minor FROM promo_redemptions
			WHERE trip_id = $1 AND state = 'RESERVED' FOR UPDATE`, tripID).Scan(&r.quoteID, &cid, &rid, &r.tripID, &r.discount)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // no promo on this trip
		}
		if err != nil {
			return err
		}
		r.campaignID, r.riderID = cid.String(), rid.String()
		if !consume {
			return release(ctx, tx, r, "TRIP_CANCELLED", at)
		}
		final = max(0, min(final, r.discount))
		if _, err := tx.Exec(ctx, `UPDATE promo_redemptions SET state = 'CONSUMED', discount_minor = $2, settled_at = $3
			WHERE quote_id = $1`, r.quoteID, final, at); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE promo_campaigns SET spent_minor = spent_minor - $2 WHERE id = $1",
			r.campaignID, r.discount-final); err != nil {
			return err
		}
		return outbox.Write(ctx, tx, outbox.Message{Topic: TopicPromo, Key: r.campaignID, Payload: &pricingv1.PromoConsumed{
			QuoteId: r.quoteID, TripId: tripID, CampaignId: r.campaignID, RiderId: r.riderID, DiscountMinor: final, AtMs: at.UnixMilli()}})
	})
}

func release(ctx context.Context, tx pgx.Tx, r redemption, reason string, at time.Time) error {
	if _, err := tx.Exec(ctx, "UPDATE promo_redemptions SET state = 'RELEASED', settled_at = $2 WHERE quote_id = $1",
		r.quoteID, at); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE promo_campaigns SET spent_minor = spent_minor - $2 WHERE id = $1",
		r.campaignID, r.discount); err != nil {
		return err
	}
	return outbox.Write(ctx, tx, outbox.Message{Topic: TopicPromo, Key: r.campaignID, Payload: &pricingv1.PromoReleased{
		QuoteId: r.quoteID, TripId: r.trip(), CampaignId: r.campaignID, RiderId: r.riderID, DiscountMinor: r.discount,
		Reason: reason, AtMs: at.UnixMilli()}})
}

// ReleaseOrphans implements app.Promos, 200 at a time; SKIP LOCKED leaves a reservation
// a claim or the consumer holds to that transaction.
func (s Promos) ReleaseOrphans(ctx context.Context, cutoff, at time.Time) (int, error) {
	n := 0
	err := pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		n = 0
		rows, err := tx.Query(ctx, `SELECT quote_id, campaign_id, rider_id, discount_minor FROM promo_redemptions
			WHERE state = 'RESERVED' AND trip_id IS NULL AND created_at < $1 ORDER BY created_at LIMIT 200
			FOR UPDATE SKIP LOCKED`, cutoff)
		if err != nil {
			return err
		}
		rs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (redemption, error) {
			var r redemption
			var cid, rid uuid.UUID
			err := row.Scan(&r.quoteID, &cid, &rid, &r.discount)
			r.campaignID, r.riderID = cid.String(), rid.String()
			return r, err
		})
		if err != nil {
			return err
		}
		for _, r := range rs {
			if err := release(ctx, tx, r, "ORPHANED", at); err != nil {
				return err
			}
		}
		n = len(rs)
		return nil
	})
	return n, err
}

// Keys is app.Keys: public keys by kid, cached for the life of the process (a public key
// never changes).
type Keys struct {
	Pool  *pgxpool.Pool
	cache sync.Map // kid → ed25519.PublicKey
}

var _ app.Keys = (*Keys)(nil)

// Register stores a public key as ACTIVE; idempotent.
func (k *Keys) Register(ctx context.Context, kid string, pub ed25519.PublicKey, at time.Time) error {
	_, err := k.Pool.Exec(ctx, `INSERT INTO quote_signing_keys (kid, public_key, state, activated_at)
		VALUES ($1, $2, 'ACTIVE', $3) ON CONFLICT (kid) DO NOTHING`, kid, []byte(pub), at)
	return err
}

// PublicKey implements app.Keys.
func (k *Keys) PublicKey(ctx context.Context, kid string) (ed25519.PublicKey, bool, error) {
	if v, ok := k.cache.Load(kid); ok {
		return v.(ed25519.PublicKey), true, nil
	}
	var b []byte
	err := k.Pool.QueryRow(ctx, "SELECT public_key FROM quote_signing_keys WHERE kid = $1", kid).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	k.cache.Store(kid, ed25519.PublicKey(b))
	return b, true, nil
}

// BookingOverlap is how long a retired key still verifies bookings: longer than a quote
// lives (TSD §5.2).
const BookingOverlap = 24 * time.Hour

// List implements app.Keys.
func (k *Keys) List(ctx context.Context, includeRetired bool, now time.Time) ([]app.QuoteKey, error) {
	rows, err := k.Pool.Query(ctx, `SELECT kid, public_key, state, activated_at, retired_at FROM quote_signing_keys
		WHERE $1 OR state = 'ACTIVE' OR retired_at > $2 ORDER BY activated_at`, includeRetired, now.Add(-BookingOverlap))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (app.QuoteKey, error) {
		var q app.QuoteKey
		var pub []byte
		var retired *time.Time
		err := r.Scan(&q.Kid, &pub, &q.State, &q.Activated, &retired)
		q.Public = pub
		if retired != nil {
			q.Retired = *retired
		}
		return q, err
	})
}

// VehicleClass is the toll class of every car tier (Class 1); a motorcycle tier would
// add its own.
const VehicleClass = 1

// Tolls is app.TollRates over the toll_rates table, reloaded every 5 minutes: rates
// change a few times a year and FinalizeFare must not wait on the database.
type Tolls struct {
	Pool *pgxpool.Pool

	mu     sync.Mutex
	rates  []tollRate
	loaded time.Time
}

type tollRate struct {
	entry, exit string
	amount      int64
	from, to    time.Time // to zero: open-ended
}

var _ app.TollRates = (*Tolls)(nil)

// Rate implements app.TollRates.
func (t *Tolls) Rate(ctx context.Context, entry, exit string, at time.Time) (int64, bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.loaded.IsZero() || time.Since(t.loaded) > 5*time.Minute {
		rows, err := t.Pool.Query(ctx, `SELECT entry_plaza_id, coalesce(exit_plaza_id, ''), amount_minor, valid_from, valid_to
			FROM toll_rates WHERE vehicle_class = $1`, VehicleClass)
		if err != nil {
			return 0, false, err
		}
		rs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (tollRate, error) {
			var tr tollRate
			var to *time.Time
			err := r.Scan(&tr.entry, &tr.exit, &tr.amount, &tr.from, &to)
			if to != nil {
				tr.to = *to
			}
			return tr, err
		})
		if err != nil {
			return 0, false, err
		}
		t.rates, t.loaded = rs, time.Now()
	}
	var best *tollRate
	for i, r := range t.rates {
		if r.entry == entry && r.exit == exit && !at.Before(r.from) && (r.to.IsZero() || at.Before(r.to)) &&
			(best == nil || r.from.After(best.from)) {
			best = &t.rates[i]
		}
	}
	if best == nil {
		return 0, false, nil
	}
	return best.amount, true, nil
}

// PromoBlocked implements app.PromoBlocks.
func (s Promos) PromoBlocked(ctx context.Context, riderID string) (bool, error) {
	var blocked bool
	err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM promo_blocks WHERE rider_id = $1)`, riderID).Scan(&blocked)
	return blocked, err
}

// SetPromoBlock implements app.PromoBlocks.
func (s Promos) SetPromoBlock(ctx context.Context, flagID, riderID string, cleared bool) error {
	if cleared {
		_, err := s.Pool.Exec(ctx, `DELETE FROM promo_blocks WHERE flag_id = $1`, flagID)
		return err
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO promo_blocks (flag_id, rider_id, created_at) VALUES ($1, $2, now())
		ON CONFLICT DO NOTHING`, flagID, riderID)
	return err
}
