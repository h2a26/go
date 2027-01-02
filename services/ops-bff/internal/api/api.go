// Package api implements the ops console's API (BFF TSD §2.3). Every write is recorded in
// the audit log before it is sent (OPS-BR-04).
package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/oauth2"

	"github.com/h2a26/go/gen/openapi/opsapi"
	dispatchv1 "github.com/h2a26/go/gen/rh/dispatch/v1"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	ledgerv1 "github.com/h2a26/go/gen/rh/ledger/v1"
	opsv1 "github.com/h2a26/go/gen/rh/ops/v1"
	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/bffkit"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/ops-bff/internal/audit"
	"github.com/h2a26/go/services/ops-bff/internal/staff"
)

// Domain is ops-bff's error domain.
const Domain = "ops-bff.rh"

// Clients are the domain services ops-bff calls.
type Clients struct {
	Trip     tripv1.TripServiceClient
	Supply   supplyv1.DriverSupplyServiceClient
	Dispatch dispatchv1.DispatchServiceClient
	Pricing  pricingv1.PricingServiceClient
	Payments paymentsv1.PaymentsServiceClient
	Safety   safetyv1.SafetyServiceClient
	Ledger   ledgerv1.LedgerServiceClient
	// Params are the parameter stores, by owning service (ADR-0018).
	Params map[string]paramsv1.ParamsServiceClient
}

// API implements opsapi.StrictServerInterface.
type API struct {
	Clients
	IdP      *staff.IdP
	Sessions staff.Store
	Audit    audit.Recorder
	// ConsoleURL is prefixed to return_to after sign-in ("" while the console is served
	// from the same origin).
	ConsoleURL string
	Now        func() time.Time
}

var _ opsapi.StrictServerInterface = (*API)(nil)

// Handler mounts the API on the kit's router.
func Handler(kit *bffkit.Kit, a *API) http.Handler {
	return opsapi.HandlerWithOptions(opsapi.NewStrictHandlerWithOptions(a, nil, opsapi.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: kit.RequestErrorHandler, ResponseErrorHandlerFunc: kit.ResponseErrorHandler,
	}), opsapi.ChiServerOptions{BaseURL: bffkit.Prefix, BaseRouter: kit.Mux(), ErrorHandlerFunc: kit.RequestErrorHandler})
}

func (a *API) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func problem(status int, reason, detail string) *bffkit.Problem {
	return bffkit.NewProblem(Domain, status, reason, detail)
}

// --- sign-in -------------------------------------------------------------------------------

func (a *API) Login(ctx context.Context, r opsapi.LoginRequestObject) (opsapi.LoginResponseObject, error) {
	state, nonce, verifier := staff.Random(32), staff.Random(32), oauth2.GenerateVerifier()
	ret := "/"
	if r.Params.ReturnTo != nil {
		ret = *r.Params.ReturnTo // the spec allows only a local path
	}
	if err := a.Sessions.PutLogin(ctx, state, staff.Login{Verifier: verifier, Nonce: nonce, ReturnTo: ret}); err != nil {
		slog.WarnContext(ctx, "staff login not stored", obs.Err(err))
		return nil, problem(http.StatusServiceUnavailable, "SESSIONS_UNAVAILABLE", "sign-in is unavailable; retry")
	}
	hint := ""
	if r.Params.LoginHint != nil {
		hint = *r.Params.LoginHint
	}
	u, err := a.IdP.AuthURL(ctx, state, nonce, verifier, hint)
	if err != nil {
		slog.WarnContext(ctx, "identity provider unavailable", obs.Err(err))
		return nil, problem(http.StatusServiceUnavailable, "IDP_UNAVAILABLE", "sign-in is unavailable; retry")
	}
	return opsapi.Login302Response{Headers: opsapi.Login302ResponseHeaders{Location: &u}}, nil
}

func (a *API) Callback(ctx context.Context, r opsapi.CallbackRequestObject) (opsapi.CallbackResponseObject, error) {
	l, err := a.Sessions.TakeLogin(ctx, r.Params.State)
	if err != nil {
		return nil, problem(http.StatusServiceUnavailable, "SESSIONS_UNAVAILABLE", "sign-in is unavailable; retry")
	}
	if l == nil {
		return nil, problem(http.StatusUnauthorized, "LOGIN_EXPIRED", "the sign-in expired or was already used; start again")
	}
	if r.Params.Error != nil || r.Params.Code == nil {
		return nil, problem(http.StatusUnauthorized, "LOGIN_FAILED", "the identity provider refused the sign-in")
	}
	claims, err := a.IdP.Exchange(ctx, *r.Params.Code, l.Verifier, l.Nonce)
	if err != nil {
		slog.WarnContext(ctx, "staff sign-in refused", obs.Err(err))
		return nil, problem(http.StatusUnauthorized, "LOGIN_FAILED", "the sign-in could not be verified")
	}
	id, sess, err := a.Sessions.Create(ctx, claims)
	if err != nil {
		return nil, problem(http.StatusServiceUnavailable, "SESSIONS_UNAVAILABLE", "sign-in is unavailable; retry")
	}
	if len(sess.Roles) == 0 {
		_ = a.Sessions.Delete(ctx, id)
		return nil, problem(http.StatusForbidden, "NO_STAFF_ROLE", "your account has no console role")
	}
	slog.InfoContext(ctx, "staff signed in", "staff_id", sess.StaffID, "roles", sess.Roles)
	cookie := staff.Cookie(id, int(staff.AbsoluteTTL.Seconds())).String()
	loc := a.ConsoleURL + l.ReturnTo
	return opsapi.Callback302Response{Headers: opsapi.Callback302ResponseHeaders{Location: &loc, SetCookie: &cookie}}, nil
}

func (a *API) Logout(ctx context.Context, _ opsapi.LogoutRequestObject) (opsapi.LogoutResponseObject, error) {
	if err := a.Sessions.Delete(ctx, bffkit.PrincipalFrom(ctx).SID); err != nil {
		return nil, problem(http.StatusServiceUnavailable, "SESSIONS_UNAVAILABLE", "retry")
	}
	clear := staff.Cookie("", -1).String()
	return opsapi.Logout204Response{Headers: opsapi.Logout204ResponseHeaders{SetCookie: &clear}}, nil
}

func (a *API) GetMe(ctx context.Context, _ opsapi.GetMeRequestObject) (opsapi.GetMeResponseObject, error) {
	p := bffkit.PrincipalFrom(ctx)
	sess, err := a.Sessions.Get(ctx, p.SID)
	if err != nil || sess == nil {
		return nil, problem(http.StatusUnauthorized, "SESSION_EXPIRED", "sign in again")
	}
	return opsapi.GetMe200JSONResponse{StaffId: sess.StaffID, Name: bffkit.Opt(sess.Name), Email: bffkit.Opt(sess.Email), Roles: sess.Roles,
		CsrfToken: sess.CSRF, ExpiresAtMs: sess.ExpiresAt().UnixMilli()}, nil
}

// --- audited actions -----------------------------------------------------------------------

// action is one staff write.
type action struct {
	Name, SubjectType, SubjectID, Reason, Note, CaseID string
	Before                                             map[string]string
}

// act records the intent, runs do only if that record is stored, then records the result
// (OPS-BR-04). do returns what changed, for the result record.
func (a *API) act(ctx context.Context, x action, do func(ctx context.Context) (map[string]string, error)) (string, error) {
	p := bffkit.PrincipalFrom(ctx)
	rec := &opsv1.AuditRecorded{AuditId: uuid.NewString(), Phase: "INTENT", StaffId: p.UserID, StaffRoles: p.Roles,
		Action: x.Name, SubjectType: x.SubjectType, SubjectId: x.SubjectID, ReasonCode: x.Reason, Note: x.Note, CaseId: x.CaseID,
		RequestId: bffkit.RequestID(ctx), AtMs: a.now().UnixMilli()}
	if sc := trace.SpanContextFromContext(ctx); sc.HasTraceID() {
		rec.TraceId = sc.TraceID().String()
	}
	if err := a.Audit.Record(ctx, rec); err != nil {
		slog.ErrorContext(ctx, "audit record not stored; action refused", "action", x.Name, "audit_id", rec.GetAuditId(), obs.Err(err))
		return "", problem(http.StatusServiceUnavailable, "AUDIT_UNAVAILABLE", "the audit log cannot be written; the action was not sent").WithRetryAfter(5)
	}
	after, err := do(bffkit.WithStaffAction(ctx, bffkit.StaffAction{Reason: x.Reason, CaseID: x.CaseID}))
	res := &opsv1.AuditRecorded{AuditId: rec.GetAuditId(), Phase: "RESULT", StaffId: rec.GetStaffId(), StaffRoles: rec.GetStaffRoles(),
		Action: x.Name, SubjectType: x.SubjectType, SubjectId: x.SubjectID, ReasonCode: x.Reason, CaseId: x.CaseID,
		RequestId: rec.GetRequestId(), TraceId: rec.GetTraceId(), Outcome: "OK", Before: x.Before, After: after, AtMs: a.now().UnixMilli()}
	if err != nil {
		res.Outcome = bffkit.ProblemFrom(Domain, err).Type
	}
	// The action has happened (or failed) either way: a lost result record is logged, and
	// the INTENT record still shows who tried what.
	if rerr := a.Audit.Record(context.WithoutCancel(ctx), res); rerr != nil {
		slog.ErrorContext(ctx, "audit result not stored", "action", x.Name, "audit_id", rec.GetAuditId(), obs.Err(rerr))
	}
	slog.InfoContext(ctx, "staff action", "action", x.Name, "subject_type", x.SubjectType, "subject_id", x.SubjectID,
		"audit_id", rec.GetAuditId(), "outcome", res.GetOutcome(), "staff_id", p.UserID)
	return rec.GetAuditId(), err
}

// driverBefore reads the driver's status for the audit record; best effort.
func (a *API) driverBefore(ctx context.Context, id string) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	d, err := a.Supply.GetDriver(ctx, &supplyv1.GetDriverRequest{DriverId: id})
	if err != nil {
		return nil
	}
	return map[string]string{"status": d.GetDriver().GetStatus()}
}

func (a *API) SuspendDriver(ctx context.Context, r opsapi.SuspendDriverRequestObject) (opsapi.SuspendDriverResponseObject, error) {
	id, b := r.DriverId.String(), r.Body
	var out opsapi.SuspendDriver200JSONResponse
	auditID, err := a.act(ctx, action{Name: "driver.suspend", SubjectType: "DRIVER", SubjectID: id, Reason: string(b.ReasonCode),
		Note: b.Note, CaseID: caseID(b.CaseId), Before: a.driverBefore(ctx, id)}, func(ctx context.Context) (map[string]string, error) {
		res, err := a.Supply.SuspendDriver(ctx, &supplyv1.SuspendDriverRequest{DriverId: id, ReasonCode: string(b.ReasonCode),
			EvidenceCategory: string(b.EvidenceCategory), CaseId: caseID(b.CaseId), Actor: staffID(ctx)})
		if err != nil {
			return nil, err
		}
		out.ActionId, out.DriverStatus = bffkit.Opt(res.GetAction().GetActionId()), bffkit.Opt(res.GetDriverStatus())
		return map[string]string{"status": res.GetDriverStatus(), "action_id": res.GetAction().GetActionId()}, nil
	})
	if err != nil {
		return nil, err
	}
	out.AuditId = auditID
	return out, nil
}

func (a *API) DeactivateDriver(ctx context.Context, r opsapi.DeactivateDriverRequestObject) (opsapi.DeactivateDriverResponseObject, error) {
	id, b := r.DriverId.String(), r.Body
	var out opsapi.DeactivateDriver200JSONResponse
	auditID, err := a.act(ctx, action{Name: "driver.deactivate", SubjectType: "DRIVER", SubjectID: id, Reason: string(b.ReasonCode),
		Note: b.Note, CaseID: caseID(b.CaseId), Before: a.driverBefore(ctx, id)}, func(ctx context.Context) (map[string]string, error) {
		res, err := a.Supply.DeactivateDriver(ctx, &supplyv1.DeactivateDriverRequest{DriverId: id, ReasonCode: string(b.ReasonCode),
			EvidenceCategory: string(b.EvidenceCategory), CaseId: caseID(b.CaseId), Actor: staffID(ctx)})
		if err != nil {
			return nil, err
		}
		out.ActionId, out.DriverStatus = bffkit.Opt(res.GetAction().GetActionId()), bffkit.Opt(res.GetDriverStatus())
		return map[string]string{"status": res.GetDriverStatus(), "action_id": res.GetAction().GetActionId()}, nil
	})
	if err != nil {
		return nil, err
	}
	out.AuditId = auditID
	return out, nil
}

func (a *API) ReactivateDriver(ctx context.Context, r opsapi.ReactivateDriverRequestObject) (opsapi.ReactivateDriverResponseObject, error) {
	id, b := r.DriverId.String(), r.Body
	var out opsapi.ReactivateDriver200JSONResponse
	auditID, err := a.act(ctx, action{Name: "driver.reactivate", SubjectType: "DRIVER", SubjectID: id, Reason: b.ReasonCode,
		Note: b.Note, Before: a.driverBefore(ctx, id)}, func(ctx context.Context) (map[string]string, error) {
		res, err := a.Supply.ReactivateDriver(ctx, &supplyv1.ReactivateDriverRequest{DriverId: id, ActionId: b.ActionId, Actor: staffID(ctx)})
		if err != nil {
			return nil, err
		}
		out.ActionId, out.DriverStatus = bffkit.Opt(res.GetAction().GetActionId()), bffkit.Opt(res.GetDriverStatus())
		return map[string]string{"status": res.GetDriverStatus()}, nil
	})
	if err != nil {
		return nil, err
	}
	out.AuditId = auditID
	return out, nil
}

func (a *API) ReviewDocument(ctx context.Context, r opsapi.ReviewDocumentRequestObject) (opsapi.ReviewDocumentResponseObject, error) {
	id, b := r.DocumentId.String(), r.Body
	reason := ""
	if b.RejectReasonCode != nil {
		reason = string(*b.RejectReasonCode)
	}
	if !b.Approve && reason == "" {
		return nil, problem(http.StatusUnprocessableEntity, "REJECT_REASON_REQUIRED", "a rejection needs a reason code")
	}
	name := "document.approve"
	if !b.Approve {
		name = "document.reject"
	}
	var out opsapi.ReviewDocument200JSONResponse
	auditID, err := a.act(ctx, action{Name: name, SubjectType: "DOCUMENT", SubjectID: id, Reason: reason, Note: b.Note},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Supply.ReviewDocument(ctx, &supplyv1.ReviewDocumentRequest{DocumentId: id, Approve: b.Approve,
				ReasonCode: reason, Reviewer: staffID(ctx)})
			if err != nil {
				return nil, err
			}
			out.DocumentState, out.DriverStatus = bffkit.Opt(res.GetDocument().GetState()), bffkit.Opt(res.GetDriverStatus())
			return map[string]string{"state": res.GetDocument().GetState(), "driver_id": res.GetDocument().GetDriverId(),
				"driver_status": res.GetDriverStatus()}, nil
		})
	if err != nil {
		return nil, err
	}
	out.AuditId = auditID
	return out, nil
}

func (a *API) CancelTrip(ctx context.Context, r opsapi.CancelTripRequestObject) (opsapi.CancelTripResponseObject, error) {
	id, b := r.TripId.String(), r.Body
	var before map[string]string
	if t, err := a.Trip.GetTrip(ctx, &tripv1.GetTripRequest{TripId: id}); err == nil {
		before = map[string]string{"state": t.GetTrip().GetState()}
	}
	var out opsapi.CancelTrip200JSONResponse
	auditID, err := a.act(ctx, action{Name: "trip.cancel", SubjectType: "TRIP", SubjectID: id, Reason: string(b.ReasonCode),
		Note: b.Note, CaseID: caseID(b.CaseId), Before: before}, func(ctx context.Context) (map[string]string, error) {
		if _, err := a.Trip.CancelTrip(ctx, &tripv1.CancelTripRequest{TripId: id, Actor: "OPS", Reason: string(b.ReasonCode)}); err != nil {
			return nil, err
		}
		t, err := a.Trip.GetTrip(ctx, &tripv1.GetTripRequest{TripId: id})
		if err != nil {
			return nil, nil //nolint:nilerr // the cancel succeeded; only the follow-up read failed
		}
		out.TripState = bffkit.Opt(t.GetTrip().GetState())
		return map[string]string{"state": t.GetTrip().GetState()}, nil
	})
	if err != nil {
		return nil, err
	}
	out.AuditId = auditID
	return out, nil
}

func staffID(ctx context.Context) string { return bffkit.PrincipalFrom(ctx).UserID }

// --- views ---------------------------------------------------------------------------------

func (a *API) GetTrip(ctx context.Context, r opsapi.GetTripRequestObject) (opsapi.GetTripResponseObject, error) {
	res, err := a.Trip.GetTrip(ctx, &tripv1.GetTripRequest{TripId: r.TripId.String()})
	if err != nil {
		return nil, err
	}
	t := res.GetTrip()
	var out opsapi.GetTrip200JSONResponse
	v := &out.Trip
	v.TripId, v.Code, v.RiderId, v.State, v.Tier = t.GetTripId(), t.GetCode(), t.GetRiderId(), t.GetState(), t.GetTier()
	v.UpfrontFareMinor, v.CreatedAtMs = t.GetUpfrontFareSen(), t.GetCreatedAtMs()
	v.DriverId, v.VehicleId, v.City, v.PaymentMethod = bffkit.Opt(t.GetDriverId()), bffkit.Opt(t.GetVehicleId()), bffkit.Opt(t.GetCity()), bffkit.Opt(t.GetPaymentMethod())
	v.CancelActor, v.CancelReason = bffkit.Opt(t.GetCancelActor()), bffkit.Opt(t.GetCancelReason())
	round, ver, upd := int(t.GetSearchRound()), int64(t.GetVersion()), t.GetUpdatedAtMs()
	v.SearchRound, v.Version, v.UpdatedAtMs = &round, &ver, &upd
	if f := t.GetFinalFareSen(); f > 0 {
		v.FinalFareMinor = &f
	}
	if t.GetCancelActor() != "" {
		fee := t.GetCancelFeeSen()
		v.CancelFeeMinor = &fee
	}
	if fl := t.GetReviewFlags(); len(fl) > 0 {
		v.ReviewFlags = &fl
	}
	// Optional parts: left out when their service does not answer in time.
	if d := t.GetDriverId(); d != "" {
		cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		card, err := a.Supply.GetDriverCard(cctx, &supplyv1.GetDriverCardRequest{DriverId: d})
		cancel()
		if err == nil {
			out.Driver = &struct {
				DisplayName *string `json:"display_name,omitempty"`
				Plate       *string `json:"plate,omitempty"`
			}{bffkit.Opt(card.GetDisplayName()), bffkit.Opt(card.GetPlate())}
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	ex, err := a.Dispatch.ExplainJob(cctx, &dispatchv1.ExplainJobRequest{JobId: t.GetTripId()})
	cancel()
	if err != nil {
		slog.WarnContext(ctx, "dispatch explanation left out of the trip case", "trip_id", t.GetTripId(), obs.Err(err))
	} else {
		out.Dispatch = dispatchView(ex)
	}
	return out, nil
}

func dispatchView(ex *dispatchv1.ExplainJobResponse) *struct {
	JobState *string `json:"job_state,omitempty"`
	Offers   *[]struct {
		ClosedAtMs    *int64   `json:"closed_at_ms,omitempty"`
		CreatedAtMs   *int64   `json:"created_at_ms,omitempty"`
		DeliveredAtMs *int64   `json:"delivered_at_ms,omitempty"`
		DriverId      string   `json:"driver_id"`
		OfferId       string   `json:"offer_id"`
		PickupEtaS    *int     `json:"pickup_eta_s,omitempty"`
		Reason        *string  `json:"reason,omitempty"`
		Score         *float64 `json:"score,omitempty"`
		SearchRound   *int     `json:"search_round,omitempty"`
		State         string   `json:"state"`
	} `json:"offers,omitempty"`
	SearchRound *int `json:"search_round,omitempty"`
} {
	type offer = struct {
		ClosedAtMs    *int64   `json:"closed_at_ms,omitempty"`
		CreatedAtMs   *int64   `json:"created_at_ms,omitempty"`
		DeliveredAtMs *int64   `json:"delivered_at_ms,omitempty"`
		DriverId      string   `json:"driver_id"`
		OfferId       string   `json:"offer_id"`
		PickupEtaS    *int     `json:"pickup_eta_s,omitempty"`
		Reason        *string  `json:"reason,omitempty"`
		Score         *float64 `json:"score,omitempty"`
		SearchRound   *int     `json:"search_round,omitempty"`
		State         string   `json:"state"`
	}
	offers := make([]offer, 0, len(ex.GetOffers()))
	for _, o := range ex.GetOffers() {
		score, round := o.GetScore(), int(o.GetSearchRound())
		offers = append(offers, offer{OfferId: o.GetOfferId(), DriverId: o.GetDriverId(), State: o.GetState(),
			Reason: bffkit.Opt(o.GetReason()), Score: &score, SearchRound: &round, PickupEtaS: bffkit.Opt(int(o.GetPickupEtaS())),
			CreatedAtMs: bffkit.Opt(o.GetCreatedAtMs()), DeliveredAtMs: bffkit.Opt(o.GetDeliveredAtMs()), ClosedAtMs: bffkit.Opt(o.GetClosedAtMs())})
	}
	round := int(ex.GetJob().GetSearchRound())
	v := &struct {
		JobState    *string  `json:"job_state,omitempty"`
		Offers      *[]offer `json:"offers,omitempty"`
		SearchRound *int     `json:"search_round,omitempty"`
	}{JobState: bffkit.Opt(ex.GetJob().GetState()), Offers: &offers, SearchRound: &round}
	return v
}

func (a *API) GetDriver(ctx context.Context, r opsapi.GetDriverRequestObject) (opsapi.GetDriverResponseObject, error) {
	res, err := a.Supply.GetDriver(ctx, &supplyv1.GetDriverRequest{DriverId: r.DriverId.String()})
	if err != nil {
		return nil, err
	}
	d := res.GetDriver()
	out := opsapi.GetDriver200JSONResponse{DriverId: d.GetDriverId(), Status: d.GetStatus(), City: bffkit.Opt(d.GetCity()),
		DisplayName: bffkit.Opt(d.GetDisplayName()), ActiveVehicleId: bffkit.Opt(d.GetActiveVehicleId()), TermsVersion: bffkit.Opt(d.GetTermsVersion())}
	cash, trained := d.GetAcceptCash(), d.GetTrainingDone()
	out.AcceptCash, out.TrainingDone = &cash, &trained
	docs := make([]opsapi.Document, 0, len(d.GetDocuments()))
	for _, x := range d.GetDocuments() {
		docs = append(docs, document(x, d.GetDriverId()))
	}
	out.Documents = &docs
	type act = struct {
		Action           string     `json:"action"`
		ActionId         string     `json:"action_id"`
		AtMs             *int64     `json:"at_ms,omitempty"`
		CaseId           *uuid.UUID `json:"case_id,omitempty"`
		EvidenceCategory *string    `json:"evidence_category,omitempty"`
		ReasonCode       *string    `json:"reason_code,omitempty"`
	}
	acts := make([]act, 0, len(d.GetOpenActions()))
	for _, x := range d.GetOpenActions() {
		acts = append(acts, act{Action: x.GetAction(), ActionId: x.GetActionId(), AtMs: bffkit.Opt(x.GetAtMs()), CaseId: optUUID(x.GetCaseId()),
			EvidenceCategory: bffkit.Opt(x.GetEvidenceCategory()), ReasonCode: bffkit.Opt(x.GetReasonCode())})
	}
	out.Actions = &acts
	return out, nil
}

func (a *API) GetReviewQueue(ctx context.Context, r opsapi.GetReviewQueueRequestObject) (opsapi.GetReviewQueueResponseObject, error) {
	limit := 50
	if r.Params.Limit != nil {
		limit = *r.Params.Limit
	}
	res, err := a.Supply.ListReviewQueue(ctx, &supplyv1.ListReviewQueueRequest{Limit: int32(limit)})
	if err != nil {
		return nil, err
	}
	out := opsapi.GetReviewQueue200JSONResponse{Documents: make([]opsapi.Document, 0, len(res.GetDocuments()))}
	for _, x := range res.GetDocuments() {
		out.Documents = append(out.Documents, document(x, x.GetDriverId()))
	}
	return out, nil
}

func (a *API) GetOpsMap(ctx context.Context, r opsapi.GetOpsMapRequestObject) (opsapi.GetOpsMapResponseObject, error) {
	res, err := a.Pricing.GetSurgeMap(ctx, &pricingv1.GetSurgeMapRequest{City: string(r.Params.City), Tier: r.Params.Tier})
	if err != nil {
		return nil, err
	}
	out := opsapi.GetOpsMap200JSONResponse{SurgeVersion: res.GetVersion(), ComputedAtMs: res.GetComputedAtMs()}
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

func document(d *supplyv1.Document, driverID string) opsapi.Document {
	return opsapi.Document{DocumentId: d.GetDocumentId(), DriverId: driverID, Kind: d.GetKind(), State: d.GetState(),
		VehicleId: bffkit.Opt(d.GetVehicleId()), ExpiresOn: bffkit.Opt(d.GetExpiresOn()), RejectReasonCode: bffkit.Opt(d.GetRejectReasonCode())}
}

func caseID(p *uuid.UUID) string {
	if p == nil {
		return ""
	}
	return p.String()
}

func optUUID(s string) *uuid.UUID {
	u, err := uuid.Parse(s)
	if err != nil {
		return nil
	}
	return &u
}
