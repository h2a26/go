package api

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/h2a26/go/gen/openapi/riderapi"
	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	locationv1 "github.com/h2a26/go/gen/rh/location/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	"github.com/h2a26/go/internal/bffkit"
	"github.com/h2a26/go/internal/obs"
)

// Safety (FSD Safety SAF-FR-03/04, trust-safety TSD §13.2): SOS and the live share link.

func shareLink(l *safetyv1.ShareLink) *riderapi.ShareLink {
	if l == nil {
		return nil
	}
	out := &riderapi.ShareLink{Token: l.GetToken()}
	if e := l.GetExpiresAtMs(); e > 0 {
		out.ExpiresAtMs = &e
	}
	return out
}

func (a *API) RaiseSos(ctx context.Context, r riderapi.RaiseSosRequestObject) (riderapi.RaiseSosResponseObject, error) {
	p := r.Body.Point
	res, queued, err := a.SOS.Raise(ctx, r.TripId.String(), who(ctx).UserID, "RIDER",
		&commonv1.LatLng{LatE7: bffkit.E7(p.Lat), LngE7: bffkit.E7(p.Lng)})
	if err != nil {
		return nil, err
	}
	if queued {
		return riderapi.RaiseSos202JSONResponse{Queued: true}, nil
	}
	return riderapi.RaiseSos200JSONResponse{CaseId: res.GetCaseId(), ShareLink: shareLink(res.GetShareLink())}, nil
}

func (a *API) CreateShareLink(ctx context.Context, r riderapi.CreateShareLinkRequestObject) (riderapi.CreateShareLinkResponseObject, error) {
	res, err := a.Safety.CreateShareLink(ctx, &safetyv1.CreateShareLinkRequest{TripId: r.TripId.String(), UserId: who(ctx).UserID})
	if err != nil {
		return nil, err
	}
	return riderapi.CreateShareLink200JSONResponse(*shareLink(res.GetShareLink())), nil
}

func (a *API) RevokeShareLink(ctx context.Context, r riderapi.RevokeShareLinkRequestObject) (riderapi.RevokeShareLinkResponseObject, error) {
	if _, err := a.Safety.RevokeShareLink(ctx, &safetyv1.RevokeShareLinkRequest{TripId: r.TripId.String(),
		UserId: who(ctx).UserID}); err != nil {
		return nil, err
	}
	return riderapi.RevokeShareLink204Response{}, nil
}

var noStore = "no-store"

// liveStates show the driver's position on the share page.
var liveStates = map[string]bool{"DRIVER_ASSIGNED": true, "DRIVER_ARRIVED": true, "ON_TRIP": true}

// GetSharedTrip is the public page's data: the driver's first name, plate, vehicle and live
// position; never a phone number or anything about the rider (SAF-FR-04).
func (a *API) GetSharedTrip(ctx context.Context, r riderapi.GetSharedTripRequestObject) (riderapi.GetSharedTripResponseObject, error) {
	link, err := a.Safety.ResolveShareLink(ctx, &safetyv1.ResolveShareLinkRequest{Token: r.Token})
	if err != nil {
		return nil, err
	}
	out := riderapi.SharedTrip{State: link.GetState()}
	if e := link.GetExpiresAtMs(); e > 0 {
		out.ExpiresAtMs = &e
	}
	if at := link.GetArrivesAtMs(); at > 0 {
		out.ArrivesAtMs = &at
	}
	if d := link.GetDriverId(); d != "" {
		cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		card, err := a.Supply.GetDriverCard(cctx, &supplyv1.GetDriverCardRequest{DriverId: d})
		cancel()
		if err != nil {
			slog.WarnContext(ctx, "driver card left out of the share page", obs.TripID(link.GetTripId()), obs.Err(err))
		} else {
			first, _, _ := strings.Cut(strings.TrimSpace(card.GetDisplayName()), " ")
			veh := strings.Join(strings.Fields(card.GetColour()+" "+card.GetMake()+" "+card.GetModel()), " ")
			out.DriverFirstName, out.Plate, out.Vehicle = bffkit.Opt(first), bffkit.Opt(card.GetPlate()), bffkit.Opt(veh)
		}
		if liveStates[link.GetState()] {
			pctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			pos, err := a.Location.GetPosition(pctx, &locationv1.GetPositionRequest{DriverId: d})
			cancel()
			if err == nil && pos.GetPosition() != nil {
				ll, at := latLng(pos.GetPosition()), pos.GetAtMs()
				out.Position, out.PositionAtMs = &ll, &at
			}
		}
	}
	return riderapi.GetSharedTrip200JSONResponse{Body: out, Headers: riderapi.GetSharedTrip200ResponseHeaders{CacheControl: &noStore}}, nil
}

// AnswerRideCheck is the rider's answer to "Are you OK?" (SAF-FR-05, trust-safety TSD §13.6).
func (a *API) AnswerRideCheck(ctx context.Context, r riderapi.AnswerRideCheckRequestObject) (riderapi.AnswerRideCheckResponseObject, error) {
	res, err := a.Safety.RespondRideCheck(ctx, &safetyv1.RespondRideCheckRequest{CheckId: r.CheckId.String(),
		UserId: who(ctx).UserID, Answer: string(r.Body.Answer)})
	if err != nil {
		return nil, err
	}
	out := riderapi.AnswerRideCheck200JSONResponse{}
	if id := res.GetCaseId(); id != "" {
		out.CaseId = &id
	}
	return out, nil
}

// Reports, lost items and blocks after a trip (SAF-FR-07..09, trust-safety TSD §13.8).

func (a *API) ReportSafetyIssue(ctx context.Context, r riderapi.ReportSafetyIssueRequestObject) (riderapi.ReportSafetyIssueResponseObject, error) {
	res, err := a.Safety.ReportIssue(ctx, &safetyv1.ReportIssueRequest{TripId: r.TripId.String(), UserId: who(ctx).UserID,
		Category: string(r.Body.Category), Text: bffkit.Val(r.Body.Text)})
	if err != nil {
		return nil, err
	}
	return riderapi.ReportSafetyIssue200JSONResponse{CaseId: res.GetCaseId()}, nil
}

func (a *API) ReportLostItem(ctx context.Context, r riderapi.ReportLostItemRequestObject) (riderapi.ReportLostItemResponseObject, error) {
	res, err := a.Safety.ReportLostItem(ctx, &safetyv1.ReportLostItemRequest{TripId: r.TripId.String(), RiderId: who(ctx).UserID,
		Description: r.Body.Description})
	if err != nil {
		return nil, err
	}
	return riderapi.ReportLostItem200JSONResponse{CaseId: res.GetCaseId()}, nil
}

func (a *API) BlockDriver(ctx context.Context, r riderapi.BlockDriverRequestObject) (riderapi.BlockDriverResponseObject, error) {
	if _, err := a.Safety.BlockDriver(ctx, &safetyv1.BlockDriverRequest{TripId: r.TripId.String(), RiderId: who(ctx).UserID}); err != nil {
		return nil, err
	}
	return riderapi.BlockDriver204Response{}, nil
}
