package app

import (
	"context"
	"log/slog"
	"time"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/pricing/internal/domain"
)

// Carried fees (PAY-BR-13, TSD §5.1): earlier cash cancellation and no-show fees, which
// payments keeps and the next quote collects as a separate line.

// kindCarriedFee is payments' item kind for a carried fee.
const kindCarriedFee = "CARRIED_FEE"

// OutstandingItem is one item of payments' RiderOutstandingChanged.
type OutstandingItem struct {
	TripID, Kind, State string
	Amount              int64
}

// OutstandingChanged keeps carry:{rider} (consumer prc-carry): the rider's carried items
// that are OPEN. Items COLLECTING on a booked trip are not quoted again.
func (s *Service) OutstandingChanged(ctx context.Context, riderID string, items []OutstandingItem, at time.Time) error {
	var carried []domain.Carried
	for _, it := range items {
		if it.Kind == kindCarriedFee && it.State == "OPEN" && it.Amount > 0 {
			carried = append(carried, domain.Carried{FromTripID: it.TripID, Kind: it.Kind, Amount: it.Amount})
		}
	}
	return s.CarryCache.PutCarried(ctx, riderID, carried, at)
}

// carriedFor is the rider's carried items for a quote; none if the cache is unavailable.
func (s *Service) carriedFor(ctx context.Context, riderID string) []domain.Carried {
	if s.CarryCache == nil || riderID == "" {
		return nil
	}
	items, err := s.CarryCache.Carried(ctx, riderID)
	if err != nil {
		slog.WarnContext(ctx, "carried fees unavailable; quoting without them", obs.Err(err))
		return nil
	}
	return items
}

func carriedItems(items []domain.Carried) []*pricingv1.CarriedItem {
	out := make([]*pricingv1.CarriedItem, 0, len(items))
	for _, c := range items {
		out = append(out, &pricingv1.CarriedItem{FromTripId: c.FromTripID, Kind: c.Kind, AmountMinor: c.Amount})
	}
	return out
}
