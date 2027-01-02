package api

import (
	"context"

	"github.com/h2a26/go/gen/openapi/riderapi"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/bffkit"
)

// SearchPlaces is "Where to?" as the rider types (RID-FR-08, maps TSD §5.7).
func (a *API) SearchPlaces(ctx context.Context, r riderapi.SearchPlacesRequestObject) (riderapi.SearchPlacesResponseObject, error) {
	b := r.Body
	req := &mapsv1.AutocompleteRequest{RiderId: who(ctx).UserID, SessionToken: bffkit.Val(b.SessionId), Text: b.Text, Lang: bffkit.Val((*string)(b.Lang))}
	if b.Near != nil {
		req.Near = bffkit.LatLng(b.Near.Lat, b.Near.Lng)
	}
	res, err := a.Maps.Autocomplete(ctx, req)
	if err != nil {
		return nil, err
	}
	out := riderapi.SearchPlaces200JSONResponse{Own: myPlaces(res.GetOwn()), Places: make([]riderapi.Place, 0, len(res.GetPlaces()))}
	for _, p := range res.GetPlaces() {
		out.Places = append(out.Places, place(p))
	}
	if res.GetProviderUnavailable() {
		t := true
		out.SearchUnavailable = &t
	}
	return out, nil
}

// GetPlaceAt names a pin.
func (a *API) GetPlaceAt(ctx context.Context, r riderapi.GetPlaceAtRequestObject) (riderapi.GetPlaceAtResponseObject, error) {
	res, err := a.Maps.ReverseGeocode(ctx, &mapsv1.ReverseGeocodeRequest{
		Point: bffkit.LatLng(r.Body.Point.Lat, r.Body.Point.Lng), Lang: bffkit.Val((*string)(r.Body.Lang))})
	if err != nil {
		return nil, err
	}
	out := riderapi.GetPlaceAt200JSONResponse{}
	if res.GetPlace() != nil {
		p := place(res.GetPlace())
		out.Place = &p
	}
	return out, nil
}

func (a *API) ListMyPlaces(ctx context.Context, _ riderapi.ListMyPlacesRequestObject) (riderapi.ListMyPlacesResponseObject, error) {
	res, err := a.Maps.ListPlaces(ctx, &mapsv1.ListPlacesRequest{RiderId: who(ctx).UserID})
	if err != nil {
		return nil, err
	}
	return riderapi.ListMyPlaces200JSONResponse{Saved: myPlaces(res.GetSaved()), Recent: myPlaces(res.GetRecent())}, nil
}

func (a *API) SaveMyPlace(ctx context.Context, r riderapi.SaveMyPlaceRequestObject) (riderapi.SaveMyPlaceResponseObject, error) {
	b, p := r.Body, r.Body.Place
	res, err := a.Maps.SavePlace(ctx, &mapsv1.SavePlaceRequest{RiderId: who(ctx).UserID, Kind: string(b.Kind), Label: bffkit.Val(b.Label),
		Place: &mapsv1.Place{PlaceId: bffkit.Val(p.PlaceId), Name: p.Name, Address: p.Address, Category: p.Category,
			Point: bffkit.LatLng(p.Point.Lat, p.Point.Lng)}})
	if err != nil {
		return nil, err
	}
	return riderapi.SaveMyPlace200JSONResponse(myPlace(res.GetPlace())), nil
}

func (a *API) DeleteMyPlace(ctx context.Context, r riderapi.DeleteMyPlaceRequestObject) (riderapi.DeleteMyPlaceResponseObject, error) {
	if _, err := a.Maps.DeletePlace(ctx, &mapsv1.DeletePlaceRequest{RiderId: who(ctx).UserID, Id: r.PlaceId.String()}); err != nil {
		return nil, err
	}
	return riderapi.DeleteMyPlace204Response{}, nil
}

func place(p *mapsv1.Place) riderapi.Place {
	out := riderapi.Place{PlaceId: bffkit.Opt(p.GetPlaceId()), Name: p.GetName(), Address: p.GetAddress(),
		Point: latLng(p.GetPoint()), Category: p.GetCategory()}
	if d := int(p.GetDistanceM()); d > 0 {
		out.DistanceM = &d
	}
	return out
}

func myPlace(p *mapsv1.RiderPlace) riderapi.MyPlace {
	return riderapi.MyPlace{Id: p.GetId(), Kind: p.GetKind(), Label: bffkit.Opt(p.GetLabel()), Place: place(p.GetPlace())}
}

func myPlaces(ps []*mapsv1.RiderPlace) []riderapi.MyPlace {
	out := make([]riderapi.MyPlace, 0, len(ps))
	for _, p := range ps {
		out = append(out, myPlace(p))
	}
	return out
}
