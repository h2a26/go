// Package api implements the rider app's API (BFF TSD §2.1) over the domain services. The
// rider is always the token's subject: no handler takes a user ID from the client.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/gen/openapi/riderapi"
	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/bffkit"
	"github.com/h2a26/go/internal/bffkit/sos"
	"github.com/h2a26/go/internal/obs"
)

// Domain is rider-bff's error domain.
const Domain = "rider-bff.rh"

// Clients are the domain services rider-bff calls.
type Clients struct {
	Identity identityv1.IdentityServiceClient
	Trip     tripv1.TripServiceClient
	Pricing  pricingv1.PricingServiceClient
	Location locationv1.LocationServiceClient
	Supply   supplyv1.DriverSupplyServiceClient
	Payments paymentsv1.PaymentsServiceClient
	Safety   safetyv1.SafetyServiceClient
	Maps     mapsv1.MapsServiceClient
	// SOS raises an SOS with its fallback (trust-safety TSD §6).
	SOS sos.Raiser
}

// API implements riderapi.StrictServerInterface.
type API struct {
	Clients
	Attest bffkit.Attestor
	Now    func() time.Time

	mu     sync.Mutex
	nearby map[string]nearbyEntry
}

var _ riderapi.StrictServerInterface = (*API)(nil)

// New returns the API.
func New(c Clients, att bffkit.Attestor) *API {
	return &API{Clients: c, Attest: att, Now: time.Now, nearby: map[string]nearbyEntry{}}
}

func who(ctx context.Context) *bffkit.Principal { return bffkit.PrincipalFrom(ctx) }

// notFound is trip's own answer for a trip that is not there, so the app sees one type.
func notFound() error {
	return bffkit.NewProblem("trip.rh", http.StatusNotFound, "TRIP_NOT_FOUND", "trip not found")
}

// --- sign-in -------------------------------------------------------------------------------

func (a *API) StartOtp(ctx context.Context, r riderapi.StartOtpRequestObject) (riderapi.StartOtpResponseObject, error) {
	b := r.Body
	res, err := a.Identity.StartOtp(ctx, &identityv1.StartOtpRequest{Phone: b.Phone, Role: "RIDER", DeviceId: b.DeviceId,
		Attestation: a.verdict(ctx, b.Attestation), ChannelPref: strings.ToUpper(str((*string)(b.Channel))), Lang: str((*string)(b.Lang))})
	if err != nil {
		return nil, err
	}
	return riderapi.StartOtp200JSONResponse{ChallengeId: res.GetChallengeId(), Channel: res.GetChannel(),
		ExpiresAtMs: res.GetExpiresAtMs(), ResendAfterMs: res.GetResendAfterMs()}, nil
}

func (a *API) VerifyOtp(ctx context.Context, r riderapi.VerifyOtpRequestObject) (riderapi.VerifyOtpResponseObject, error) {
	b := r.Body
	res, err := a.Identity.VerifyOtp(ctx, &identityv1.VerifyOtpRequest{ChallengeId: b.ChallengeId, Code: b.Code, DeviceId: b.DeviceId,
		Device: &identityv1.DeviceInfo{Platform: string(b.Device.Platform), Model: str(b.Device.Model), AppVersion: str(b.Device.AppVersion)}})
	if err != nil {
		return nil, err
	}
	return riderapi.VerifyOtp200JSONResponse(session(res.GetSession())), nil
}

func (a *API) RefreshSession(ctx context.Context, r riderapi.RefreshSessionRequestObject) (riderapi.RefreshSessionResponseObject, error) {
	b := r.Body
	req := &identityv1.RefreshRequest{RefreshToken: b.RefreshToken, DeviceId: b.DeviceId, RequestId: bffkit.RequestID(ctx)}
	if b.Attestation != nil { // a fresh one only when the app has it (drivers at least every 20 h)
		req.Attestation = a.verdict(ctx, b.Attestation)
	}
	res, err := a.Identity.Refresh(ctx, req)
	if err != nil {
		return nil, err
	}
	return riderapi.RefreshSession200JSONResponse(session(res.GetSession())), nil
}

func (a *API) Logout(ctx context.Context, _ riderapi.LogoutRequestObject) (riderapi.LogoutResponseObject, error) {
	if _, err := a.Identity.Logout(ctx, &identityv1.LogoutRequest{SessionId: who(ctx).SID}); err != nil {
		return nil, err
	}
	return riderapi.Logout204Response{}, nil
}

// verdict checks the app's platform attestation; none at all is UNKNOWN.
func (a *API) verdict(ctx context.Context, token *string) string {
	if token == nil || *token == "" || a.Attest == nil {
		return "UNKNOWN"
	}
	return a.Attest.Verdict(ctx, "", *token)
}

func session(s *identityv1.Session) riderapi.Session {
	n := s.GetNewUser()
	return riderapi.Session{UserId: s.GetUserId(), SessionId: s.GetSessionId(), AccessToken: s.GetAccessToken(),
		AccessExpiresAtMs: s.GetAccessExpiresAtMs(), RefreshToken: s.GetRefreshToken(),
		RefreshExpiresAtMs: s.GetRefreshExpiresAtMs(), NewUser: &n}
}

// --- map ---------------------------------------------------------------------------------

// nearbyTTL keeps one viewport per cell and tier in the pod: the map polls every few seconds
// from every rider looking at the same streets (BFF TSD §2.1).
const nearbyTTL = time.Second

type nearbyEntry struct {
	at time.Time
	v  riderapi.NearbyVehicles
}

func (a *API) GetNearbyVehicles(ctx context.Context, r riderapi.GetNearbyVehiclesRequestObject) (riderapi.GetNearbyVehiclesResponseObject, error) {
	key := r.Params.Cell + ":" + r.Params.Tier
	now := a.Now()
	a.mu.Lock()
	e, ok := a.nearby[key]
	a.mu.Unlock()
	if !ok || now.Sub(e.at) > nearbyTTL {
		res, err := a.Location.GetViewport(ctx, &locationv1.GetViewportRequest{H3Res8: r.Params.Cell, Tier: r.Params.Tier})
		if err != nil {
			return nil, err
		}
		v := res.GetViewport()
		e = nearbyEntry{at: now, v: riderapi.NearbyVehicles{BuiltAtMs: v.GetBuiltAtMs()}}
		e.v.Vehicles = make([]struct {
			HeadingDeg int             `json:"heading_deg"`
			Position   riderapi.LatLng `json:"position"`
		}, 0, len(v.GetVehicles()))
		for _, m := range v.GetVehicles() {
			e.v.Vehicles = append(e.v.Vehicles, struct {
				HeadingDeg int             `json:"heading_deg"`
				Position   riderapi.LatLng `json:"position"`
			}{HeadingDeg: int(m.GetHeadingDeg()), Position: latLng(m.GetPosition())})
		}
		a.mu.Lock()
		if len(a.nearby) > 10_000 { // bounded: drop everything rather than track ages
			clear(a.nearby)
		}
		a.nearby[key] = e
		a.mu.Unlock()
	}
	cc := "public, max-age=3"
	return riderapi.GetNearbyVehicles200JSONResponse{Body: e.v, Headers: riderapi.GetNearbyVehicles200ResponseHeaders{CacheControl: &cc}}, nil
}

// --- quotes and booking ------------------------------------------------------------------

func (a *API) CreateQuotes(ctx context.Context, r riderapi.CreateQuotesRequestObject) (riderapi.CreateQuotesResponseObject, error) {
	b := r.Body
	req := &pricingv1.CreateQuotesRequest{RiderId: who(ctx).UserID, SessionId: str(b.SessionId),
		Pickup: bffkit.LatLng(b.Pickup.Lat, b.Pickup.Lng), Dropoff: bffkit.LatLng(b.Dropoff.Lat, b.Dropoff.Lng),
		PickupPointId: str(b.PickupPointId), PromoCode: str(b.PromoCode)}
	if b.Tiers != nil {
		req.Tiers = *b.Tiers
	}
	res, err := a.Pricing.CreateQuotes(ctx, req)
	if err != nil {
		return nil, err
	}
	out := riderapi.CreateQuotes200JSONResponse{Offers: make([]riderapi.QuoteOffer, 0, len(res.GetOffers()))}
	if why := res.GetPromoRejectedReason(); why != "" {
		out.PromoRejectedReason = &why
	}
	for _, o := range res.GetOffers() {
		q := o.GetQuote()
		// Pricing routes once for all tiers. A degraded route is a straight line: not a road to draw.
		if rt := q.GetRoute(); out.RoutePolyline == nil && !rt.GetDegraded() {
			out.RoutePolyline = opt(rt.GetPolyline())
		}
		v := riderapi.QuoteOffer{QuoteId: q.GetQuoteId(), Tier: q.GetTier(), TotalMinor: q.GetTotalMinor(),
			IsRange: q.GetIsRange(), SurgeMultiplier: q.GetSurgeMultiplier(), ExpiresAtMs: q.GetExpiresAtMs(),
			SignedQuote: o.GetSignedQuote()}
		if q.GetIsRange() {
			lo, hi := q.GetTotalLowMinor(), q.GetTotalHighMinor()
			v.TotalLowMinor, v.TotalHighMinor = &lo, &hi
		}
		if d := q.GetPromoDiscountMinor(); d > 0 {
			v.PromoDiscountMinor = &d
		}
		if d := q.GetVoucherMinor(); d > 0 {
			v.VoucherMinor = &d
		}
		if d := q.GetCarriedMinor(); d > 0 {
			v.CarriedMinor = &d
		}
		if q.GetNoSupply() {
			t := true
			v.NoSupply = &t
		}
		if eta := int(q.GetPickupEtaS()); eta > 0 {
			v.PickupEtaS = &eta
		}
		if rt := q.GetRoute(); rt != nil {
			dist, dur := int(rt.GetDistanceM()), int(rt.GetDurationS())
			v.DistanceM, v.DurationS = &dist, &dur
		}
		out.Offers = append(out.Offers, v)
	}
	return out, nil
}

func (a *API) BookTrip(ctx context.Context, r riderapi.BookTripRequestObject) (riderapi.BookTripResponseObject, error) {
	b := r.Body
	if err := a.checkMethod(ctx, b.PaymentMethodId); err != nil {
		return nil, err
	}
	res, err := a.Trip.CreateTrip(ctx, &tripv1.CreateTripRequest{RequestId: bffkit.RequestID(ctx), RiderId: who(ctx).UserID,
		QuoteId: b.QuoteId, PaymentMethodId: b.PaymentMethodId, Note: str(b.Note), SignedQuote: b.SignedQuote})
	if err != nil {
		return nil, err
	}
	return riderapi.BookTrip201JSONResponse{TripId: res.GetTripId(), State: res.GetState(), Code: res.GetCode()}, nil
}

// --- trips -------------------------------------------------------------------------------

func (a *API) GetActiveTrip(ctx context.Context, _ riderapi.GetActiveTripRequestObject) (riderapi.GetActiveTripResponseObject, error) {
	res, err := a.Trip.GetActiveTrip(ctx, &tripv1.GetActiveTripRequest{UserId: who(ctx).UserID})
	if err != nil {
		return nil, err
	}
	out := riderapi.GetActiveTrip200JSONResponse{}
	// GetActiveTrip answers for a rider or a driver: only the rider's own trip is shown.
	if t := res.GetTrip(); t != nil && t.GetRiderId() == who(ctx).UserID {
		v := a.view(ctx, t)
		out.Trip = &v
	}
	return out, nil
}

// ListTrips is the rider's list of rides (trip TSD §5.11).
func (a *API) ListTrips(ctx context.Context, r riderapi.ListTripsRequestObject) (riderapi.ListTripsResponseObject, error) {
	req := &tripv1.ListRiderTripsRequest{RiderId: who(ctx).UserID}
	if r.Params.Before != nil {
		req.BeforeTripId = r.Params.Before.String()
	}
	res, err := a.Trip.ListRiderTrips(ctx, req)
	if err != nil {
		return nil, err
	}
	out := riderapi.ListTrips200JSONResponse{Trips: make([]riderapi.PastTrip, 0, len(res.GetTrips()))}
	if next, err := uuid.Parse(res.GetNextBefore()); err == nil {
		out.NextBefore = &next
	}
	some := func(sen int64) *int64 {
		if sen <= 0 {
			return nil
		}
		return &sen
	}
	for _, t := range res.GetTrips() {
		out.Trips = append(out.Trips, riderapi.PastTrip{TripId: t.GetTripId(), State: t.GetState(), PickupPlace: tripPlace(t.GetPickupPlace()),
			DropoffPlace: tripPlace(t.GetDropoffPlace()), FinalFareMinor: some(t.GetFinalFareSen()),
			CancelFeeMinor: some(t.GetCancelFeeSen()), CreatedAtMs: t.GetCreatedAtMs(), EndedAtMs: t.GetEndedAtMs()})
	}
	return out, nil
}

func (a *API) GetTrip(ctx context.Context, r riderapi.GetTripRequestObject) (riderapi.GetTripResponseObject, error) {
	t, err := a.ownTrip(ctx, r.TripId.String())
	if err != nil {
		return nil, err
	}
	return riderapi.GetTrip200JSONResponse(a.view(ctx, t)), nil
}

// GetTripRoute is the road ahead of the driver (trip TSD §5.6); trip checks that the caller is on
// the trip and answers without a route when there is none to show.
func (a *API) GetTripRoute(ctx context.Context, r riderapi.GetTripRouteRequestObject) (riderapi.GetTripRouteResponseObject, error) {
	res, err := a.Trip.GetLiveRoute(ctx, &tripv1.GetLiveRouteRequest{TripId: r.TripId.String(), UserId: who(ctx).UserID})
	if err != nil {
		return nil, err
	}
	out := riderapi.GetTripRoute200JSONResponse{}
	if l := res.GetRoute(); l != nil {
		v := riderapi.LiveRoute{Leg: l.GetLeg(), Polyline: l.GetPolyline(), DistanceM: int(l.GetDistanceM()),
			DurationS: int(l.GetDurationS()), PositionAtMs: l.GetPositionAtMs(),
			Traffic: make([]riderapi.RouteTraffic, 0, len(l.GetTraffic()))}
		for _, t := range l.GetTraffic() {
			v.Traffic = append(v.Traffic, riderapi.RouteTraffic{FromIndex: int(t.GetFromIndex()), ToIndex: int(t.GetToIndex()),
				Level: t.GetLevel(), DelayS: optInt(int(t.GetDelayS())), RoadName: opt(t.GetRoadName())})
		}
		out.Route = &v
	}
	return out, nil
}

func (a *API) PreviewCancel(ctx context.Context, r riderapi.PreviewCancelRequestObject) (riderapi.PreviewCancelResponseObject, error) {
	res, err := a.Trip.CancelPreview(ctx, &tripv1.CancelPreviewRequest{TripId: r.TripId.String(), RiderId: who(ctx).UserID})
	if err != nil {
		return nil, err
	}
	out := riderapi.PreviewCancel200JSONResponse{FeeMinor: res.GetFeeSen()}
	if u := res.GetFreeUntilMs(); u > 0 {
		out.FreeUntilMs = &u
	}
	if r := res.GetFreeReasons(); len(r) > 0 {
		out.FreeReasons = &r
	}
	return out, nil
}

func (a *API) CancelTrip(ctx context.Context, r riderapi.CancelTripRequestObject) (riderapi.CancelTripResponseObject, error) {
	res, err := a.Trip.CancelTrip(ctx, &tripv1.CancelTripRequest{TripId: r.TripId.String(), Actor: "RIDER",
		Reason: string(r.Body.Reason), UserId: who(ctx).UserID, ShownFeeSen: r.Body.ShownFeeMinor})
	if err != nil {
		return nil, err
	}
	return riderapi.CancelTrip200JSONResponse{FeeMinor: res.GetFeeSen()}, nil
}

// ownTrip reads a trip and hides other riders' trips behind TRIP_NOT_FOUND: trip does not
// check ownership on reads yet, so the BFF does.
func (a *API) ownTrip(ctx context.Context, id string) (*tripv1.Trip, error) {
	res, err := a.Trip.GetTrip(ctx, &tripv1.GetTripRequest{TripId: id})
	if err != nil {
		return nil, err
	}
	if res.GetTrip().GetRiderId() != who(ctx).UserID {
		return nil, notFound()
	}
	return res.GetTrip(), nil
}

// tripPlace is nil when the point has no name.
func tripPlace(p *tripv1.Place) *riderapi.TripPlace {
	if p.GetName() == "" {
		return nil
	}
	out := &riderapi.TripPlace{Name: p.GetName(), Street: opt(p.GetStreet()), Area: opt(p.GetArea())}
	if d := int(p.GetDistanceM()); d > 0 {
		out.DistanceM = &d
	}
	return out
}

// view composes the trip with the driver's card; the card is optional and left out when
// driver-supply cannot answer in time.
func (a *API) view(ctx context.Context, t *tripv1.Trip) riderapi.TripView {
	v := riderapi.TripView{TripId: t.GetTripId(), Code: t.GetCode(), State: t.GetState(), Tier: t.GetTier(),
		Pickup: latLng(t.GetPickup()), Dropoff: latLng(t.GetDropoff()), UpfrontFareMinor: t.GetUpfrontFareSen(),
		PaymentMethod: t.GetPaymentMethod(), CreatedAtMs: t.GetCreatedAtMs(), UpdatedAtMs: t.GetUpdatedAtMs()}
	if c := t.GetCity(); c != "" {
		v.City = &c
	}
	if f := t.GetFinalFareSen(); f > 0 {
		v.FinalFareMinor = &f
	}
	if by := t.GetCancelActor(); by != "" {
		fee := t.GetCancelFeeSen()
		v.CancelledBy, v.CancelFeeMinor = &by, &fee
	}
	if w := t.GetWaiting(); w != nil { // without the no-show time: that is the driver's to know
		v.Waiting = &riderapi.Waiting{StartedAtMs: w.GetStartedAtMs(), PaidFromMs: w.GetPaidFromMs(), PerMinuteMinor: optSen(w.GetPerMinuteSen())}
	}
	v.PickupPlace, v.DropoffPlace = tripPlace(t.GetPickupPlace()), tripPlace(t.GetDropoffPlace())
	if d := t.GetDriverId(); d != "" {
		cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		card, err := a.Supply.GetDriverCard(cctx, &supplyv1.GetDriverCardRequest{DriverId: d})
		if err != nil {
			slog.WarnContext(ctx, "driver card left out of the trip view", "trip_id", t.GetTripId(), obs.Err(err))
		} else {
			v.Driver = &riderapi.DriverCard{DisplayName: card.GetDisplayName(), Plate: card.GetPlate(),
				Make: opt(card.GetMake()), Model: opt(card.GetModel()), Colour: opt(card.GetColour()),
				ColourCode: opt(card.GetColourCode()), PictureKey: opt(card.GetPictureKey())}
		}
	}
	return v
}

func latLng(p *commonv1.LatLng) riderapi.LatLng {
	return riderapi.LatLng{Lat: bffkit.Deg(p.GetLatE7()), Lng: bffkit.Deg(p.GetLngE7())}
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func opt(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func optSen(n int64) *int64 {
	if n == 0 {
		return nil
	}
	return &n
}

func optInt(n int) *int {
	if n == 0 {
		return nil
	}
	return &n
}

// Handler mounts the API on the kit's router.
func Handler(kit *bffkit.Kit, a *API) http.Handler {
	return riderapi.HandlerWithOptions(riderapi.NewStrictHandlerWithOptions(a, nil, riderapi.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: kit.RequestErrorHandler, ResponseErrorHandlerFunc: kit.ResponseErrorHandler,
	}), riderapi.ChiServerOptions{BaseURL: bffkit.Prefix, BaseRouter: kit.Mux(), ErrorHandlerFunc: kit.RequestErrorHandler})
}
