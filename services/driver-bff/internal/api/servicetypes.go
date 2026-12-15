package api

import (
	"context"
	"net/http"

	"github.com/h2a26/go/gen/openapi/driverapi"
	supplyv1 "github.com/h2a26/go/gen/rh/driversupply/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/bffkit"
	"github.com/h2a26/go/internal/carpics"
)

// Service types (SVC FSD, ADR-0020): driver-supply says which the driver holds; pricing's
// catalog gives the names the driver reads.

// city is the driver's city from the token, else their profile.
func (a *API) city(ctx context.Context) (string, error) {
	if c := me(ctx).City; c != "" {
		return c, nil
	}
	d, err := a.Supply.GetDriver(ctx, &supplyv1.GetDriverRequest{DriverId: me(ctx).UserID})
	if err != nil {
		return "", err
	}
	if c := d.GetDriver().GetCity(); c != "" {
		return c, nil
	}
	return "", bffkit.NewProblem(Domain, http.StatusConflict, "PROFILE_INCOMPLETE", "set your city first")
}

func (a *API) GetMyServiceTypes(ctx context.Context, r driverapi.GetMyServiceTypesRequestObject) (driverapi.GetMyServiceTypesResponseObject, error) {
	res, err := a.Supply.GetServiceTypes(ctx, &supplyv1.GetServiceTypesRequest{DriverId: me(ctx).UserID})
	if err != nil {
		return nil, err
	}
	out, err := a.serviceTypes(ctx, res, string(deref(r.Params.Lang)))
	return driverapi.GetMyServiceTypes200JSONResponse(out), err
}

func (a *API) SwitchServiceType(ctx context.Context, r driverapi.SwitchServiceTypeRequestObject) (driverapi.SwitchServiceTypeResponseObject, error) {
	res, err := a.Supply.SetServiceTypeOff(ctx, &supplyv1.SetServiceTypeOffRequest{DriverId: me(ctx).UserID,
		Tier: r.Tier, Off: r.Body.Off})
	if err != nil {
		return nil, err
	}
	out, err := a.serviceTypes(ctx, res.GetServiceTypes(), string(deref(r.Params.Lang)))
	return driverapi.SwitchServiceType200JSONResponse(out), err
}

// serviceTypes lists the types in the city's catalog order with their names. A type the
// city does not offer is left out; if the catalog cannot be read, the IDs stand in.
func (a *API) serviceTypes(ctx context.Context, res *supplyv1.GetServiceTypesResponse, lang string) (driverapi.DriverServiceTypes, error) {
	out := driverapi.DriverServiceTypes{NextCheckAtMs: res.GetNextCheckAtMs(), RulesVersion: res.GetRulesVersion(),
		Types: []driverapi.DriverServiceType{}}
	city, err := a.city(ctx)
	if err != nil {
		return out, err
	}
	cat, err := a.Pricing.GetCatalog(ctx, &pricingv1.GetCatalogRequest{City: city, Language: lang})
	if err != nil {
		return out, err
	}
	rows := map[string]*supplyv1.DriverServiceType{}
	for _, t := range res.GetTypes() {
		rows[t.GetTier()] = t
	}
	for _, d := range cat.GetTypes() {
		t, ok := rows[d.GetTier()]
		if !ok {
			continue
		}
		x := driverapi.DriverServiceType{Tier: t.GetTier(), Name: d.GetName(), Promise: opt(d.GetPromise()),
			LeadPictureKey: opt(d.GetLeadPictureKey()), Held: t.GetHeld(), SwitchedOff: t.GetSwitchedOff(),
			CanSwitchOff: t.GetCanSwitchOff()}
		x.Failing = make([]struct {
			Actual string                                 `json:"actual"`
			Needed string                                 `json:"needed"`
			Rule   driverapi.DriverServiceTypeFailingRule `json:"rule"`
		}, 0, len(t.GetFailing()))
		for _, f := range t.GetFailing() {
			x.Failing = append(x.Failing, struct {
				Actual string                                 `json:"actual"`
				Needed string                                 `json:"needed"`
				Rule   driverapi.DriverServiceTypeFailingRule `json:"rule"`
			}{f.GetActual(), f.GetNeeded(), driverapi.DriverServiceTypeFailingRule(f.GetRule())})
		}
		out.Types = append(out.Types, x)
	}
	return out, nil
}

func (a *API) SearchVehicleModels(ctx context.Context, r driverapi.SearchVehicleModelsRequestObject) (driverapi.SearchVehicleModelsResponseObject, error) {
	req := &supplyv1.SearchVehicleModelsRequest{Query: deref(r.Params.Q)}
	if r.Params.Limit != nil {
		req.Limit = int32(*r.Params.Limit)
	}
	res, err := a.Supply.SearchVehicleModels(ctx, req)
	if err != nil {
		return nil, err
	}
	out := driverapi.SearchVehicleModels200JSONResponse{Models: []driverapi.VehicleModel{}}
	for _, m := range res.GetModels() {
		seats := make([]int, 0, len(m.GetSeatOptions()))
		for _, n := range m.GetSeatOptions() {
			seats = append(seats, int(n))
		}
		out.Models = append(out.Models, driverapi.VehicleModel{ModelId: m.GetModelId(), Make: m.GetMake(), Model: m.GetModel(),
			Body: driverapi.VehicleModelBody(m.GetBody()), SeatOptions: seats,
			PictureKey: carpics.For(m.GetModelId(), m.GetHasPicture(), m.GetBody())})
	}
	return out, nil
}

func (a *API) ListColours(ctx context.Context, _ driverapi.ListColoursRequestObject) (driverapi.ListColoursResponseObject, error) {
	res, err := a.Supply.ListColours(ctx, &supplyv1.ListColoursRequest{})
	if err != nil {
		return nil, err
	}
	return driverapi.ListColours200JSONResponse{Colours: res.GetColours()}, nil
}

func deref[T ~string](p *T) T {
	if p == nil {
		return ""
	}
	return *p
}
