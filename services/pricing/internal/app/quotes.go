package app

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/pricing/internal/domain"
	"github.com/h2a26/go/services/pricing/internal/geo"
)

// Quote reasons (TSD §2).
const (
	ReasonNoRoute            = "NO_ROUTE"
	ReasonOutOfServiceArea   = "OUT_OF_SERVICE_AREA"
	ReasonTierNotOffered     = "TIER_NOT_OFFERED"
	ReasonRestrictedPickup   = "RESTRICTED_PICKUP"
	ReasonQuoteExpired       = "QUOTE_EXPIRED"
	ReasonQuoteInvalid       = "QUOTE_INVALID"
	ReasonQuoteRiderMismatch = "QUOTE_RIDER_MISMATCH"
)

// QuoteRequest is CreateQuotes' input.
type QuoteRequest struct {
	RiderID, SessionID string
	Pickup, Dropoff    geo.Point
	PickupPointID      string
	Tiers              []string
	PromoCode          string
}

// Offer is one tier's quote, decoded and signed.
type Offer struct {
	Quote  *pricingv1.Quote
	Signed []byte // a serialised SignedQuote
}

// SupplyPerTier is how many nearby drivers per tier the pickup ETA looks at.
const SupplyPerTier = 5

// CreateQuotes quotes every requested tier from one route and one supply lookup
// (TSD §5.1). A promo code that does not apply is reported, not fatal: the offers are
// quoted without it.
func (s *Service) CreateQuotes(ctx context.Context, q QuoteRequest) ([]Offer, string, error) {
	// One parameter version for every quote of the request, the one they record.
	p := s.params()
	t0 := time.Now()
	defer func() { s.m.quoteLatency.Record(ctx, time.Since(t0).Seconds()) }()
	if q.RiderID == "" || !q.Pickup.Valid() || !q.Dropoff.Valid() {
		return nil, "", apperr.New(apperr.Invalid, "", "rider_id, pickup and dropoff are required")
	}
	now := s.now()

	zctx, cancel := context.WithTimeout(ctx, s.Budgets.Zones)
	zones, err := s.Maps.LookupZones(zctx, q.Pickup, q.Dropoff)
	cancel()
	if err != nil {
		return nil, "", apperr.Wrap(apperr.Unavailable, "", err)
	}
	if !zones.InServiceArea {
		return nil, "", apperr.New(apperr.FailedPrecondition, ReasonOutOfServiceArea, "pickup or dropoff is outside the service area")
	}
	city, ok := p.City(zones.City)
	if !ok {
		return nil, "", apperr.New(apperr.FailedPrecondition, ReasonOutOfServiceArea, "no fares for city "+zones.City)
	}
	offered, ok := s.catalog().Offered(zones.City, city, s.ServiceTypes()) // SVC-FR-01: catalog order
	if !ok {
		return nil, "", apperr.New(apperr.FailedPrecondition, ReasonOutOfServiceArea, "no service types for city "+zones.City)
	}
	var tiers []string
	for _, t := range offered.Types {
		if len(q.Tiers) == 0 || slices.Contains(q.Tiers, t.ID) {
			tiers = append(tiers, t.ID)
		}
	}
	if len(q.Tiers) > 0 && len(tiers) != len(slices.Compact(slices.Sorted(slices.Values(q.Tiers)))) {
		return nil, "", apperr.New(apperr.Invalid, ReasonTierNotOffered, "service type not offered in "+zones.City)
	}

	// In parallel: route, supply + matrix, promo eligibility.
	var (
		wg          sync.WaitGroup
		route       Route
		routeErr    error
		etas        map[string]int
		etaErr      error
		promo       *domain.Campaign
		promoReason string
		voucher     *domain.Voucher
		carried     []domain.Carried
	)
	wg.Go(func() {
		ctx, cancel := context.WithTimeout(ctx, s.Budgets.Route)
		defer cancel()
		route, routeErr = s.Maps.Route(ctx, q.Pickup, q.Dropoff)
	})
	wg.Go(func() {
		ctx, cancel := context.WithTimeout(ctx, s.Budgets.Supply)
		defer cancel()
		etas, etaErr = s.pickupETAs(ctx, q.Pickup, tiers)
	})
	wg.Go(func() {
		ctx, cancel := context.WithTimeout(ctx, s.Budgets.Promo)
		defer cancel()
		voucher = s.voucherFor(ctx, q.RiderID, now)
		carried = s.carriedFor(ctx, q.RiderID)
	})
	if q.PromoCode != "" {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, s.Budgets.Promo)
			defer cancel()
			promo, promoReason = s.promoFor(ctx, q.RiderID, q.PromoCode, zones.City, now)
		})
	}
	wg.Wait()
	if routeErr != nil {
		if apperr.KindOf(routeErr) == apperr.NotFound {
			return nil, "", apperr.New(apperr.FailedPrecondition, ReasonNoRoute, "no route between pickup and dropoff")
		}
		return nil, "", apperr.Wrap(apperr.Unavailable, "", routeErr)
	}
	if etaErr != nil {
		// Location or the matrix is down: quote anyway, without a pickup ETA.
		s.m.etaFallback.Add(ctx, 1)
		slog.WarnContext(ctx, "pickup eta unavailable", obs.Err(etaErr))
	}

	tolls, err := s.tollCharges(ctx, route.Tolls, now)
	if err != nil {
		return nil, "", err
	}
	var tollSum int64
	for _, t := range tolls {
		tollSum += t.AmountMinor
	}
	var surcharges int64
	for _, z := range slices.Compact(slices.Sorted(slices.Values(zones.ZoneIDs))) {
		surcharges += city.Surcharges[z]
	}
	cell := geo.Cell(q.Pickup, geo.ResSurge)
	ranged := route.Degraded || route.Confidence < p.RangeConfidence

	offers := make([]Offer, 0, len(tiers))
	stored := map[string][]byte{}
	for _, tier := range tiers {
		rule, ok := p.Rule(zones.City, tier)
		if !ok {
			continue
		}
		x10, surgeVer := s.surgeAt(zones.City, tier, cell, now)
		var terms *domain.Promo
		if promo != nil && promo.AppliesTo(tier) {
			t := promo.Terms()
			terms = &t
		}
		in := domain.QuoteInput{Rule: rule, DistanceM: route.DistanceM, DurationS: route.DurationS,
			DurationP90S: route.DurationP90S, Range: ranged, SurgeX10: x10, Tolls: tollSum, Surcharges: surcharges, Promo: terms,
			Carried: domain.CarriedTotal(carried)}
		if voucher != nil {
			in.Voucher = voucher.Amount
		}
		u := domain.Quote(in)
		id, err := uuid.NewV7()
		if err != nil {
			return nil, "", err
		}
		pq := &pricingv1.Quote{
			QuoteId: id.String(), Kid: s.Signer.Kid(), RiderId: q.RiderID, City: zones.City, Tier: tier,
			Pickup: latLng(q.Pickup), Dropoff: latLng(q.Dropoff), PickupPointId: q.PickupPointID,
			Route: &pricingv1.RouteSummary{DistanceM: int32(route.DistanceM), DurationS: int32(route.DurationS),
				DurationP90S: int32(route.DurationP90S), EtaConfidence: route.Confidence, Degraded: route.Degraded,
				Polyline: route.Polyline, Tolls: tolls},
			Fare:       fareLines(u.Lines),
			TotalMinor: u.Total(), TotalLowMinor: u.Low.Total(), TotalHighMinor: u.Total(), IsRange: u.IsRange,
			SurgeMultiplier: float64(x10) / 10, SurgeVersion: surgeVer, ParamsVersion: p.Version,
			TileVersion: route.TileVersion, SpeedVersion: route.SpeedVersion, EtaModelVersion: route.ETAModelVersion,
			CreatedAtMs: now.UnixMilli(), ExpiresAtMs: now.Add(p.QuoteTTL).UnixMilli(),
			DispatchRegionId: zones.RegionID, EstDriverNetMinor: u.DriverEstimate(rule), PickupZoneIds: zones.PickupZoneIDs,
		}
		if terms != nil {
			pq.PromoCampaignId, pq.PromoDiscountMinor = terms.CampaignID, u.Lines.Promo
			pq.Promo = &pricingv1.PromoTerms{CampaignId: terms.CampaignID, Kind: terms.Kind, Value: terms.Value, CapMinor: terms.CapMinor}
		}
		if len(carried) > 0 {
			pq.Carried, pq.CarriedMinor = carriedItems(carried), u.Lines.Carried
		}
		if u.Lines.Voucher > 0 {
			pq.VoucherId, pq.VoucherMinor, pq.VoucherRefundId = voucher.ID, u.Lines.Voucher, voucher.RefundID
		}
		if etaErr == nil {
			eta, ok := etas[tier]
			pq.PickupEtaS, pq.NoSupply = int32(eta), !ok
		}
		signed, err := s.sign(pq)
		if err != nil {
			return nil, "", err
		}
		stored[pq.QuoteId] = signed
		offers = append(offers, Offer{Quote: pq, Signed: signed})
		s.m.quotes.Add(ctx, 1, kvs(attribute.String("tier", tier), attribute.Bool("range", u.IsRange)))
	}

	// The stored copy is what ClaimQuote prefers; without it, the signed bytes the BFF
	// passes on still verify, so a failed write costs nothing but a retry.
	ttl := p.QuoteTTL + time.Minute
	if err := s.Quotes.PutQuotes(ctx, stored, ttl); err != nil {
		if err = s.Quotes.PutQuotes(ctx, stored, ttl); err != nil {
			slog.WarnContext(ctx, "quotes not stored", obs.Err(err))
		}
	}
	if err := s.Quotes.CountQuoting(ctx, cell, q.RiderID, now); err != nil {
		slog.WarnContext(ctx, "quote demand not counted", obs.Err(err))
	}
	if q.PromoCode != "" && promo == nil && promoReason == "" {
		promoReason = domain.ReasonPromoInvalid
	}
	return offers, promoReason, nil
}

// pickupETAs is location.NearbySupply then maps.Matrix: per tier, the fastest of its
// nearest drivers. A tier with no driver nearby is absent.
func (s *Service) pickupETAs(ctx context.Context, pickup geo.Point, tiers []string) (map[string]int, error) {
	near, err := s.Supply.NearbySupply(ctx, pickup, tiers, SupplyPerTier)
	if err != nil {
		return nil, err
	}
	var from []geo.Point
	idx := map[geo.Point]int{}
	for _, ps := range near {
		for _, p := range ps {
			if _, ok := idx[p]; !ok {
				idx[p] = len(from)
				from = append(from, p)
			}
		}
	}
	out := map[string]int{}
	if len(from) == 0 {
		return out, nil
	}
	secs, err := s.Maps.Matrix(ctx, from, pickup)
	if err != nil {
		return nil, err
	}
	for tier, ps := range near {
		for _, p := range ps {
			if secs[idx[p]] < 0 { // no road from this driver
				continue
			}
			if e, ok := out[tier]; !ok || secs[idx[p]] < e {
				out[tier] = secs[idx[p]]
			}
		}
	}
	return out, nil
}

// promoFor returns the campaign behind a code if the rider may use it now, else the reason.
func (s *Service) promoFor(ctx context.Context, riderID, code, city string, now time.Time) (*domain.Campaign, string) {
	c, ok, err := s.campaign(ctx, code)
	if err != nil {
		slog.WarnContext(ctx, "promo lookup failed", obs.Err(err))
		return nil, domain.ReasonPromoInvalid
	}
	if s.PromoBlocks != nil && ok {
		blocked, err := s.PromoBlocks.PromoBlocked(ctx, riderID)
		if err != nil {
			slog.WarnContext(ctx, "promo block lookup failed", obs.Err(err))
			return nil, domain.ReasonPromoInvalid
		}
		if blocked {
			return nil, domain.ReasonPromoNotEligible
		}
	}
	if !ok {
		return nil, domain.ReasonPromoInvalid
	}
	uses, err := s.Promos.Uses(ctx, c.ID, riderID)
	if err != nil {
		slog.WarnContext(ctx, "promo uses lookup failed", obs.Err(err))
		return nil, domain.ReasonPromoInvalid
	}
	if r := c.Check(city, uses, now); r != "" {
		return nil, r
	}
	return &c, ""
}

func (s *Service) tollCharges(ctx context.Context, plazas []TollPlaza, at time.Time) ([]*pricingv1.TollCharge, error) {
	var out []*pricingv1.TollCharge
	for _, p := range plazas {
		amt, ok, err := s.Tolls.Rate(ctx, p.Entry, p.Exit, at)
		if err != nil {
			return nil, apperr.Wrap(apperr.Unavailable, "", err)
		}
		if !ok {
			slog.WarnContext(ctx, "no toll rate", "entry", p.Entry, "exit", p.Exit)
			continue
		}
		out = append(out, &pricingv1.TollCharge{EntryPlazaId: p.Entry, ExitPlazaId: p.Exit, AmountMinor: amt})
	}
	return out, nil
}

// sign serialises the quote deterministically and signs those bytes.
func (s *Service) sign(q *pricingv1.Quote) ([]byte, error) {
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(q)
	if err != nil {
		return nil, err
	}
	return proto.Marshal(&pricingv1.SignedQuote{Quote: b, Signature: s.Signer.Sign(b)})
}

// errBadQuote marks a signed quote that does not decode or verify.
var errBadQuote = apperr.New(apperr.FailedPrecondition, ReasonQuoteInvalid, "quote does not verify")

// verify checks a SignedQuote's signature and returns the quote.
func (s *Service) verify(ctx context.Context, signed []byte) (*pricingv1.Quote, error) {
	var sq pricingv1.SignedQuote
	if err := proto.Unmarshal(signed, &sq); err != nil || len(sq.GetQuote()) == 0 {
		return nil, errBadQuote
	}
	var q pricingv1.Quote
	if err := proto.Unmarshal(sq.GetQuote(), &q); err != nil {
		return nil, errBadQuote
	}
	pub, ok, err := s.Keys.PublicKey(ctx, q.GetKid())
	if err != nil {
		return nil, apperr.Wrap(apperr.Unavailable, "", err)
	}
	if !ok || !verifySig(pub, sq.GetQuote(), sq.GetSignature()) {
		return nil, errBadQuote
	}
	return &q, nil
}

func latLng(p geo.Point) *commonv1.LatLng { return &commonv1.LatLng{LatE7: p.LatE7, LngE7: p.LngE7} }

func fareLines(l domain.Lines) *pricingv1.FareLines {
	return &pricingv1.FareLines{BaseMinor: l.Base, DistanceMinor: l.Distance, TimeMinor: l.Time,
		MinimumAdjustmentMinor: l.MinimumAdj, SurgeMinor: l.Surge, BookingFeeMinor: l.BookingFee, TollsMinor: l.Tolls,
		SurchargesMinor: l.Surcharges, WaitingMinor: l.Waiting, PromoMinor: l.Promo, RoundingMinor: l.Rounding,
		CarriedMinor: l.Carried, VoucherMinor: l.Voucher}
}
