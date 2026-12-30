package api

import (
	"context"
	"encoding/hex"

	driverapi "github.com/h2a26/go/gen/openapi/driverapi"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
)

// Sign-up's papers, lesson and terms, and appeals (driver FSD DRV-BR-11 to 16).

func (a *API) ListDocumentKinds(ctx context.Context, _ driverapi.ListDocumentKindsRequestObject) (driverapi.ListDocumentKindsResponseObject, error) {
	res, err := a.Supply.ListDocumentKinds(ctx, &supplyv1.ListDocumentKindsRequest{})
	if err != nil {
		return nil, err
	}
	out := driverapi.ListDocumentKinds200JSONResponse{Kinds: make([]driverapi.DocumentKind, 0, len(res.GetKinds()))}
	for _, k := range res.GetKinds() {
		out.Kinds = append(out.Kinds, driverapi.DocumentKind{Kind: k.GetKind(), ForVehicle: k.GetForVehicle(), HasExpiry: k.GetHasExpiry(), Pages: k.GetPages()})
	}
	return out, nil
}

func (a *API) CreateUpload(ctx context.Context, r driverapi.CreateUploadRequestObject) (driverapi.CreateUploadResponseObject, error) {
	b := r.Body
	sum, err := hex.DecodeString(b.Sha256) // the spec allows only 64 hex digits
	if err != nil {
		return nil, err
	}
	req := &supplyv1.CreateUploadUrlRequest{DriverId: me(ctx).UserID, Kind: string(b.Kind), Page: string(b.Page), SizeBytes: b.SizeBytes, Sha256: sum}
	if b.VehicleId != nil {
		req.VehicleId = id(*b.VehicleId)
	}
	res, err := a.Supply.CreateUploadUrl(ctx, req)
	if err != nil {
		return nil, err
	}
	out := driverapi.CreateUpload201JSONResponse{UploadId: res.GetUploadId(), Url: res.GetUrl(), ExpiresAtMs: res.GetExpiresAtMs(),
		Headers: make([]driverapi.SignedHeader, 0, len(res.GetHeaders()))}
	for _, h := range res.GetHeaders() {
		out.Headers = append(out.Headers, driverapi.SignedHeader{Name: h.GetName(), Value: h.GetValue()})
	}
	return out, nil
}

func (a *API) GetTraining(ctx context.Context, r driverapi.GetTrainingRequestObject) (driverapi.GetTrainingResponseObject, error) {
	req := &supplyv1.GetTrainingRequest{}
	if r.Params.Lang != nil {
		req.Lang = string(*r.Params.Lang)
	}
	res, err := a.Supply.GetTraining(ctx, req)
	if err != nil {
		return nil, err
	}
	out := driverapi.GetTraining200JSONResponse{Version: res.GetVersion(), Lang: res.GetLang(),
		Lessons: make([]driverapi.Lesson, 0, len(res.GetLessons())), Questions: make([]driverapi.QuizQuestion, 0, len(res.GetQuestions()))}
	for _, l := range res.GetLessons() {
		out.Lessons = append(out.Lessons, driverapi.Lesson{Id: l.GetId(), Title: l.GetTitle(), Text: l.GetText(), Icon: opt(l.GetIcon())})
	}
	for _, q := range res.GetQuestions() {
		x := driverapi.QuizQuestion{Id: q.GetId(), Text: q.GetText(), RightOptionId: q.GetRightOptionId(), Why: q.GetWhy()}
		for _, o := range q.GetOptions() {
			x.Options = append(x.Options, driverapi.QuizOption{Id: o.GetId(), Text: o.GetText()})
		}
		out.Questions = append(out.Questions, x)
	}
	return out, nil
}

func (a *API) CompleteTraining(ctx context.Context, r driverapi.CompleteTrainingRequestObject) (driverapi.CompleteTrainingResponseObject, error) {
	req := &supplyv1.CompleteTrainingRequest{DriverId: me(ctx).UserID, Version: r.Body.Version}
	for _, x := range r.Body.Answers {
		req.Answers = append(req.Answers, &supplyv1.QuizAnswer{QuestionId: x.QuestionId, OptionId: x.OptionId})
	}
	res, err := a.Supply.CompleteTraining(ctx, req)
	if err != nil {
		return nil, err
	}
	return driverapi.CompleteTraining200JSONResponse(driver(res.GetDriver())), nil
}

func (a *API) GetTerms(ctx context.Context, r driverapi.GetTermsRequestObject) (driverapi.GetTermsResponseObject, error) {
	req := &supplyv1.GetTermsRequest{}
	if r.Params.Lang != nil {
		req.Lang = string(*r.Params.Lang)
	}
	res, err := a.Supply.GetTerms(ctx, req)
	if err != nil {
		return nil, err
	}
	out := driverapi.GetTerms200JSONResponse{Version: res.GetVersion(), Lang: res.GetLang(), Draft: res.GetDraft(),
		InShort: make([]driverapi.TermsPoint, 0, len(res.GetInShort())), Sections: make([]driverapi.TermsSection, 0, len(res.GetSections()))}
	for _, p := range res.GetInShort() {
		out.InShort = append(out.InShort, driverapi.TermsPoint{Title: p.GetTitle(), Text: p.GetText(), Icon: opt(p.GetIcon())})
	}
	for _, x := range res.GetSections() {
		out.Sections = append(out.Sections, driverapi.TermsSection{Title: x.GetTitle(), Text: x.GetText()})
	}
	return out, nil
}

func (a *API) SubmitAppeal(ctx context.Context, r driverapi.SubmitAppealRequestObject) (driverapi.SubmitAppealResponseObject, error) {
	res, err := a.Supply.SubmitAppeal(ctx, &supplyv1.SubmitAppealRequest{DriverId: me(ctx).UserID, ActionId: id(r.Body.ActionId), Text: str(r.Body.Text)})
	if err != nil {
		return nil, err
	}
	return driverapi.SubmitAppeal201JSONResponse(driver(res.GetDriver())), nil
}

func openAction(x *supplyv1.DriverAction) driverapi.OpenAction {
	out := driverapi.OpenAction{ActionId: x.GetActionId(), Action: x.GetAction(), ReasonCode: opt(x.GetReasonCode()),
		EvidenceCategory: opt(x.GetEvidenceCategory()), AtMs: optMs(x.GetAtMs()), AppealUntilMs: optMs(x.GetAppealUntilMs())}
	if p := x.GetAppeal(); p != nil {
		out.Appeal = &driverapi.AppealStatus{State: p.GetState(), CreatedAtMs: p.GetCreatedAtMs(), DecidedAtMs: optMs(p.GetDecidedAtMs())}
	}
	return out
}

// optMs leaves out a time that is not set.
func optMs(v int64) *int64 {
	if v <= 0 {
		return nil
	}
	return &v
}
