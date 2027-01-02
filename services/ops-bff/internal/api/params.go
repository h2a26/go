package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/h2a26/go/gen/openapi/opsapi"
	paramsv1 "github.com/h2a26/go/gen/rh/params/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// Parameter sets (ADR-0018). The owning service validates proposals and enforces
// four-eyes; ops-bff checks the role per route, audits every write before sending it,
// and forwards the staff member, who becomes the proposer or approver.

func (a *API) paramsOf(service string) (paramsv1.ParamsServiceClient, error) {
	c, ok := a.Params[service]
	if !ok || c == nil {
		return nil, problem(http.StatusNotFound, "PARAMS_SERVICE_UNKNOWN", "no parameter sets for "+service)
	}
	return c, nil
}

func scopeOf(s *opsapi.ParamScope) string {
	if s == nil {
		return ""
	}
	return *s
}

func (a *API) ListParamSets(ctx context.Context, r opsapi.ListParamSetsRequestObject) (opsapi.ListParamSetsResponseObject, error) {
	c, err := a.paramsOf(string(r.Service))
	if err != nil {
		return nil, err
	}
	res, err := c.ListSets(ctx, &paramsv1.ListSetsRequest{})
	if err != nil {
		return nil, err
	}
	out := opsapi.ListParamSets200JSONResponse{Sets: []opsapi.ParamSet{}}
	for _, s := range res.GetSets() {
		out.Sets = append(out.Sets, paramSet(s))
	}
	return out, nil
}

func (a *API) GetParamSet(ctx context.Context, r opsapi.GetParamSetRequestObject) (opsapi.GetParamSetResponseObject, error) {
	c, err := a.paramsOf(string(r.Service))
	if err != nil {
		return nil, err
	}
	res, err := c.GetSet(ctx, &paramsv1.GetSetRequest{Name: r.Name, Scope: scopeOf(r.Params.Scope), Version: r.Version})
	if err != nil {
		return nil, err
	}
	return opsapi.GetParamSet200JSONResponse(paramSet(res.GetSet())), nil
}

func (a *API) ProposeParamSet(ctx context.Context, r opsapi.ProposeParamSetRequestObject) (opsapi.ProposeParamSetResponseObject, error) {
	c, err := a.paramsOf(string(r.Service))
	if err != nil {
		return nil, err
	}
	b, scope := r.Body, scopeOf(r.Params.Scope)
	patch, err := json.Marshal(b.Patch)
	if err != nil || len(b.Patch) == 0 {
		return nil, problem(http.StatusUnprocessableEntity, "PARAMS_INVALID", "the patch must be a non-empty JSON object")
	}
	req := &paramsv1.ProposeRequest{Name: r.Name, Scope: scope, BodyJson: string(patch), Reason: b.Note}
	if b.ActivateAtMs != nil {
		req.ActivateAtMs = *b.ActivateAtMs
	}
	var out opsapi.ProposeParamSet200JSONResponse
	auditID, err := a.act(ctx, action{Name: "params.propose", SubjectType: "PARAM_SET",
		SubjectID: string(r.Service) + "/" + r.Name + "@" + scope, Note: b.Note, CaseID: caseID(b.CaseId)},
		func(ctx context.Context) (map[string]string, error) {
			res, err := c.Propose(ctx, req)
			if err != nil {
				return nil, err
			}
			out.Set = paramSet(res.GetSet())
			return map[string]string{"version_ref": res.GetSet().GetVersionRef(), "state": res.GetSet().GetState(),
				"patch": string(patch)}, nil
		})
	if err != nil {
		return nil, err
	}
	out.AuditId = auditID
	return out, nil
}

func (a *API) ApproveParamSet(ctx context.Context, r opsapi.ApproveParamSetRequestObject) (opsapi.ApproveParamSetResponseObject, error) {
	c, err := a.paramsOf(string(r.Service))
	if err != nil {
		return nil, err
	}
	scope := scopeOf(r.Params.Scope)
	var out opsapi.ApproveParamSet200JSONResponse
	auditID, err := a.act(ctx, action{Name: "params.approve", SubjectType: "PARAM_SET",
		SubjectID: string(r.Service) + "/" + r.Name + "@" + scope, Note: r.Body.Note, Before: a.activeRef(ctx, c, r.Name, scope)},
		func(ctx context.Context) (map[string]string, error) {
			res, err := c.Approve(ctx, &paramsv1.ApproveRequest{Name: r.Name, Scope: scope, Version: r.Version})
			if err != nil {
				return nil, err
			}
			out.Set = paramSet(res.GetSet())
			return map[string]string{"version_ref": res.GetSet().GetVersionRef(), "state": res.GetSet().GetState()}, nil
		})
	if err != nil {
		return nil, err
	}
	out.AuditId = auditID
	return out, nil
}

func (a *API) RejectParamSet(ctx context.Context, r opsapi.RejectParamSetRequestObject) (opsapi.RejectParamSetResponseObject, error) {
	c, err := a.paramsOf(string(r.Service))
	if err != nil {
		return nil, err
	}
	scope := scopeOf(r.Params.Scope)
	var out opsapi.RejectParamSet200JSONResponse
	auditID, err := a.act(ctx, action{Name: "params.reject", SubjectType: "PARAM_SET",
		SubjectID: string(r.Service) + "/" + r.Name + "@" + scope, Note: r.Body.Note},
		func(ctx context.Context) (map[string]string, error) {
			res, err := c.Reject(ctx, &paramsv1.RejectRequest{Name: r.Name, Scope: scope, Version: r.Version, Reason: r.Body.Note})
			if err != nil {
				return nil, err
			}
			out.Set = paramSet(res.GetSet())
			return map[string]string{"version_ref": res.GetSet().GetVersionRef(), "state": res.GetSet().GetState()}, nil
		})
	if err != nil {
		return nil, err
	}
	out.AuditId = auditID
	return out, nil
}

// activeRef is the version in force before an approval, for the audit record; best effort.
func (a *API) activeRef(ctx context.Context, c paramsv1.ParamsServiceClient, name, scope string) map[string]string {
	res, err := c.GetSet(ctx, &paramsv1.GetSetRequest{Name: name, Scope: scope})
	if err != nil {
		return nil
	}
	return map[string]string{"version_ref": res.GetSet().GetVersionRef()}
}

func paramSet(s *paramsv1.ParamSet) opsapi.ParamSet {
	out := opsapi.ParamSet{Name: s.GetName(), Scope: s.GetScope(), Version: s.GetVersion(), State: opsapi.ParamSetState(s.GetState()),
		VersionRef: s.GetVersionRef(), FourEyes: s.GetFourEyes(), ProposedBy: s.GetProposedBy(), ProposedAtMs: s.GetProposedAtMs(),
		Reason: bffkit.Opt(s.GetReason()), DecidedBy: bffkit.Opt(s.GetDecidedBy()), DecisionReason: bffkit.Opt(s.GetDecisionReason()),
		DecidedAtMs: bffkit.Opt(s.GetDecidedAtMs()), ActivateAtMs: bffkit.Opt(s.GetActivateAtMs()), ActivatedAtMs: bffkit.Opt(s.GetActivatedAtMs())}
	if v := s.GetBaseVersion(); v > 0 {
		out.BaseVersion = &v
	}
	if b := s.GetBodyJson(); b != "" {
		var body map[string]any
		if json.Unmarshal([]byte(b), &body) == nil {
			out.Body = &body
		}
	}
	return out
}
