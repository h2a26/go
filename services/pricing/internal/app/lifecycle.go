package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/pricing/internal/domain"
	"github.com/h2a26/go/services/pricing/internal/geo"
)

// TripRequested is trip's TripRequested as pricing reads it.
type TripRequested struct {
	EventID, TripID, RiderID, QuoteID string
	Tier                              string
	Pickup                            geo.Point
	At                                time.Time
}

// CountBooking counts a booking in the pickup's res-7 cell (consumer prc-demand).
func (s *Service) CountBooking(ctx context.Context, e TripRequested) error {
	cell := geo.Cell(e.Pickup, geo.ResSurge)
	if cell == "" || e.Tier == "" {
		return nil
	}
	return s.Quotes.CountBooking(ctx, e.EventID, e.TripID, cell, e.Tier, e.At)
}

// CountNoDriver counts an unmet search as demand in the trip's cell (consumer prc-demand).
func (s *Service) CountNoDriver(ctx context.Context, eventID, tripID string, at time.Time) error {
	ok, err := s.Quotes.CountNoDriver(ctx, eventID, tripID, at)
	if err == nil && !ok {
		slog.DebugContext(ctx, "NoDriverFound for a trip pricing has not seen", obs.TripID(tripID))
	}
	return err
}

// AttachTrip names the trip of a quote's promo reservation (consumer prc-promo). A
// quote booked while ClaimQuote was unavailable has no reservation: it is made now from
// the stored quote, past the budget if need be, because the rider was shown the price
// (TSD §5.3).
func (s *Service) AttachTrip(ctx context.Context, e TripRequested) error {
	found, err := s.Promos.AttachTrip(ctx, e.EventID, e.QuoteID, e.TripID)
	if err != nil || found {
		return err
	}
	signed, ok, err := s.Quotes.Quote(ctx, e.QuoteID)
	if err != nil {
		return err
	}
	if !ok {
		// Trip consumed TripRequested's quote long after it expired: nothing to reconcile from.
		slog.WarnContext(ctx, "booked quote not found for promo reconciliation", obs.TripID(e.TripID))
		return nil
	}
	q, err := s.verify(ctx, signed)
	if apperr.KindOf(err) == apperr.FailedPrecondition {
		slog.WarnContext(ctx, "booked quote does not verify", obs.TripID(e.TripID))
		return nil
	}
	if err != nil || q.GetPromoCampaignId() == "" {
		return err
	}
	over, err := s.Promos.Reserve(ctx, Reservation{QuoteID: q.GetQuoteId(), RequestID: "trip:" + e.TripID, TripID: e.TripID,
		CampaignID: q.GetPromoCampaignId(), RiderID: q.GetRiderId(), Discount: q.GetPromoDiscountMinor(), At: s.now()}, true)
	if err != nil {
		return err
	}
	if over {
		s.m.overBudget.Add(ctx, 1)
	}
	slog.InfoContext(ctx, "promo reserved from a locally verified booking", obs.TripID(e.TripID), "over_budget", over)
	return nil
}

// TripCancelled releases the trip's reservation to the budget (consumer prc-promo).
func (s *Service) TripCancelled(ctx context.Context, eventID, tripID string) error {
	return s.Promos.Settle(ctx, eventID, tripID, false, 0, s.now())
}

// FareFinalized consumes the trip's reservation at the final discount (consumer prc-promo).
func (s *Service) FareFinalized(ctx context.Context, eventID, tripID string, discount int64) error {
	return s.Promos.Settle(ctx, eventID, tripID, true, discount, s.now())
}

// OrphanAfter is how long a reservation may wait for its trip: trip claims before its own
// transaction, which can fail and never be retried (TSD §5.3).
const OrphanAfter = 15 * time.Minute

// ReleaseOrphans gives back the budget of reservations no trip ever named.
func (s *Service) ReleaseOrphans(ctx context.Context) (int, error) {
	now := s.now()
	n, err := s.Promos.ReleaseOrphans(ctx, now.Add(-OrphanAfter), now)
	if n > 0 {
		slog.InfoContext(ctx, "orphaned promo reservations released", "count", n)
	}
	if err != nil || s.Vouchers == nil {
		return n, err
	}
	riders, err := s.Vouchers.ReleaseOrphans(ctx, now.Add(-OrphanAfter), now)
	for _, r := range riders {
		s.refreshVouchers(ctx, r)
	}
	if len(riders) > 0 {
		slog.InfoContext(ctx, "orphaned voucher reservations released", "count", len(riders))
	}
	return n + len(riders), err
}

// CheckPromo says whether a rider may apply a code in a city now (rider-bff, as they type).
func (s *Service) CheckPromo(ctx context.Context, riderID, code, city string) (domain.Campaign, error) {
	if riderID == "" || code == "" || city == "" {
		return domain.Campaign{}, apperr.New(apperr.Invalid, "", "rider_id, code and city are required")
	}
	c, reason := s.promoFor(ctx, riderID, code, city, s.now())
	if reason != "" {
		return domain.Campaign{}, apperr.New(apperr.FailedPrecondition, reason, "promo does not apply")
	}
	return *c, nil
}
