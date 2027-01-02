package api

import (
	"context"

	"github.com/h2a26/go/gen/openapi/opsapi"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// Safety cases (OPS-FR-07, FSD Safety SAF-BR-08/12): trust-safety enforces who may do
// what (P1 resolve and clearing a flag need a safety lead); every change is audited here.

func caseView(c *safetyv1.Case) opsapi.SafetyCase {
	v := opsapi.SafetyCase{CaseId: c.GetCaseId(), Kind: c.GetKind(), Priority: int(c.GetPriority()), State: c.GetState(),
		TripId: bffkit.Opt(c.GetTripId()), SubjectRiderId: bffkit.Opt(c.GetSubjectRiderId()), SubjectDriverId: bffkit.Opt(c.GetSubjectDriverId()),
		Assignee: bffkit.Opt(c.GetAssignee()), OpenedAtMs: c.GetOpenedAtMs(), SlaAckByMs: c.GetSlaAckByMs(),
		SlaResolveByMs: c.GetSlaResolveByMs(), ResolutionCode: bffkit.Opt(c.GetResolutionCode()), ParamsVersion: bffkit.Opt(c.GetParamsVersion()),
		LegalHold: &[]bool{c.GetLegalHold()}[0]}
	for _, f := range []struct {
		dst **int64
		ms  int64
	}{{&v.AckedAtMs, c.GetAckedAtMs()}, {&v.ResolvedAtMs, c.GetResolvedAtMs()}, {&v.EscalatedAtMs, c.GetEscalatedAtMs()},
		{&v.PurgeAfterMs, c.GetPurgeAfterMs()}, {&v.PurgedAtMs, c.GetPurgedAtMs()}} {
		if f.ms > 0 {
			ms := f.ms
			*f.dst = &ms
		}
	}
	return v
}

func (a *API) ListSafetyCases(ctx context.Context, r opsapi.ListSafetyCasesRequestObject) (opsapi.ListSafetyCasesResponseObject, error) {
	req := &safetyv1.ListCasesRequest{}
	if s := r.Params.State; s != nil {
		req.State = string(*s)
	}
	if l := r.Params.Limit; l != nil {
		req.Limit = int32(*l) //nolint:gosec // the spec bounds it to 1..200
	}
	res, err := a.Safety.ListCases(ctx, req)
	if err != nil {
		return nil, err
	}
	out := opsapi.SafetyCaseList{Cases: []opsapi.SafetyCase{}}
	for _, c := range res.GetCases() {
		out.Cases = append(out.Cases, caseView(c))
	}
	return opsapi.ListSafetyCases200JSONResponse(out), nil
}

func (a *API) GetSafetyCase(ctx context.Context, r opsapi.GetSafetyCaseRequestObject) (opsapi.GetSafetyCaseResponseObject, error) {
	res, err := a.Safety.GetCase(ctx, &safetyv1.GetCaseRequest{CaseId: r.CaseId.String()})
	if err != nil {
		return nil, err
	}
	out := opsapi.SafetyCaseDetail{Case: caseView(res.GetCase()), Timeline: []opsapi.SafetyCaseEvent{}, Flags: []opsapi.SafetyFlag{}}
	for _, e := range res.GetTimeline() {
		out.Timeline = append(out.Timeline, opsapi.SafetyCaseEvent{Seq: int(e.GetSeq()), Type: e.GetType(), Actor: e.GetActor(),
			Text: bffkit.Opt(e.GetText()), AtMs: e.GetAtMs()})
	}
	for _, f := range res.GetFlags() {
		out.Flags = append(out.Flags, opsapi.SafetyFlag{FlagId: f.GetFlagId(), SubjectType: f.GetSubjectType(), SubjectId: f.GetSubjectId(),
			Flag: f.GetFlag(), Action: f.GetAction(), Reason: bffkit.Opt(f.GetReason()), Cleared: f.GetCleared(), ClearedBy: bffkit.Opt(f.GetClearedBy())})
	}
	return opsapi.GetSafetyCase200JSONResponse(out), nil
}

// caseAct audits one change to a case and returns the case as trust-safety left it. Note
// text stays in the case timeline, not in the audit record (SAF-BR-13: evidence lives in
// the case, under its retention).
func (a *API) caseAct(ctx context.Context, name, caseID, reason string, call func(ctx context.Context) (*safetyv1.Case, error)) (opsapi.SafetyCase, error) {
	var out *safetyv1.Case
	_, err := a.act(ctx, action{Name: name, SubjectType: "SAFETY_CASE", SubjectID: caseID, Reason: reason, CaseID: caseID},
		func(ctx context.Context) (map[string]string, error) {
			c, err := call(ctx)
			if err != nil {
				return nil, err
			}
			out = c
			return map[string]string{"state": c.GetState(), "assignee": c.GetAssignee()}, nil
		})
	if err != nil {
		return opsapi.SafetyCase{}, err
	}
	return caseView(out), nil
}

func (a *API) AssignSafetyCase(ctx context.Context, r opsapi.AssignSafetyCaseRequestObject) (opsapi.AssignSafetyCaseResponseObject, error) {
	id := r.CaseId.String()
	v, err := a.caseAct(ctx, "safety.case.assign", id, "", func(ctx context.Context) (*safetyv1.Case, error) {
		res, err := a.Safety.AssignCase(ctx, &safetyv1.AssignCaseRequest{CaseId: id, Assignee: bffkit.Val(r.Body.Assignee)})
		return res.GetCase(), err
	})
	if err != nil {
		return nil, err
	}
	return opsapi.AssignSafetyCase200JSONResponse(v), nil
}

func (a *API) AckSafetyCase(ctx context.Context, r opsapi.AckSafetyCaseRequestObject) (opsapi.AckSafetyCaseResponseObject, error) {
	id := r.CaseId.String()
	v, err := a.caseAct(ctx, "safety.case.ack", id, "", func(ctx context.Context) (*safetyv1.Case, error) {
		res, err := a.Safety.AckCase(ctx, &safetyv1.AckCaseRequest{CaseId: id})
		return res.GetCase(), err
	})
	if err != nil {
		return nil, err
	}
	return opsapi.AckSafetyCase200JSONResponse(v), nil
}

func (a *API) AddSafetyNote(ctx context.Context, r opsapi.AddSafetyNoteRequestObject) (opsapi.AddSafetyNoteResponseObject, error) {
	id := r.CaseId.String()
	v, err := a.caseAct(ctx, "safety.case.note", id, "", func(ctx context.Context) (*safetyv1.Case, error) {
		res, err := a.Safety.AddNote(ctx, &safetyv1.AddNoteRequest{CaseId: id, Text: r.Body.Text})
		return res.GetCase(), err
	})
	if err != nil {
		return nil, err
	}
	return opsapi.AddSafetyNote200JSONResponse(v), nil
}

func (a *API) ResolveSafetyCase(ctx context.Context, r opsapi.ResolveSafetyCaseRequestObject) (opsapi.ResolveSafetyCaseResponseObject, error) {
	id, b := r.CaseId.String(), r.Body
	v, err := a.caseAct(ctx, "safety.case.resolve", id, b.ResolutionCode, func(ctx context.Context) (*safetyv1.Case, error) {
		res, err := a.Safety.ResolveCase(ctx, &safetyv1.ResolveCaseRequest{CaseId: id, ResolutionCode: b.ResolutionCode,
			KeepSuspension: bffkit.Val(b.KeepSuspension)})
		return res.GetCase(), err
	})
	if err != nil {
		return nil, err
	}
	return opsapi.ResolveSafetyCase200JSONResponse(v), nil
}

func (a *API) TakeSafetyAction(ctx context.Context, r opsapi.TakeSafetyActionRequestObject) (opsapi.TakeSafetyActionResponseObject, error) {
	id, b := r.CaseId.String(), r.Body
	v, err := a.caseAct(ctx, "safety.case."+string(b.Action), id, b.Reason, func(ctx context.Context) (*safetyv1.Case, error) {
		res, err := a.Safety.TakeAction(ctx, &safetyv1.TakeActionRequest{CaseId: id, Action: string(b.Action), Reason: b.Reason})
		return res.GetCase(), err
	})
	if err != nil {
		return nil, err
	}
	return opsapi.TakeSafetyAction200JSONResponse(v), nil
}

func (a *API) ClearSafetyFlag(ctx context.Context, r opsapi.ClearSafetyFlagRequestObject) (opsapi.ClearSafetyFlagResponseObject, error) {
	id := r.FlagId.String()
	var out *safetyv1.Case
	_, err := a.act(ctx, action{Name: "safety.flag.clear", SubjectType: "RISK_FLAG", SubjectID: id, Reason: r.Body.Reason},
		func(ctx context.Context) (map[string]string, error) {
			res, err := a.Safety.ClearFlag(ctx, &safetyv1.ClearFlagRequest{FlagId: id, Reason: r.Body.Reason})
			if err != nil {
				return nil, err
			}
			out = res.GetCase()
			return map[string]string{"cleared": "true", "case_id": out.GetCaseId()}, nil
		})
	if err != nil {
		return nil, err
	}
	return opsapi.ClearSafetyFlag200JSONResponse(caseView(out)), nil
}
