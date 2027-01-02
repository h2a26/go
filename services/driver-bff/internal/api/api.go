// Package api implements the driver app's API (BFF TSD §2.2) over the domain services. The
// driver is always the token's subject: no handler takes a driver ID from the client.
package api

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/h2a26/go/gen/openapi/driverapi"
	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/bffkit"
	"github.com/h2a26/go/internal/bffkit/sos"
	"github.com/h2a26/go/internal/obs"
)

// Domain is driver-bff's error domain.
const Domain = "driver-bff.rh"

// Clients are the domain services driver-bff calls.
type Clients struct {
	Identity identityv1.IdentityServiceClient
	Supply   supplyv1.DriverSupplyServiceClient
	Dispatch dispatchv1.DispatchServiceClient
	Trip     tripv1.TripServiceClient
	Pricing  pricingv1.PricingServiceClient
	Ledger   ledgerv1.LedgerServiceClient
	// Payments holds the driver's payout account (payments TSD §5.14).
	Payments paymentsv1.PaymentsServiceClient
	// Maps names a point.
	Maps mapsv1.MapsServiceClient
	// SOS raises an SOS with its fallback (trust-safety TSD §6).
	SOS sos.Raiser
	// Safety takes the driver's ride-check answers (trust-safety TSD §13.6).
	Safety safetyv1.SafetyServiceClient
}

// API implements driverapi.StrictServerInterface.
type API struct {
	Clients
	Attest bffkit.Attestor
}

var _ driverapi.StrictServerInterface = (*API)(nil)

// New returns the API.
func New(c Clients, att bffkit.Attestor) *API { return &API{Clients: c, Attest: att} }

func me(ctx context.Context) *bffkit.Principal { return bffkit.PrincipalFrom(ctx) }

// Handler mounts the API on the kit's router.
func Handler(kit *bffkit.Kit, a *API) http.Handler {
	return driverapi.HandlerWithOptions(driverapi.NewStrictHandlerWithOptions(a, nil, driverapi.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: kit.RequestErrorHandler, ResponseErrorHandlerFunc: kit.ResponseErrorHandler,
	}), driverapi.ChiServerOptions{BaseURL: bffkit.Prefix, BaseRouter: kit.Mux(), ErrorHandlerFunc: kit.RequestErrorHandler})
}

// --- sign-in -------------------------------------------------------------------------------

func (a *API) StartOtp(ctx context.Context, r driverapi.StartOtpRequestObject) (driverapi.StartOtpResponseObject, error) {
	b := r.Body
	res, err := a.Identity.StartOtp(ctx, &identityv1.StartOtpRequest{Phone: b.Phone, Role: "DRIVER", DeviceId: b.DeviceId,
		Attestation: a.verdict(ctx, b.Attestation), ChannelPref: strings.ToUpper(bffkit.Val((*string)(b.Channel))), Lang: bffkit.Val((*string)(b.Lang))})
	if err != nil {
		return nil, err
	}
	return driverapi.StartOtp200JSONResponse{ChallengeId: res.GetChallengeId(), Channel: res.GetChannel(),
		ExpiresAtMs: res.GetExpiresAtMs(), ResendAfterMs: res.GetResendAfterMs()}, nil
}

func (a *API) VerifyOtp(ctx context.Context, r driverapi.VerifyOtpRequestObject) (driverapi.VerifyOtpResponseObject, error) {
	b := r.Body
	res, err := a.Identity.VerifyOtp(ctx, &identityv1.VerifyOtpRequest{ChallengeId: b.ChallengeId, Code: b.Code, DeviceId: b.DeviceId,
		Device: &identityv1.DeviceInfo{Platform: string(b.Device.Platform), Model: bffkit.Val(b.Device.Model), AppVersion: bffkit.Val(b.Device.AppVersion)}})
	if err != nil {
		return nil, err
	}
	return driverapi.VerifyOtp200JSONResponse(session(res.GetSession())), nil
}

func (a *API) RefreshSession(ctx context.Context, r driverapi.RefreshSessionRequestObject) (driverapi.RefreshSessionResponseObject, error) {
	b := r.Body
	req := &identityv1.RefreshRequest{RefreshToken: b.RefreshToken, DeviceId: b.DeviceId, RequestId: bffkit.RequestID(ctx)}
	if b.Attestation != nil { // a fresh one only when the app has it (drivers at least every 20 h)
		req.Attestation = a.verdict(ctx, b.Attestation)
	}
	res, err := a.Identity.Refresh(ctx, req)
	if err != nil {
		return nil, err
	}
	return driverapi.RefreshSession200JSONResponse(session(res.GetSession())), nil
}

func (a *API) Logout(ctx context.Context, _ driverapi.LogoutRequestObject) (driverapi.LogoutResponseObject, error) {
	if _, err := a.Identity.Logout(ctx, &identityv1.LogoutRequest{SessionId: me(ctx).SID}); err != nil {
		return nil, err
	}
	return driverapi.Logout204Response{}, nil
}

// verdict checks the app's platform attestation; none at all is UNKNOWN.
func (a *API) verdict(ctx context.Context, token *string) string {
	if token == nil || *token == "" || a.Attest == nil {
		return "UNKNOWN"
	}
	return a.Attest.Verdict(ctx, "", *token)
}

func session(s *identityv1.Session) driverapi.Session {
	n := s.GetNewUser()
	return driverapi.Session{UserId: s.GetUserId(), SessionId: s.GetSessionId(), AccessToken: s.GetAccessToken(),
		AccessExpiresAtMs: s.GetAccessExpiresAtMs(), RefreshToken: s.GetRefreshToken(),
		RefreshExpiresAtMs: s.GetRefreshExpiresAtMs(), NewUser: &n}
}

// --- account and onboarding ----------------------------------------------------------------

func (a *API) GetMe(ctx context.Context, _ driverapi.GetMeRequestObject) (driverapi.GetMeResponseObject, error) {
	res, err := a.Supply.GetDriver(ctx, &supplyv1.GetDriverRequest{DriverId: me(ctx).UserID})
	if err != nil {
		return nil, err
	}
	return driverapi.GetMe200JSONResponse(driver(res.GetDriver())), nil
}

func (a *API) PutProfile(ctx context.Context, r driverapi.PutProfileRequestObject) (driverapi.PutProfileResponseObject, error) {
	b := r.Body
	res, err := a.Supply.UpsertProfile(ctx, &supplyv1.UpsertProfileRequest{DriverId: me(ctx).UserID, DisplayName: b.DisplayName,
		City: string(b.City), LegalName: b.LegalName, IcNumber: b.IcNumber})
	if err != nil {
		return nil, err
	}
	return driverapi.PutProfile200JSONResponse(driver(res.GetDriver())), nil
}

func (a *API) ListVehicles(ctx context.Context, _ driverapi.ListVehiclesRequestObject) (driverapi.ListVehiclesResponseObject, error) {
	res, err := a.Supply.ListVehicles(ctx, &supplyv1.ListVehiclesRequest{DriverId: me(ctx).UserID})
	if err != nil {
		return nil, err
	}
	out := driverapi.ListVehicles200JSONResponse{Vehicles: make([]driverapi.Vehicle, 0, len(res.GetVehicles()))}
	for _, v := range res.GetVehicles() {
		out.Vehicles = append(out.Vehicles, vehicle(v))
	}
	return out, nil
}

func (a *API) AddVehicle(ctx context.Context, r driverapi.AddVehicleRequestObject) (driverapi.AddVehicleResponseObject, error) {
	b := r.Body
	req := &supplyv1.AddVehicleRequest{DriverId: me(ctx).UserID, Plate: b.Plate, Make: bffkit.Val(b.Make), Model: bffkit.Val(b.Model),
		Colour: bffkit.Val(b.Colour), ModelId: bffkit.Val(b.ModelId), Year: int32(b.Year)}
	if b.ColourCode != nil {
		req.ColourCode = string(*b.ColourCode)
	}
	if b.Seats != nil {
		req.Seats = int32(*b.Seats)
	}
	res, err := a.Supply.AddVehicle(ctx, req)
	if err != nil {
		return nil, err
	}
	return driverapi.AddVehicle201JSONResponse(vehicle(res.GetVehicle())), nil
}

func (a *API) SubmitDocument(ctx context.Context, r driverapi.SubmitDocumentRequestObject) (driverapi.SubmitDocumentResponseObject, error) {
	b := r.Body
	req := &supplyv1.SubmitDocumentRequest{DriverId: me(ctx).UserID, Kind: string(b.Kind), VehicleId: bffkit.Val(b.VehicleId), Number: bffkit.Val(b.Number)}
	for _, u := range b.UploadIds {
		req.UploadIds = append(req.UploadIds, id(u))
	}
	if b.ExpiresOn != nil {
		req.ExpiresOn = b.ExpiresOn.Format(time.DateOnly)
	}
	res, err := a.Supply.SubmitDocument(ctx, req)
	if err != nil {
		return nil, err
	}
	return driverapi.SubmitDocument201JSONResponse(document(res.GetDocument())), nil
}

func (a *API) SubmitForReview(ctx context.Context, _ driverapi.SubmitForReviewRequestObject) (driverapi.SubmitForReviewResponseObject, error) {
	res, err := a.Supply.SubmitForReview(ctx, &supplyv1.SubmitForReviewRequest{DriverId: me(ctx).UserID})
	if err != nil {
		return nil, err
	}
	return driverapi.SubmitForReview200JSONResponse(driver(res.GetDriver())), nil
}

func (a *API) AcceptTerms(ctx context.Context, r driverapi.AcceptTermsRequestObject) (driverapi.AcceptTermsResponseObject, error) {
	res, err := a.Supply.AcceptTerms(ctx, &supplyv1.AcceptTermsRequest{DriverId: me(ctx).UserID, Version: r.Body.Version})
	if err != nil {
		return nil, err
	}
	return driverapi.AcceptTerms200JSONResponse(driver(res.GetDriver())), nil
}

// --- liveness ------------------------------------------------------------------------------

func (a *API) StartLiveness(ctx context.Context, r driverapi.StartLivenessRequestObject) (driverapi.StartLivenessResponseObject, error) {
	p := me(ctx)
	res, err := a.Supply.StartLiveness(ctx, &supplyv1.StartLivenessRequest{DriverId: p.UserID, Purpose: string(r.Body.Purpose), DeviceId: p.DeviceID})
	if err != nil {
		return nil, err
	}
	return driverapi.StartLiveness201JSONResponse{SessionId: res.GetSessionId(), VendorSession: bffkit.Opt(res.GetVendorSession())}, nil
}

func (a *API) CompleteLiveness(ctx context.Context, r driverapi.CompleteLivenessRequestObject) (driverapi.CompleteLivenessResponseObject, error) {
	res, err := a.Supply.CompleteLiveness(ctx, &supplyv1.CompleteLivenessRequest{SessionId: r.SessionId})
	if err != nil {
		return nil, err
	}
	return driverapi.CompleteLiveness200JSONResponse{Result: res.GetResult()}, nil
}

// --- availability --------------------------------------------------------------------------

func (a *API) GoOnline(ctx context.Context, r driverapi.GoOnlineRequestObject) (driverapi.GoOnlineResponseObject, error) {
	p := me(ctx)
	res, err := a.Supply.GoOnline(ctx, &supplyv1.GoOnlineRequest{RequestId: bffkit.RequestID(ctx), DriverId: p.UserID,
		VehicleId: r.Body.VehicleId, DeviceId: p.DeviceID})
	if err != nil {
		return nil, err
	}
	return driverapi.GoOnline200JSONResponse{Status: res.GetStatus(), LivenessPurpose: bffkit.Opt(res.GetLivenessPurpose()),
		SessionId: bffkit.Opt(res.GetSessionId())}, nil
}

func (a *API) GoOffline(ctx context.Context, _ driverapi.GoOfflineRequestObject) (driverapi.GoOfflineResponseObject, error) {
	res, err := a.Supply.GoOffline(ctx, &supplyv1.GoOfflineRequest{DriverId: me(ctx).UserID})
	if err != nil {
		return nil, err
	}
	return driverapi.GoOffline200JSONResponse{Status: res.GetStatus()}, nil
}

func (a *API) PutPreferences(ctx context.Context, r driverapi.PutPreferencesRequestObject) (driverapi.PutPreferencesResponseObject, error) {
	if _, err := a.Supply.SetPreferences(ctx, &supplyv1.SetPreferencesRequest{DriverId: me(ctx).UserID, AcceptCash: r.Body.AcceptCash}); err != nil {
		return nil, err
	}
	return driverapi.PutPreferences204Response{}, nil
}

// --- offers --------------------------------------------------------------------------------

func (a *API) GetActiveOffer(ctx context.Context, _ driverapi.GetActiveOfferRequestObject) (driverapi.GetActiveOfferResponseObject, error) {
	res, err := a.Dispatch.GetActiveOffer(ctx, &dispatchv1.GetActiveOfferRequest{DriverId: me(ctx).UserID})
	if err != nil {
		return nil, err
	}
	out := driverapi.GetActiveOffer200JSONResponse{}
	if o := res.GetOffer(); o != nil && o.GetOfferId() != "" {
		rem, st := res.GetRemainingMs(), res.GetState()
		out.RemainingMs, out.State = &rem, &st
		v := driverapi.Offer{OfferId: o.GetOfferId(), TripId: o.GetTripId(), Tier: o.GetTier(),
			CountdownS: int(o.GetCountdownS()), HardCapAtMs: o.GetHardCapAtMs(), EstEarningsMinor: o.GetEstEarningsSen()}
		if o.GetPickupLatE7() != 0 || o.GetPickupLngE7() != 0 {
			v.PickupArea = &driverapi.LatLng{Lat: bffkit.Deg(o.GetPickupLatE7()), Lng: bffkit.Deg(o.GetPickupLngE7())}
		}
		if o.GetDropoffAreaLatE7() != 0 || o.GetDropoffAreaLngE7() != 0 {
			v.DropoffArea = &driverapi.LatLng{Lat: bffkit.Deg(o.GetDropoffAreaLatE7()), Lng: bffkit.Deg(o.GetDropoffAreaLngE7())}
		}
		v.PickupAreaName, v.DropoffAreaName = bffkit.Opt(o.GetPickupAreaName()), bffkit.Opt(o.GetDropoffAreaName())
		cash, surge := o.GetPaymentIsCash(), o.GetSurgeMultiplier()
		v.PaymentIsCash, v.SurgeMultiplier = &cash, &surge
		v.PickupEtaS = bffkit.Opt(int(o.GetPickupEtaS()))
		v.TripDistanceM = bffkit.Opt(int(o.GetTripDistanceM()))
		v.TripDurationS = bffkit.Opt(int(o.GetTripDurationS()))
		out.Offer = &v
	}
	return out, nil
}

func (a *API) AcceptOffer(ctx context.Context, r driverapi.AcceptOfferRequestObject) (driverapi.AcceptOfferResponseObject, error) {
	res, err := a.Dispatch.AcceptOffer(ctx, &dispatchv1.AcceptOfferRequest{OfferId: r.OfferId.String(), DriverId: me(ctx).UserID,
		RequestId: bffkit.RequestID(ctx)})
	if err != nil {
		return nil, err
	}
	return driverapi.AcceptOffer200JSONResponse{TripId: res.GetTripId()}, nil
}

func (a *API) DeclineOffer(ctx context.Context, r driverapi.DeclineOfferRequestObject) (driverapi.DeclineOfferResponseObject, error) {
	reason := ""
	if r.Body != nil && r.Body.Reason != nil {
		reason = string(*r.Body.Reason)
	}
	if _, err := a.Dispatch.DeclineOffer(ctx, &dispatchv1.DeclineOfferRequest{OfferId: r.OfferId.String(), DriverId: me(ctx).UserID,
		Reason: reason}); err != nil {
		return nil, err
	}
	return driverapi.DeclineOffer204Response{}, nil
}

// --- trips ---------------------------------------------------------------------------------

func (a *API) GetActiveTrip(ctx context.Context, _ driverapi.GetActiveTripRequestObject) (driverapi.GetActiveTripResponseObject, error) {
	res, err := a.Trip.GetActiveTrip(ctx, &tripv1.GetActiveTripRequest{UserId: me(ctx).UserID})
	if err != nil {
		return nil, err
	}
	out := driverapi.GetActiveTrip200JSONResponse{}
	if t := res.GetTrip(); t != nil && t.GetDriverId() == me(ctx).UserID {
		v := driverapi.TripView{TripId: t.GetTripId(), Code: t.GetCode(), State: t.GetState(), Tier: t.GetTier(),
			Pickup: latLng(t.GetPickup()), Dropoff: latLng(t.GetDropoff()), UpfrontFareMinor: t.GetUpfrontFareSen(),
			PaymentMethod: t.GetPaymentMethod(), City: bffkit.Opt(t.GetCity())}
		if u := t.GetUpdatedAtMs(); u > 0 {
			v.UpdatedAtMs = &u
		}
		if f := t.GetFinalFareSen(); f > 0 {
			v.FinalFareMinor = &f
		}
		if w := t.GetWaiting(); w != nil {
			v.Waiting = &driverapi.Waiting{StartedAtMs: w.GetStartedAtMs(), PaidFromMs: w.GetPaidFromMs(), NoShowFromMs: w.GetNoShowFromMs()}
			if p := w.GetPerMinuteSen(); p > 0 {
				v.Waiting.PerMinuteMinor = &p
			}
		}
		v.PickupPlace, v.DropoffPlace = tripPlace(t.GetPickupPlace()), tripPlace(t.GetDropoffPlace())
		v.RiderName, v.Note = bffkit.Opt(a.riderName(ctx, t)), bffkit.Opt(t.GetNote())
		out.Trip = &v
	}
	return out, nil
}

// riderName is what to call the rider of the caller's own trip (identity TSD §5.9). Without an answer the
// trip goes out without it: the app then shows the trip's code.
func (a *API) riderName(ctx context.Context, t *tripv1.Trip) string {
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	res, err := a.Identity.GetRiderName(ctx, &identityv1.GetRiderNameRequest{RiderId: t.GetRiderId()})
	if err != nil {
		slog.WarnContext(ctx, "rider name left out of the trip", "trip_id", t.GetTripId(), obs.Err(err))
	}
	return res.GetName()
}

// tripPlace is nil when the point has no name.
func tripPlace(p *tripv1.Place) *driverapi.TripPlace {
	if p.GetName() == "" {
		return nil
	}
	return &driverapi.TripPlace{Name: p.GetName(), Street: bffkit.Opt(p.GetStreet()), Area: bffkit.Opt(p.GetArea()), DistanceM: bffkit.Opt(int(p.GetDistanceM()))}
}

// GetPlaceAt names where the driver's car is, for a call to 999 (trip TSD §5.9).
func (a *API) GetPlaceAt(ctx context.Context, r driverapi.GetPlaceAtRequestObject) (driverapi.GetPlaceAtResponseObject, error) {
	res, err := a.Maps.ReverseGeocode(ctx, &mapsv1.ReverseGeocodeRequest{Point: bffkit.LatLng(r.Body.Point.Lat, r.Body.Point.Lng), Lang: "en"})
	if err != nil {
		return nil, err
	}
	out := driverapi.GetPlaceAt200JSONResponse{}
	if p := res.GetPlace(); p.GetName() != "" {
		out.Place = &driverapi.NearestPlace{Name: p.GetName(), Address: p.GetAddress(), Category: p.GetCategory(), DistanceM: bffkit.Opt(int(p.GetDistanceM()))}
	}
	return out, nil
}

// GetTripRoute is the road ahead of the driver (trip TSD §5.6); trip checks that the caller is on
// the trip and answers without a route when there is none to show.
func (a *API) GetTripRoute(ctx context.Context, r driverapi.GetTripRouteRequestObject) (driverapi.GetTripRouteResponseObject, error) {
	res, err := a.Trip.GetLiveRoute(ctx, &tripv1.GetLiveRouteRequest{TripId: r.TripId.String(), UserId: me(ctx).UserID})
	if err != nil {
		return nil, err
	}
	return driverapi.GetTripRoute200JSONResponse{Route: liveRoute(res.GetRoute())}, nil
}

func liveRoute(l *tripv1.LiveRoute) *driverapi.LiveRoute {
	if l == nil {
		return nil
	}
	v := driverapi.LiveRoute{Leg: l.GetLeg(), Polyline: l.GetPolyline(), DistanceM: int(l.GetDistanceM()),
		DurationS: int(l.GetDurationS()), PositionAtMs: l.GetPositionAtMs(),
		Traffic: make([]driverapi.RouteTraffic, 0, len(l.GetTraffic()))}
	for _, t := range l.GetTraffic() {
		v.Traffic = append(v.Traffic, driverapi.RouteTraffic{FromIndex: int(t.GetFromIndex()), ToIndex: int(t.GetToIndex()),
			Level: t.GetLevel(), DelayS: bffkit.Opt(int(t.GetDelayS())), RoadName: bffkit.Opt(t.GetRoadName())})
	}
	return &v
}

// NavigateTrip is the road ahead with its turns, from the phone's own position (trip TSD §5.7).
// The position is personal data: never logged, and not in the URL.
func (a *API) NavigateTrip(ctx context.Context, r driverapi.NavigateTripRequestObject) (driverapi.NavigateTripResponseObject, error) {
	b := r.Body
	req := &tripv1.GetNavigationRequest{TripId: r.TripId.String(), DriverId: me(ctx).UserID,
		Position:  &commonv1.LatLng{LatE7: bffkit.E7(b.Position.Lat), LngE7: bffkit.E7(b.Position.Lng)},
		AccuracyM: rounded(b.AccuracyM, 1), SpeedDmps: rounded(b.SpeedMps, 10)}
	if b.HeadingDeg != nil {
		h := rounded(b.HeadingDeg, 1)
		req.HeadingDeg = &h
	}
	res, err := a.Trip.GetNavigation(ctx, req)
	if err != nil {
		return nil, err
	}
	out := driverapi.NavigateTrip200JSONResponse{Route: liveRoute(res.GetRoute())}
	if out.Route == nil {
		return out, nil
	}
	turns := make([]driverapi.Turn, 0, len(res.GetTurns()))
	for _, t := range res.GetTurns() {
		v := driverapi.Turn{AtIndex: int(t.GetAtIndex()), EndIndex: int(t.GetEndIndex()), Kind: t.GetKind(), Road: bffkit.Opt(t.GetRoad()),
			RouteNumbers: list(t.GetRouteNumbers()), ExitNumber: bffkit.Opt(t.GetExitNumber()), Toward: list(t.GetToward()),
			RoundaboutExit: bffkit.Opt(int(t.GetRoundaboutExit())), Lanes: make([]driverapi.Lane, 0, len(t.GetLanes()))}
		for _, l := range t.GetLanes() {
			v.Lanes = append(v.Lanes, driverapi.Lane{Arrows: list(l.GetArrows()), Use: l.GetUse()})
		}
		turns = append(turns, v)
	}
	out.Turns = &turns
	return out, nil
}

// rounded is v × scale as a whole number; 0 when it is not given. The contract bounds v.
func rounded(v *float32, scale float64) uint32 {
	if v == nil {
		return 0
	}
	return uint32(math.Round(float64(*v) * scale))
}

// list is never nil: the contract promises an array.
func list(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func (a *API) MarkArrived(ctx context.Context, r driverapi.MarkArrivedRequestObject) (driverapi.MarkArrivedResponseObject, error) {
	if _, err := a.Trip.MarkArrived(ctx, &tripv1.MarkArrivedRequest{TripId: id(r.TripId), DriverId: me(ctx).UserID}); err != nil {
		return nil, err
	}
	return driverapi.MarkArrived204Response{}, nil
}

func (a *API) StartTrip(ctx context.Context, r driverapi.StartTripRequestObject) (driverapi.StartTripResponseObject, error) {
	pin := ""
	if r.Body != nil {
		pin = bffkit.Val(r.Body.Pin)
	}
	if _, err := a.Trip.StartTrip(ctx, &tripv1.StartTripRequest{TripId: id(r.TripId), DriverId: me(ctx).UserID, Pin: pin}); err != nil {
		return nil, err
	}
	return driverapi.StartTrip204Response{}, nil
}

func (a *API) CompleteTrip(ctx context.Context, r driverapi.CompleteTripRequestObject) (driverapi.CompleteTripResponseObject, error) {
	b := r.Body
	res, err := a.Trip.CompleteTrip(ctx, &tripv1.CompleteTripRequest{TripId: id(r.TripId), DriverId: me(ctx).UserID,
		FinalSeq: uint64(max(b.FinalSeq, 0)), FinalPoint: bffkit.LatLng(b.FinalPoint.Lat, b.FinalPoint.Lng)})
	if err != nil {
		return nil, err
	}
	out := driverapi.CompleteTrip200JSONResponse{Pending: res.GetPending()}
	if !res.GetPending() {
		f := res.GetFareSen()
		out.FareMinor = &f
	}
	return out, nil
}

func (a *API) CancelTrip(ctx context.Context, r driverapi.CancelTripRequestObject) (driverapi.CancelTripResponseObject, error) {
	res, err := a.Trip.CancelTrip(ctx, &tripv1.CancelTripRequest{TripId: id(r.TripId), Actor: "DRIVER",
		Reason: string(r.Body.Reason), UserId: me(ctx).UserID})
	if err != nil {
		return nil, err
	}
	return driverapi.CancelTrip200JSONResponse{FeeMinor: res.GetFeeSen()}, nil
}

// GetSurgeMap shows the driver's own city; the token carries it, else the profile does.
func (a *API) GetSurgeMap(ctx context.Context, r driverapi.GetSurgeMapRequestObject) (driverapi.GetSurgeMapResponseObject, error) {
	city, err := a.city(ctx)
	if err != nil {
		return nil, err
	}
	res, err := a.Pricing.GetSurgeMap(ctx, &pricingv1.GetSurgeMapRequest{City: city, Tier: r.Params.Tier})
	if err != nil {
		return nil, err
	}
	out := driverapi.GetSurgeMap200JSONResponse{Version: res.GetVersion(), ComputedAtMs: res.GetComputedAtMs()}
	out.Cells = make([]struct {
		Cell       string  `json:"cell"`
		Multiplier float64 `json:"multiplier"`
	}, 0, len(res.GetCells()))
	for _, c := range res.GetCells() {
		out.Cells = append(out.Cells, struct {
			Cell       string  `json:"cell"`
			Multiplier float64 `json:"multiplier"`
		}{c.GetCell(), c.GetMultiplier()})
	}
	return out, nil
}

// --- mapping -------------------------------------------------------------------------------

func driver(d *supplyv1.Driver) driverapi.Driver {
	out := driverapi.Driver{DriverId: d.GetDriverId(), Status: d.GetStatus(), City: bffkit.Opt(d.GetCity()),
		DisplayName: bffkit.Opt(d.GetDisplayName()), ActiveVehicleId: bffkit.Opt(d.GetActiveVehicleId()), TermsVersion: bffkit.Opt(d.GetTermsVersion())}
	cash, trained := d.GetAcceptCash(), d.GetTrainingDone()
	out.AcceptCash, out.TrainingDone = &cash, &trained
	docs := make([]driverapi.Document, 0, len(d.GetDocuments()))
	for _, x := range d.GetDocuments() {
		docs = append(docs, document(x))
	}
	out.Documents = &docs
	acts := make([]driverapi.OpenAction, 0, len(d.GetOpenActions()))
	for _, x := range d.GetOpenActions() {
		acts = append(acts, openAction(x))
	}
	out.OpenActions = &acts
	return out
}

func vehicle(v *supplyv1.Vehicle) driverapi.Vehicle {
	out := driverapi.Vehicle{VehicleId: v.GetVehicleId(), Plate: v.GetPlate(), State: v.GetState(), Make: bffkit.Opt(v.GetMake()),
		Model: bffkit.Opt(v.GetModel()), Colour: bffkit.Opt(v.GetColour()), Year: bffkit.Opt(int(v.GetYear())), Seats: bffkit.Opt(int(v.GetSeats())),
		ModelId: bffkit.Opt(v.GetModelId()), ColourCode: bffkit.Opt(v.GetColourCode()), PictureKey: bffkit.Opt(v.GetPictureKey())}
	if t := v.GetTiers(); len(t) > 0 {
		out.Tiers = &t
	}
	return out
}

func document(d *supplyv1.Document) driverapi.Document {
	out := driverapi.Document{DocumentId: d.GetDocumentId(), Kind: d.GetKind(), State: d.GetState(),
		VehicleId: bffkit.Opt(d.GetVehicleId()), RejectReasonCode: bffkit.Opt(d.GetRejectReasonCode())}
	if t, err := time.Parse(time.DateOnly, d.GetExpiresOn()); err == nil {
		out.ExpiresOn = &openapi_types.Date{Time: t}
	}
	return out
}

func latLng(p *commonv1.LatLng) driverapi.LatLng {
	return driverapi.LatLng{Lat: bffkit.Deg(p.GetLatE7()), Lng: bffkit.Deg(p.GetLngE7())}
}

func id(u openapi_types.UUID) string { return u.String() }

// RaiseSos is the driver's SOS (SAF-FR-03): it never flags the driver (SAF-BR-10).
func (a *API) RaiseSos(ctx context.Context, r driverapi.RaiseSosRequestObject) (driverapi.RaiseSosResponseObject, error) {
	p := r.Body.Point
	res, queued, err := a.SOS.Raise(ctx, r.TripId.String(), me(ctx).UserID, "DRIVER",
		&commonv1.LatLng{LatE7: bffkit.E7(p.Lat), LngE7: bffkit.E7(p.Lng)})
	if err != nil {
		return nil, err
	}
	if queued {
		return driverapi.RaiseSos202JSONResponse{Queued: true}, nil
	}
	out := driverapi.RaiseSos200JSONResponse{CaseId: res.GetCaseId()}
	if l := res.GetShareLink(); l != nil {
		out.ShareLink = &driverapi.ShareLink{Token: l.GetToken()}
	}
	return out, nil
}

// AnswerRideCheck is the driver's answer to "Are you OK?" (SAF-FR-05, trust-safety TSD §13.6).
func (a *API) AnswerRideCheck(ctx context.Context, r driverapi.AnswerRideCheckRequestObject) (driverapi.AnswerRideCheckResponseObject, error) {
	res, err := a.Safety.RespondRideCheck(ctx, &safetyv1.RespondRideCheckRequest{CheckId: r.CheckId.String(),
		UserId: me(ctx).UserID, Answer: string(r.Body.Answer)})
	if err != nil {
		return nil, err
	}
	out := driverapi.AnswerRideCheck200JSONResponse{}
	if id := res.GetCaseId(); id != "" {
		out.CaseId = &id
	}
	return out, nil
}

// ReportSafetyIssue is the driver's report after a trip (SAF-FR-07, trust-safety TSD §13.8).
func (a *API) ReportSafetyIssue(ctx context.Context, r driverapi.ReportSafetyIssueRequestObject) (driverapi.ReportSafetyIssueResponseObject, error) {
	res, err := a.Safety.ReportIssue(ctx, &safetyv1.ReportIssueRequest{TripId: r.TripId.String(), UserId: me(ctx).UserID,
		Category: string(r.Body.Category), Text: bffkit.Val(r.Body.Text)})
	if err != nil {
		return nil, err
	}
	return driverapi.ReportSafetyIssue200JSONResponse{CaseId: res.GetCaseId()}, nil
}
