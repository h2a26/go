// Package grpcapi serves rh.driversupply.v1.DriverSupplyService. Driver-facing calls
// come from driver-bff with the driver's access token forwarded; when one is present its
// subject must be the driver_id asked for (conventions §5.1), and GoOnline reads the
// device attestation and confirmation from it (identity TSD §2). Errors are apperr values.
package grpcapi

import (
	"context"
	"time"

	"github.com/google/uuid"

	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/services/driver-supply/internal/app"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// Server implements supplyv1.DriverSupplyServiceServer.
type Server struct {
	supplyv1.UnimplementedDriverSupplyServiceServer
	App *app.Service
}

func isUUID(name, v string) error {
	if _, err := uuid.Parse(v); err != nil {
		return apperr.New(apperr.Invalid, "", name+" must be a UUID")
	}
	return nil
}

// self checks driver_id and, with a user token, that it is the caller's own.
func self(ctx context.Context, driverID string) error {
	if err := isUUID("driver_id", driverID); err != nil {
		return err
	}
	if c := authn.FromContext(ctx); c != nil && (c.Subject != driverID || c.Role != "driver") {
		return apperr.New(apperr.NotFound, domain.ReasonDriverNotFound, "driver not found") // not the caller's (§5.1)
	}
	return nil
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func (s *Server) GoOnline(ctx context.Context, r *supplyv1.GoOnlineRequest) (*supplyv1.GoOnlineResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	if err := isUUID("vehicle_id", r.GetVehicleId()); err != nil {
		return nil, err
	}
	in := app.GoOnline{DriverID: r.GetDriverId(), VehicleID: r.GetVehicleId(), DeviceID: r.GetDeviceId()}
	if c := authn.FromContext(ctx); c != nil {
		if r.GetDeviceId() != c.DeviceID {
			return nil, apperr.New(apperr.Invalid, "", "device_id does not match the signed-in device")
		}
		in.Attestation, in.DeviceConfirmed = c.Att, c.DevOK
		if c.AttAt > 0 {
			in.AttestedAt = time.Unix(c.AttAt, 0)
		}
	}
	o, err := s.App.GoOnline(ctx, in)
	if err != nil {
		return nil, err
	}
	if o.LivenessPurpose != "" {
		return &supplyv1.GoOnlineResponse{Status: domain.ReasonLivenessRequired, LivenessPurpose: o.LivenessPurpose}, nil
	}
	return &supplyv1.GoOnlineResponse{Status: "ONLINE", SessionId: o.SessionID}, nil
}

func (s *Server) GoOffline(ctx context.Context, r *supplyv1.GoOfflineRequest) (*supplyv1.GoOfflineResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	st, err := s.App.GoOffline(ctx, r.GetDriverId(), domain.OfflineDriver)
	if err != nil {
		return nil, err
	}
	return &supplyv1.GoOfflineResponse{Status: st}, nil
}

func (s *Server) SetOffline(ctx context.Context, r *supplyv1.SetOfflineRequest) (*supplyv1.SetOfflineResponse, error) {
	if err := isUUID("driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	if r.GetReason() == "" {
		return nil, apperr.New(apperr.Invalid, "", "reason is required")
	}
	st, err := s.App.GoOffline(ctx, r.GetDriverId(), r.GetReason())
	if err != nil {
		return nil, err
	}
	return &supplyv1.SetOfflineResponse{Status: st}, nil
}

func (s *Server) GetOnlineStatus(ctx context.Context, r *supplyv1.GetOnlineStatusRequest) (*supplyv1.GetOnlineStatusResponse, error) {
	if err := isUUID("driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	st, err := s.App.GetOnlineStatus(ctx, r.GetDriverId())
	if err != nil {
		return nil, err
	}
	return &supplyv1.GetOnlineStatusResponse{Online: st.Online, VehicleId: st.Session.VehicleID, TierMask: st.Session.TierMask,
		CashOk: st.Session.CashOK, PendingOffline: st.Session.PendingOffline}, nil
}

func driverMsg(v app.DriverView) *supplyv1.Driver {
	d := v.Driver
	out := &supplyv1.Driver{DriverId: d.ID, Status: string(d.Status), City: d.City, DisplayName: d.DisplayName,
		AcceptCash: d.AcceptCash, ActiveVehicleId: d.ActiveVehicleID, TrainingDone: !d.TrainingDoneAt.IsZero(),
		TermsVersion: d.TermsVersion, LastLivenessAtMs: ms(d.LastLivenessAt)}
	for _, a := range v.Open {
		m := actionMsg(a)
		if ap, ok := v.Appeals[a.ID]; ok {
			m.Appeal = &supplyv1.AppealStatus{State: string(ap.State), CreatedAtMs: ms(ap.CreatedAt), DecidedAtMs: ms(ap.DecidedAt)}
		}
		out.OpenActions = append(out.OpenActions, m)
	}
	for _, doc := range v.Documents {
		if doc.State != domain.DocSuperseded {
			out.Documents = append(out.Documents, docMsg(doc))
		}
	}
	return out
}

func actionMsg(a domain.Action) *supplyv1.DriverAction {
	return &supplyv1.DriverAction{ActionId: a.ID, Action: string(a.Kind), ReasonCode: a.Reason, EvidenceCategory: a.Evidence,
		CaseId: a.CaseID, AppealUntilMs: ms(a.AppealUntil), AtMs: ms(a.At)}
}

func docMsg(d domain.Document) *supplyv1.Document {
	m := &supplyv1.Document{DocumentId: d.ID, DriverId: d.DriverID, Kind: string(d.Kind), VehicleId: d.VehicleID,
		State: string(d.State), RejectReasonCode: d.RejectReason}
	if !d.ExpiresOn.IsZero() {
		m.ExpiresOn = d.ExpiresOn.String()
	}
	return m
}

func vehicleMsg(v domain.Vehicle) *supplyv1.Vehicle {
	return &supplyv1.Vehicle{VehicleId: v.ID, Plate: v.Plate, Make: v.Make, Model: v.Model, Colour: v.Colour,
		Year: int32(v.Year), Seats: int32(v.Seats), Tiers: v.Tiers, State: string(v.State), ModelId: v.ModelID, ColourCode: v.ColourCode, PictureKey: v.PictureKey}
}

func (s *Server) GetDriver(ctx context.Context, r *supplyv1.GetDriverRequest) (*supplyv1.GetDriverResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	v, err := s.App.GetDriver(ctx, r.GetDriverId())
	if err != nil {
		return nil, err
	}
	return &supplyv1.GetDriverResponse{Driver: driverMsg(v)}, nil
}

func (s *Server) GetDriverCard(ctx context.Context, r *supplyv1.GetDriverCardRequest) (*supplyv1.GetDriverCardResponse, error) {
	if err := isUUID("driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	c, err := s.App.GetDriverCard(ctx, r.GetDriverId())
	if err != nil {
		return nil, err
	}
	return &supplyv1.GetDriverCardResponse{DisplayName: c.DisplayName, Plate: c.Vehicle.Plate, Make: c.Vehicle.Make,
		Model: c.Vehicle.Model, Colour: c.Vehicle.Colour, ColourCode: c.Vehicle.ColourCode,
		PictureKey: domain.PictureKey(c.Model, c.Vehicle.ColourCode)}, nil
}

func (s *Server) UpsertProfile(ctx context.Context, r *supplyv1.UpsertProfileRequest) (*supplyv1.UpsertProfileResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	v, err := s.App.UpsertProfile(ctx, app.Profile{DriverID: r.GetDriverId(), DisplayName: r.GetDisplayName(), City: r.GetCity(),
		LegalName: r.GetLegalName(), ICNumber: r.GetIcNumber()})
	if err != nil {
		return nil, err
	}
	return &supplyv1.UpsertProfileResponse{Driver: driverMsg(v)}, nil
}

func (s *Server) AddVehicle(ctx context.Context, r *supplyv1.AddVehicleRequest) (*supplyv1.AddVehicleResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	v, err := s.App.AddVehicle(ctx, app.NewVehicle{DriverID: r.GetDriverId(), Plate: r.GetPlate(), Make: r.GetMake(),
		Model: r.GetModel(), Colour: r.GetColour(), ModelID: r.GetModelId(), ColourCode: r.GetColourCode(),
		Year: int(r.GetYear()), Seats: int(r.GetSeats())})
	if err != nil {
		return nil, err
	}
	return &supplyv1.AddVehicleResponse{Vehicle: vehicleMsg(v)}, nil
}

func (s *Server) ListVehicles(ctx context.Context, r *supplyv1.ListVehiclesRequest) (*supplyv1.ListVehiclesResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	vs, err := s.App.ListVehicles(ctx, r.GetDriverId())
	if err != nil {
		return nil, err
	}
	out := &supplyv1.ListVehiclesResponse{}
	for _, v := range vs {
		out.Vehicles = append(out.Vehicles, vehicleMsg(v))
	}
	return out, nil
}

func (s *Server) SetPreferences(ctx context.Context, r *supplyv1.SetPreferencesRequest) (*supplyv1.SetPreferencesResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	return &supplyv1.SetPreferencesResponse{}, s.App.SetPreferences(ctx, r.GetDriverId(), r.GetAcceptCash())
}

func (s *Server) SubmitDocument(ctx context.Context, r *supplyv1.SubmitDocumentRequest) (*supplyv1.SubmitDocumentResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	if r.GetVehicleId() != "" {
		if err := isUUID("vehicle_id", r.GetVehicleId()); err != nil {
			return nil, err
		}
	}
	for _, id := range r.GetUploadIds() {
		if err := isUUID("upload_ids", id); err != nil {
			return nil, err
		}
	}
	d, err := s.App.SubmitDocument(ctx, app.NewDocument{DriverID: r.GetDriverId(), VehicleID: r.GetVehicleId(),
		Kind: domain.DocKind(r.GetKind()), ExpiresOn: r.GetExpiresOn(), Number: r.GetNumber(), UploadIDs: r.GetUploadIds()})
	if err != nil {
		return nil, err
	}
	return &supplyv1.SubmitDocumentResponse{Document: docMsg(d)}, nil
}

func (s *Server) SubmitForReview(ctx context.Context, r *supplyv1.SubmitForReviewRequest) (*supplyv1.SubmitForReviewResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	v, err := s.App.SubmitForReview(ctx, r.GetDriverId())
	if err != nil {
		return nil, err
	}
	return &supplyv1.SubmitForReviewResponse{Driver: driverMsg(v)}, nil
}

func (s *Server) CompleteTraining(ctx context.Context, r *supplyv1.CompleteTrainingRequest) (*supplyv1.CompleteTrainingResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	answers := make(map[string]string, len(r.GetAnswers()))
	for _, a := range r.GetAnswers() {
		answers[a.GetQuestionId()] = a.GetOptionId()
	}
	v, err := s.App.CompleteTraining(ctx, r.GetDriverId(), r.GetVersion(), answers)
	if err != nil {
		return nil, err
	}
	return &supplyv1.CompleteTrainingResponse{Driver: driverMsg(v)}, nil
}

func (s *Server) AcceptTerms(ctx context.Context, r *supplyv1.AcceptTermsRequest) (*supplyv1.AcceptTermsResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	v, err := s.App.AcceptTerms(ctx, r.GetDriverId(), r.GetVersion())
	if err != nil {
		return nil, err
	}
	return &supplyv1.AcceptTermsResponse{Driver: driverMsg(v)}, nil
}

func (s *Server) StartLiveness(ctx context.Context, r *supplyv1.StartLivenessRequest) (*supplyv1.StartLivenessResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	id, token, err := s.App.StartLiveness(ctx, r.GetDriverId(), r.GetPurpose(), r.GetDeviceId())
	if err != nil {
		return nil, err
	}
	return &supplyv1.StartLivenessResponse{SessionId: id, VendorSession: token}, nil
}

func (s *Server) CompleteLiveness(ctx context.Context, r *supplyv1.CompleteLivenessRequest) (*supplyv1.CompleteLivenessResponse, error) {
	if err := isUUID("session_id", r.GetSessionId()); err != nil {
		return nil, err
	}
	res, err := s.App.CompleteLiveness(ctx, r.GetSessionId())
	if err != nil {
		return nil, err
	}
	return &supplyv1.CompleteLivenessResponse{Result: res}, nil
}

func (s *Server) ListReviewQueue(ctx context.Context, r *supplyv1.ListReviewQueueRequest) (*supplyv1.ListReviewQueueResponse, error) {
	limit := int(r.GetLimit())
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	docs, err := s.App.Store.ReviewQueue(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := &supplyv1.ListReviewQueueResponse{}
	for _, d := range docs {
		out.Documents = append(out.Documents, docMsg(d))
	}
	return out, nil
}

func (s *Server) ReviewDocument(ctx context.Context, r *supplyv1.ReviewDocumentRequest) (*supplyv1.ReviewDocumentResponse, error) {
	if err := isUUID("document_id", r.GetDocumentId()); err != nil {
		return nil, err
	}
	if r.GetReviewer() == "" {
		return nil, apperr.New(apperr.Invalid, "", "reviewer is required")
	}
	d, st, err := s.App.ReviewDocument(ctx, app.Review{DocumentID: r.GetDocumentId(), Approve: r.GetApprove(),
		Reason: r.GetReasonCode(), Reviewer: r.GetReviewer()})
	if err != nil {
		return nil, err
	}
	return &supplyv1.ReviewDocumentResponse{Document: docMsg(d), DriverStatus: string(st)}, nil
}

func caseID(id string) error {
	if id == "" {
		return nil
	}
	return isUUID("case_id", id)
}

func (s *Server) SuspendDriver(ctx context.Context, r *supplyv1.SuspendDriverRequest) (*supplyv1.SuspendDriverResponse, error) {
	if err := isUUID("driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	if err := caseID(r.GetCaseId()); err != nil {
		return nil, err
	}
	a, st, err := s.App.Suspend(ctx, app.ActionRequest{DriverID: r.GetDriverId(), Reason: r.GetReasonCode(),
		Evidence: r.GetEvidenceCategory(), CaseID: r.GetCaseId(), Actor: r.GetActor()})
	if err != nil {
		return nil, err
	}
	return &supplyv1.SuspendDriverResponse{Action: actionMsg(a), DriverStatus: string(st)}, nil
}

func (s *Server) ReactivateDriver(ctx context.Context, r *supplyv1.ReactivateDriverRequest) (*supplyv1.ReactivateDriverResponse, error) {
	if err := isUUID("driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	if err := isUUID("action_id", r.GetActionId()); err != nil {
		return nil, err
	}
	a, st, err := s.App.Reactivate(ctx, r.GetDriverId(), r.GetActionId(), r.GetActor())
	if err != nil {
		return nil, err
	}
	return &supplyv1.ReactivateDriverResponse{Action: actionMsg(a), DriverStatus: string(st)}, nil
}

func (s *Server) DeactivateDriver(ctx context.Context, r *supplyv1.DeactivateDriverRequest) (*supplyv1.DeactivateDriverResponse, error) {
	if err := isUUID("driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	if err := caseID(r.GetCaseId()); err != nil {
		return nil, err
	}
	a, err := s.App.Deactivate(ctx, app.ActionRequest{DriverID: r.GetDriverId(), Reason: r.GetReasonCode(),
		Evidence: r.GetEvidenceCategory(), CaseID: r.GetCaseId(), Actor: r.GetActor()})
	if err != nil {
		return nil, err
	}
	return &supplyv1.DeactivateDriverResponse{Action: actionMsg(a), DriverStatus: string(domain.Deactivated)}, nil
}

func (s *Server) CheckLegalName(ctx context.Context, r *supplyv1.CheckLegalNameRequest) (*supplyv1.CheckLegalNameResponse, error) {
	if err := isUUID("driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	if r.GetHolderName() == "" {
		return nil, apperr.New(apperr.Invalid, "", "holder_name is required")
	}
	ok, err := s.App.CheckLegalName(ctx, r.GetDriverId(), r.GetHolderName())
	if err != nil {
		return nil, err
	}
	return &supplyv1.CheckLegalNameResponse{Match: ok}, nil
}
