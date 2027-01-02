package api

import (
	"context"

	"github.com/h2a26/go/gen/openapi/opsapi"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// The disclosure log (FSD Safety SAF-BR-11, trust-safety TSD §13.8): the safety lead's, and
// every entry audited.

func dataRequestView(d *safetyv1.DataRequest) opsapi.DataRequest {
	v := opsapi.DataRequest{RequestId: d.GetRequestId(), Authority: d.GetAuthority(), Reference: d.GetReference(),
		Scope: d.GetScope(), CaseId: bffkit.Opt(d.GetCaseId()), Note: bffkit.Opt(d.GetNote()), ApprovedBy: d.GetApprovedBy(),
		CreatedAtMs: d.GetCreatedAtMs()}
	if t := d.GetDisclosedAtMs(); t > 0 {
		v.DisclosedAtMs = &t
	}
	return v
}

// dataAct audits one change to the log.
func (a *API) dataAct(ctx context.Context, name, subject, reason, caseID string, call func(ctx context.Context) (*safetyv1.DataRequest, error)) (opsapi.DataRequest, error) {
	var out *safetyv1.DataRequest
	_, err := a.act(ctx, action{Name: name, SubjectType: "DATA_REQUEST", SubjectID: subject, Reason: reason, CaseID: caseID},
		func(ctx context.Context) (map[string]string, error) {
			d, err := call(ctx)
			if err != nil {
				return nil, err
			}
			out = d
			return map[string]string{"request_id": d.GetRequestId()}, nil
		})
	if err != nil {
		return opsapi.DataRequest{}, err
	}
	return dataRequestView(out), nil
}

func (a *API) RecordDataRequest(ctx context.Context, r opsapi.RecordDataRequestRequestObject) (opsapi.RecordDataRequestResponseObject, error) {
	b := r.Body
	req := &safetyv1.RecordDataRequestRequest{Authority: b.Authority, Reference: b.Reference, Scope: b.Scope, Note: bffkit.Val(b.Note)}
	if b.CaseId != nil {
		req.CaseId = b.CaseId.String()
	}
	v, err := a.dataAct(ctx, "safety.data_request.record", b.Reference, b.Authority, req.CaseId,
		func(ctx context.Context) (*safetyv1.DataRequest, error) {
			res, err := a.Safety.RecordDataRequest(ctx, req)
			return res.GetRequest(), err
		})
	if err != nil {
		return nil, err
	}
	return opsapi.RecordDataRequest200JSONResponse(v), nil
}

func (a *API) MarkDisclosed(ctx context.Context, r opsapi.MarkDisclosedRequestObject) (opsapi.MarkDisclosedResponseObject, error) {
	id := r.RequestId.String()
	v, err := a.dataAct(ctx, "safety.data_request.disclosed", id, "", "", func(ctx context.Context) (*safetyv1.DataRequest, error) {
		res, err := a.Safety.MarkDisclosed(ctx, &safetyv1.MarkDisclosedRequest{RequestId: id})
		return res.GetRequest(), err
	})
	if err != nil {
		return nil, err
	}
	return opsapi.MarkDisclosed200JSONResponse(v), nil
}

func (a *API) ListDataRequests(ctx context.Context, _ opsapi.ListDataRequestsRequestObject) (opsapi.ListDataRequestsResponseObject, error) {
	res, err := a.Safety.ListDataRequests(ctx, &safetyv1.ListDataRequestsRequest{})
	if err != nil {
		return nil, err
	}
	out := opsapi.DataRequestList{Requests: []opsapi.DataRequest{}}
	for _, d := range res.GetRequests() {
		out.Requests = append(out.Requests, dataRequestView(d))
	}
	return opsapi.ListDataRequests200JSONResponse(out), nil
}
