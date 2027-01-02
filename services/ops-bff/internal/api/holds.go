package api

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/h2a26/go/gen/openapi/opsapi"
	safetyv1 "github.com/h2a26/go/gen/rh/safety/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// Evidence and legal holds (FSD Safety SAF-BR-13, trust-safety TSD §13.4): evidence reads
// are audited like writes; legal holds are the safety lead's.

func (a *API) GetSafetyEvidence(ctx context.Context, r opsapi.GetSafetyEvidenceRequestObject) (opsapi.GetSafetyEvidenceResponseObject, error) {
	id := r.CaseId.String()
	var res *safetyv1.GetCaseEvidenceResponse
	_, err := a.act(ctx, action{Name: "safety.evidence.read", SubjectType: "SAFETY_CASE", SubjectID: id, CaseID: id},
		func(ctx context.Context) (map[string]string, error) {
			var err error
			res, err = a.Safety.GetCaseEvidence(ctx, &safetyv1.GetCaseEvidenceRequest{CaseId: id})
			if err != nil {
				return nil, err
			}
			return map[string]string{"items": strconv.Itoa(len(res.GetItems()))}, nil
		})
	if err != nil {
		return nil, err
	}
	out := opsapi.SafetyEvidence{Items: []opsapi.SafetyEvidenceItem{}}
	if p := res.GetPurgedAtMs(); p > 0 {
		out.PurgedAtMs = &p
	}
	for _, it := range res.GetItems() {
		content := map[string]any{}
		if err := json.Unmarshal(it.GetContent(), &content); err != nil {
			return nil, err
		}
		out.Items = append(out.Items, opsapi.SafetyEvidenceItem{Seq: int(it.GetSeq()), Source: it.GetSource(), Phase: it.GetPhase(),
			Sha256: it.GetSha256(), SizeBytes: it.GetSizeBytes(), CapturedAtMs: it.GetCapturedAtMs(), Content: content})
	}
	return opsapi.GetSafetyEvidence200JSONResponse(out), nil
}

func holdView(h *safetyv1.LegalHold) opsapi.LegalHold {
	v := opsapi.LegalHold{HoldId: h.GetHoldId(), CaseId: h.GetCaseId(), Reason: h.GetReason(), AuthorityRef: bffkit.Opt(h.GetAuthorityRef()),
		PlacedBy: h.GetPlacedBy(), PlacedAtMs: h.GetPlacedAtMs(), ReviewByMs: h.GetReviewByMs(), LiftedBy: bffkit.Opt(h.GetLiftedBy())}
	if l := h.GetLiftedAtMs(); l > 0 {
		v.LiftedAtMs = &l
	}
	return v
}

// holdAct audits one change to a legal hold.
func (a *API) holdAct(ctx context.Context, name, subject, reason string, call func(ctx context.Context) (*safetyv1.LegalHold, error)) (opsapi.LegalHold, error) {
	var out *safetyv1.LegalHold
	_, err := a.act(ctx, action{Name: name, SubjectType: "LEGAL_HOLD", SubjectID: subject, Reason: reason},
		func(ctx context.Context) (map[string]string, error) {
			h, err := call(ctx)
			if err != nil {
				return nil, err
			}
			out = h
			return map[string]string{"hold_id": h.GetHoldId(), "case_id": h.GetCaseId()}, nil
		})
	if err != nil {
		return opsapi.LegalHold{}, err
	}
	return holdView(out), nil
}

func (a *API) PlaceLegalHold(ctx context.Context, r opsapi.PlaceLegalHoldRequestObject) (opsapi.PlaceLegalHoldResponseObject, error) {
	id, b := r.CaseId.String(), r.Body
	v, err := a.holdAct(ctx, "safety.hold.place", id, b.Reason, func(ctx context.Context) (*safetyv1.LegalHold, error) {
		res, err := a.Safety.PlaceLegalHold(ctx, &safetyv1.PlaceLegalHoldRequest{CaseId: id, Reason: b.Reason,
			AuthorityRef: bffkit.Val(b.AuthorityRef)})
		return res.GetHold(), err
	})
	if err != nil {
		return nil, err
	}
	return opsapi.PlaceLegalHold200JSONResponse(v), nil
}

func (a *API) RenewLegalHold(ctx context.Context, r opsapi.RenewLegalHoldRequestObject) (opsapi.RenewLegalHoldResponseObject, error) {
	id := r.HoldId.String()
	v, err := a.holdAct(ctx, "safety.hold.renew", id, r.Body.Reason, func(ctx context.Context) (*safetyv1.LegalHold, error) {
		res, err := a.Safety.RenewLegalHold(ctx, &safetyv1.RenewLegalHoldRequest{HoldId: id, Note: r.Body.Reason})
		return res.GetHold(), err
	})
	if err != nil {
		return nil, err
	}
	return opsapi.RenewLegalHold200JSONResponse(v), nil
}

func (a *API) LiftLegalHold(ctx context.Context, r opsapi.LiftLegalHoldRequestObject) (opsapi.LiftLegalHoldResponseObject, error) {
	id := r.HoldId.String()
	v, err := a.holdAct(ctx, "safety.hold.lift", id, r.Body.Reason, func(ctx context.Context) (*safetyv1.LegalHold, error) {
		res, err := a.Safety.LiftLegalHold(ctx, &safetyv1.LiftLegalHoldRequest{HoldId: id, Reason: r.Body.Reason})
		return res.GetHold(), err
	})
	if err != nil {
		return nil, err
	}
	return opsapi.LiftLegalHold200JSONResponse(v), nil
}

func (a *API) ListLegalHolds(ctx context.Context, r opsapi.ListLegalHoldsRequestObject) (opsapi.ListLegalHoldsResponseObject, error) {
	req := &safetyv1.ListLegalHoldsRequest{ReviewDue: bffkit.Val(r.Params.ReviewDue)}
	if c := r.Params.CaseId; c != nil {
		req.CaseId = c.String()
	}
	res, err := a.Safety.ListLegalHolds(ctx, req)
	if err != nil {
		return nil, err
	}
	out := opsapi.LegalHoldList{Holds: []opsapi.LegalHold{}}
	for _, h := range res.GetHolds() {
		out.Holds = append(out.Holds, holdView(h))
	}
	return opsapi.ListLegalHolds200JSONResponse(out), nil
}
