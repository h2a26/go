package grpcapi

import (
	"context"

	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/driver-supply/internal/app"
	"github.com/h2a26/go/services/driver-supply/internal/domain"
)

// Photos of papers, the lesson and the terms, appeals and refusals (TSD §5.8 to §5.10).

func (s *Server) ListDocumentKinds(context.Context, *supplyv1.ListDocumentKindsRequest) (*supplyv1.ListDocumentKindsResponse, error) {
	out := &supplyv1.ListDocumentKindsResponse{}
	for _, k := range domain.Kinds() {
		out.Kinds = append(out.Kinds, &supplyv1.DocumentKind{Kind: string(k), ForVehicle: k.ForVehicle(), HasExpiry: k.Tracked(), Pages: k.Pages()})
	}
	return out, nil
}

func (s *Server) CreateUploadUrl(ctx context.Context, r *supplyv1.CreateUploadUrlRequest) (*supplyv1.CreateUploadUrlResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	if r.GetVehicleId() != "" {
		if err := isUUID("vehicle_id", r.GetVehicleId()); err != nil {
			return nil, err
		}
	}
	id, u, err := s.App.CreateUpload(ctx, app.NewUpload{DriverID: r.GetDriverId(), VehicleID: r.GetVehicleId(),
		Kind: domain.DocKind(r.GetKind()), Page: r.GetPage(), Size: r.GetSizeBytes(), SHA256: r.GetSha256()})
	if err != nil {
		return nil, err
	}
	out := &supplyv1.CreateUploadUrlResponse{UploadId: id, Url: u.URL, ExpiresAtMs: ms(u.ExpiresAt)}
	for _, h := range u.Headers {
		out.Headers = append(out.Headers, &supplyv1.SignedHeader{Name: h[0], Value: h[1]})
	}
	return out, nil
}

func (s *Server) GetDocumentPhotos(ctx context.Context, r *supplyv1.GetDocumentPhotosRequest) (*supplyv1.GetDocumentPhotosResponse, error) {
	if err := isUUID("document_id", r.GetDocumentId()); err != nil {
		return nil, err
	}
	driverID, links, err := s.App.DocumentPhotos(ctx, r.GetDocumentId())
	if err != nil {
		return nil, err
	}
	out := &supplyv1.GetDocumentPhotosResponse{DriverId: driverID}
	for _, l := range links {
		out.Photos = append(out.Photos, &supplyv1.DocumentPhoto{Page: l.Page, Url: l.URL.URL})
		out.ExpiresAtMs = ms(l.URL.ExpiresAt)
	}
	return out, nil
}

func (s *Server) GetTraining(_ context.Context, r *supplyv1.GetTrainingRequest) (*supplyv1.GetTrainingResponse, error) {
	t, err := s.App.Training(r.GetLang())
	if err != nil {
		return nil, err
	}
	out := &supplyv1.GetTrainingResponse{Version: t.Version, Lang: t.Lang}
	for _, l := range t.Lessons {
		out.Lessons = append(out.Lessons, &supplyv1.Lesson{Id: l.ID, Title: l.Title, Text: l.Text, Icon: l.Icon})
	}
	for _, q := range t.Questions {
		m := &supplyv1.QuizQuestion{Id: q.ID, Text: q.Text, RightOptionId: q.Right, Why: q.Why}
		for _, o := range q.Options {
			m.Options = append(m.Options, &supplyv1.QuizOption{Id: o.ID, Text: o.Text})
		}
		out.Questions = append(out.Questions, m)
	}
	return out, nil
}

func (s *Server) GetTerms(_ context.Context, r *supplyv1.GetTermsRequest) (*supplyv1.GetTermsResponse, error) {
	t, err := s.App.Terms(r.GetLang())
	if err != nil {
		return nil, err
	}
	out := &supplyv1.GetTermsResponse{Version: t.Version, Lang: t.Lang, Draft: t.Draft}
	for _, p := range t.InShort {
		out.InShort = append(out.InShort, &supplyv1.TermsPoint{Title: p.Title, Text: p.Text, Icon: p.Icon})
	}
	for _, x := range t.Sections {
		out.Sections = append(out.Sections, &supplyv1.TermsSection{Title: x.Title, Text: x.Text})
	}
	return out, nil
}

func (s *Server) SubmitAppeal(ctx context.Context, r *supplyv1.SubmitAppealRequest) (*supplyv1.SubmitAppealResponse, error) {
	if err := self(ctx, r.GetDriverId()); err != nil {
		return nil, err
	}
	if err := isUUID("action_id", r.GetActionId()); err != nil {
		return nil, err
	}
	v, err := s.App.SubmitAppeal(ctx, r.GetDriverId(), r.GetActionId(), r.GetText())
	if err != nil {
		return nil, err
	}
	return &supplyv1.SubmitAppealResponse{Driver: driverMsg(v)}, nil
}

func (s *Server) ListAppeals(ctx context.Context, r *supplyv1.ListAppealsRequest) (*supplyv1.ListAppealsResponse, error) {
	limit := int(r.GetLimit())
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.App.ListAppeals(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := &supplyv1.ListAppealsResponse{}
	for _, o := range rows {
		out.Appeals = append(out.Appeals, &supplyv1.Appeal{AppealId: o.Appeal.ID, DriverId: o.Appeal.DriverID, State: string(o.Appeal.State),
			Text: o.Text, Action: actionMsg(o.Action), ActionActor: o.Action.Actor, CreatedAtMs: ms(o.Appeal.CreatedAt)})
	}
	return out, nil
}

func (s *Server) DecideAppeal(ctx context.Context, r *supplyv1.DecideAppealRequest) (*supplyv1.DecideAppealResponse, error) {
	if err := isUUID("appeal_id", r.GetAppealId()); err != nil {
		return nil, err
	}
	a, st, err := s.App.DecideAppeal(ctx, app.Decision{AppealID: r.GetAppealId(), Uphold: r.GetUphold(), Note: r.GetNote(), Actor: r.GetActor()})
	if err != nil {
		return nil, err
	}
	return &supplyv1.DecideAppealResponse{State: string(a.State), DriverId: a.DriverID, DriverStatus: string(st)}, nil
}

func (s *Server) RejectDriver(ctx context.Context, r *supplyv1.RejectDriverRequest) (*supplyv1.RejectDriverResponse, error) {
	if err := isUUID("driver_id", r.GetDriverId()); err != nil {
		return nil, err
	}
	if r.GetActor() == "" {
		return nil, apperr.New(apperr.Invalid, "", "actor is required")
	}
	a, err := s.App.RejectDriver(ctx, app.ActionRequest{DriverID: r.GetDriverId(), Reason: r.GetReasonCode(),
		Evidence: r.GetEvidenceCategory(), Actor: r.GetActor()})
	if err != nil {
		return nil, err
	}
	return &supplyv1.RejectDriverResponse{Action: actionMsg(a), DriverStatus: string(domain.Rejected)}, nil
}
