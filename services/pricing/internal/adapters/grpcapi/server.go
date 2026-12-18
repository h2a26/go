// Package grpcapi serves rh.pricing.v1.PricingService (pricing TSD §2). Which service
// may call which RPC (rider-bff: CreateQuotes, CheckPromo; trip: ClaimQuote,
// FinalizeFare, GetFeeSchedule) is the mesh's authorization policy (ADR-0005), not built
// locally.
package grpcapi

import (
	"context"
	"github.com/h2a26/go/internal/svctypes"
	"maps"
	"slices"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/services/pricing/internal/app"
	"github.com/h2a26/go/services/pricing/internal/domain"
	"github.com/h2a26/go/services/pricing/internal/geo"
)

// Server implements pricingv1.PricingServiceServer.
type Server struct {
	pricingv1.UnimplementedPricingServiceServer
	App *app.Service
}

func point(ll *commonv1.LatLng) geo.Point {
	return geo.Point{LatE7: ll.GetLatE7(), LngE7: ll.GetLngE7()}
}

func (s *Server) CreateQuotes(ctx context.Context, r *pricingv1.CreateQuotesRequest) (*pricingv1.CreateQuotesResponse, error) {
	offers, promoReason, err := s.App.CreateQuotes(ctx, app.QuoteRequest{RiderID: r.GetRiderId(), SessionID: r.GetSessionId(),
		Pickup: point(r.GetPickup()), Dropoff: point(r.GetDropoff()), PickupPointID: r.GetPickupPointId(), Tiers: r.GetTiers(),
		PromoCode: r.GetPromoCode()})
	if err != nil {
		return nil, err
	}
	out := &pricingv1.CreateQuotesResponse{PromoRejectedReason: promoReason}
	for _, o := range offers {
		out.Offers = append(out.Offers, &pricingv1.QuoteOffer{Quote: o.Quote, SignedQuote: o.Signed})
	}
	return out, nil
}

func (s *Server) ClaimQuote(ctx context.Context, r *pricingv1.ClaimQuoteRequest) (*pricingv1.ClaimQuoteResponse, error) {
	q, signed, err := s.App.ClaimQuote(ctx, app.ClaimRequest{QuoteID: r.GetQuoteId(), RequestID: r.GetRequestId(),
		RiderID: r.GetRiderId(), Signed: r.GetSignedQuote()})
	if err != nil {
		return nil, err
	}
	return &pricingv1.ClaimQuoteResponse{SignedQuote: signed, Quote: q}, nil
}

func (s *Server) GetQuoteKeys(ctx context.Context, r *pricingv1.GetQuoteKeysRequest) (*pricingv1.GetQuoteKeysResponse, error) {
	ks, err := s.App.QuoteKeys(ctx, r.GetIncludeRetired())
	if err != nil {
		return nil, err
	}
	out := &pricingv1.GetQuoteKeysResponse{}
	for _, k := range ks {
		qk := &pricingv1.QuoteKey{Kid: k.Kid, PublicKey: k.Public, State: k.State, ActivatedAtMs: k.Activated.UnixMilli()}
		if !k.Retired.IsZero() {
			qk.RetiredAtMs = k.Retired.UnixMilli()
		}
		out.Keys = append(out.Keys, qk)
	}
	return out, nil
}

func (s *Server) FinalizeFare(ctx context.Context, r *pricingv1.FinalizeFareRequest) (*pricingv1.FinalizeFareResponse, error) {
	b, version, err := s.App.FinalizeFare(ctx, app.FinalizeRequest{Snapshot: r.GetQuoteSnapshot(), Actuals: r.GetActuals(),
		BillableWaitingS: int(r.GetBillableWaitingS()), ParamsVersion: r.GetParamsVersion()})
	if err != nil {
		return nil, err
	}
	return &pricingv1.FinalizeFareResponse{Breakdown: Breakdown(b, version)}, nil
}

func (s *Server) ReviewFare(ctx context.Context, r *pricingv1.ReviewFareRequest) (*pricingv1.ReviewFareResponse, error) {
	orig, corr, evidence, version, err := s.App.ReviewFare(ctx, app.ReviewRequest{FinalizeRequest: app.FinalizeRequest{
		Snapshot: r.GetQuoteSnapshot(), Actuals: r.GetActuals(), BillableWaitingS: int(r.GetBillableWaitingS()),
		ParamsVersion: r.GetParamsVersion()}, Correction: r.GetCorrection(), ArrivalVerified: r.GetArrivalVerified()})
	if err != nil {
		return nil, err
	}
	return &pricingv1.ReviewFareResponse{Original: Breakdown(orig, version), Corrected: Breakdown(corr, version), Evidence: evidence}, nil
}

// Breakdown converts a final fare to its wire form.
func Breakdown(b domain.Breakdown, version string) *pricingv1.FareBreakdown {
	l, d := b.Rider, b.Driver
	out := &pricingv1.FareBreakdown{
		Rider: &pricingv1.FareLines{BaseMinor: l.Base, DistanceMinor: l.Distance, TimeMinor: l.Time, MinimumAdjustmentMinor: l.MinimumAdj,
			SurgeMinor: l.Surge, BookingFeeMinor: l.BookingFee, TollsMinor: l.Tolls, SurchargesMinor: l.Surcharges,
			WaitingMinor: l.Waiting, PromoMinor: l.Promo, RoundingMinor: l.Rounding, CarriedMinor: l.Carried,
			VoucherMinor: l.Voucher},
		Driver: &pricingv1.DriverLines{FareMinor: d.Fare, TollsMinor: d.Tolls, WaitingMinor: d.Waiting, TopupMinor: d.Topup,
			CommissionMinor: d.Commission, UnreimbursedTollsMinor: d.UnreimbursedTolls},
		RiderTotalMinor: l.Total(), DriverNetMinor: d.Net(), TopupMinor: d.Topup, Flags: b.Flags, ParamsVersion: version,
		VoucherId: b.VoucherID, VoucherRefundId: b.VoucherRefundID,
	}
	for _, c := range b.Carried {
		out.Carried = append(out.Carried, &pricingv1.CarriedItem{FromTripId: c.FromTripID, Kind: c.Kind, AmountMinor: c.Amount})
	}
	return out
}

func (s *Server) GetFeeSchedule(_ context.Context, r *pricingv1.GetFeeScheduleRequest) (*pricingv1.GetFeeScheduleResponse, error) {
	f, err := s.App.Fees(r.GetCity(), r.GetTier())
	if err != nil {
		return nil, err
	}
	return &pricingv1.GetFeeScheduleResponse{CancellationFeeMinor: f.CancelFee, NoShowFeeMinor: f.NoShowFee,
		WaitingFeePerMinMinor: f.WaitPerMin, CommissionBp: f.CommissionBP, ParamsVersion: f.ParamsVersion}, nil
}

func (s *Server) GetSurgeMap(_ context.Context, r *pricingv1.GetSurgeMapRequest) (*pricingv1.GetSurgeMapResponse, error) {
	m, err := s.App.SurgeCells(r.GetCity(), r.GetTier())
	if err != nil {
		return nil, err
	}
	out := &pricingv1.GetSurgeMapResponse{Version: m.Version}
	if !m.At.IsZero() {
		out.ComputedAtMs = m.At.UnixMilli()
	}
	for _, c := range slices.Sorted(maps.Keys(m.Cells)) {
		out.Cells = append(out.Cells, &pricingv1.SurgeCell{Cell: c, Multiplier: float64(m.Cells[c]) / 10})
	}
	return out, nil
}

func (s *Server) CheckPromo(ctx context.Context, r *pricingv1.CheckPromoRequest) (*pricingv1.CheckPromoResponse, error) {
	c, err := s.App.CheckPromo(ctx, r.GetRiderId(), r.GetCode(), r.GetCity())
	if err != nil {
		return nil, err
	}
	return &pricingv1.CheckPromoResponse{Terms: &pricingv1.PromoTerms{CampaignId: c.ID, Kind: c.Kind, Value: c.Value,
		CapMinor: c.CapMinor}, EndsAtMs: c.EndsAt.UnixMilli()}, nil
}

func (s *Server) ListVouchers(ctx context.Context, r *pricingv1.ListVouchersRequest) (*pricingv1.ListVouchersResponse, error) {
	vs, err := s.App.ListVouchers(ctx, r.GetRiderId())
	if err != nil {
		return nil, err
	}
	out := &pricingv1.ListVouchersResponse{}
	for _, v := range vs {
		out.Vouchers = append(out.Vouchers, &pricingv1.Voucher{VoucherId: v.ID, RefundId: v.RefundID, AmountMinor: v.Amount,
			State: v.State, ExpiresAtMs: v.ExpiresAt.UnixMilli(), TripId: v.TripID, UsedMinor: v.Used,
			CreatedAtMs: v.CreatedAt.UnixMilli()})
	}
	return out, nil
}

func (s *Server) CancelVoucher(ctx context.Context, r *pricingv1.CancelVoucherRequest) (*pricingv1.CancelVoucherResponse, error) {
	v, err := s.App.CancelVoucher(ctx, r.GetRefundId(), r.GetRiderId())
	if err != nil {
		return nil, err
	}
	return &pricingv1.CancelVoucherResponse{VoucherId: v.ID, AmountMinor: v.Amount}, nil
}

func (s *Server) GetCatalog(ctx context.Context, r *pricingv1.GetCatalogRequest) (*pricingv1.GetCatalogResponse, error) {
	var at *geo.Point
	if r.GetPoint() != nil {
		p := point(r.GetPoint())
		at = &p
	}
	c, err := s.App.GetCatalog(ctx, r.GetCity(), at)
	if err != nil {
		return nil, err
	}
	out := &pricingv1.GetCatalogResponse{City: c.City, DefaultTier: c.Catalog.Default, CatalogVersion: c.Version}
	for _, t := range c.Catalog.Types {
		out.Types = append(out.Types, &pricingv1.ServiceTypeDisplay{Tier: t.ID, Name: t.Names.In(r.GetLanguage()),
			Family: t.Family, Promise: t.Promise.In(r.GetLanguage()), Seats: int32(t.Seats), LeadPictureKey: t.Lead,
			PicturedKeys: t.Pictured, PicturedNames: t.PicturedNames})
	}
	return out, nil
}

func (s *Server) GetServiceTypeRegistry(context.Context, *pricingv1.GetServiceTypeRegistryRequest) (*pricingv1.GetServiceTypeRegistryResponse, error) {
	return svctypes.ToProto(s.App.ServiceTypes()), nil
}
