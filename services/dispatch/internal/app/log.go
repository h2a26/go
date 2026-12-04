package app

import (
	"context"
	"log/slog"

	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/dispatch/internal/domain"
)

func offerAttrs(o *domain.Offer) []any {
	return []any{obs.TripID(o.JobID), obs.DriverID(o.DriverID), obs.OfferID(o.ID), "search_round", o.Round}
}

func slogWarn(ctx context.Context, msg string, o *domain.Offer, err error) {
	slog.WarnContext(ctx, msg, append(offerAttrs(o), obs.Err(err))...)
}

func slogInfo(ctx context.Context, msg string, o *domain.Offer, extra ...any) {
	slog.InfoContext(ctx, msg, append(offerAttrs(o), extra...)...)
}
