package api

import (
	"context"

	opsapi "github.com/h2a26/go/gen/openapi/opsapi"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// Papers' photos, refusals and appeals (driver FSD DRV-BR-11, 13, 14).

// GetDocumentPhotos is audited like a write: without the record no link is made.
func (a *API) GetDocumentPhotos(ctx context.Context, r opsapi.GetDocumentPhotosRequestObject) (opsapi.GetDocumentPhotosResponseObject, error) {
	id := r.DocumentId.String()
	out := opsapi.GetDocumentPhotos200JSONResponse{Photos: []opsapi.DocumentPhoto{}}
	auditID, err := a.act(ctx, action{Name: "document.view_photos", SubjectType: "DOCUMENT", SubjectID: id},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Supply.GetDocumentPhotos(ctx, &supplyv1.GetDocumentPhotosRequest{DocumentId: id})
			if err != nil {
				return nil, err
			}
			for _, p := range res.GetPhotos() {
				out.Photos = append(out.Photos, opsapi.DocumentPhoto{Page: p.GetPage(), Url: p.GetUrl()})
			}
			out.ExpiresAtMs = res.GetExpiresAtMs()
			return map[string]string{"driver_id": res.GetDriverId()}, nil // never the links
		})
	if err != nil {
		return nil, err
	}
	out.AuditId = auditID
	return out, nil
}

func (a *API) RejectDriver(ctx context.Context, r opsapi.RejectDriverRequestObject) (opsapi.RejectDriverResponseObject, error) {
	id, b := r.DriverId.String(), r.Body
	var out opsapi.RejectDriver200JSONResponse
	auditID, err := a.act(ctx, action{Name: "driver.reject", SubjectType: "DRIVER", SubjectID: id, Reason: string(b.ReasonCode),
		Note: b.Note, CaseID: caseID(b.CaseId), Before: a.driverBefore(ctx, id)}, func(ctx context.Context) (map[string]string, error) {
		res, err := a.Supply.RejectDriver(ctx, &supplyv1.RejectDriverRequest{DriverId: id, ReasonCode: string(b.ReasonCode),
			EvidenceCategory: string(b.EvidenceCategory), Actor: staffID(ctx)})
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

func (a *API) ListAppeals(ctx context.Context, r opsapi.ListAppealsRequestObject) (opsapi.ListAppealsResponseObject, error) {
	req := &supplyv1.ListAppealsRequest{}
	if r.Params.Limit != nil {
		req.Limit = int32(*r.Params.Limit)
	}
	res, err := a.Supply.ListAppeals(ctx, req)
	if err != nil {
		return nil, err
	}
	out := opsapi.ListAppeals200JSONResponse{Appeals: make([]opsapi.Appeal, 0, len(res.GetAppeals()))}
	for _, p := range res.GetAppeals() {
		x := p.GetAction()
		out.Appeals = append(out.Appeals, opsapi.Appeal{AppealId: p.GetAppealId(), DriverId: p.GetDriverId(), Text: bffkit.Opt(p.GetText()),
			ActionId: x.GetActionId(), Action: x.GetAction(), ReasonCode: x.GetReasonCode(), EvidenceCategory: bffkit.Opt(x.GetEvidenceCategory()),
			CaseId: bffkit.Opt(x.GetCaseId()), ActionActor: p.GetActionActor(), AtMs: x.GetAtMs(), CreatedAtMs: p.GetCreatedAtMs()})
	}
	return out, nil
}

func (a *API) DecideAppeal(ctx context.Context, r opsapi.DecideAppealRequestObject) (opsapi.DecideAppealResponseObject, error) {
	id, b := r.AppealId.String(), r.Body
	name := "appeal.refuse"
	if b.Uphold {
		name = "appeal.uphold"
	}
	var out opsapi.DecideAppeal200JSONResponse
	auditID, err := a.act(ctx, action{Name: name, SubjectType: "APPEAL", SubjectID: id, Note: b.Note},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Supply.DecideAppeal(ctx, &supplyv1.DecideAppealRequest{AppealId: id, Uphold: b.Uphold, Note: b.Note, Actor: staffID(ctx)})
			if err != nil {
				return nil, err
			}
			out.DriverStatus = bffkit.Opt(res.GetDriverStatus())
			return map[string]string{"state": res.GetState(), "driver_id": res.GetDriverId(), "status": res.GetDriverStatus()}, nil
		})
	if err != nil {
		return nil, err
	}
	out.AuditId = auditID
	return out, nil
}
