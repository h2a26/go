package api

import (
	"context"

	"github.com/h2a26/go/gen/openapi/riderapi"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/bffkit"
)

// GetServiceTypes is the city's service-type catalog (SVC-FR-01, ADR-0020).
func (a *API) GetServiceTypes(ctx context.Context, r riderapi.GetServiceTypesRequestObject) (riderapi.GetServiceTypesResponseObject, error) {
	req := &pricingv1.GetCatalogRequest{}
	if r.Params.City != nil {
		req.City = *r.Params.City
	}
	if r.Params.Lang != nil {
		req.Language = string(*r.Params.Lang)
	}
	switch {
	case r.Params.Lat != nil && r.Params.Lng != nil:
		req.Point = bffkit.LatLng(*r.Params.Lat, *r.Params.Lng)
	case req.City == "":
		return nil, apperr.New(apperr.Invalid, "", "give city, or lat and lng")
	}
	res, err := a.Pricing.GetCatalog(ctx, req)
	if err != nil {
		return nil, err
	}
	out := riderapi.GetServiceTypes200JSONResponse{City: res.GetCity(), DefaultTier: res.GetDefaultTier(),
		CatalogVersion: res.GetCatalogVersion(), Types: []riderapi.ServiceType{}}
	for _, t := range res.GetTypes() {
		st := riderapi.ServiceType{Tier: t.GetTier(), Name: t.GetName(), Family: t.GetFamily(),
			Promise: t.GetPromise(), Seats: int(t.GetSeats()), LeadPictureKey: t.GetLeadPictureKey()}
		st.Pictured = make([]struct {
			Name       string `json:"name"`
			PictureKey string `json:"picture_key"`
		}, len(t.GetPicturedKeys()))
		for i, k := range t.GetPicturedKeys() {
			st.Pictured[i].PictureKey = k
			if i < len(t.GetPicturedNames()) {
				st.Pictured[i].Name = t.GetPicturedNames()[i]
			}
		}
		out.Types = append(out.Types, st)
	}
	return out, nil
}
