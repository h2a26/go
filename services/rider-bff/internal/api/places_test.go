package api

import (
	"context"
	"testing"

	"google.golang.org/grpc"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
)

type fakeMaps struct {
	mapsv1.MapsServiceClient
	search  *mapsv1.AutocompleteRequest
	save    *mapsv1.SavePlaceRequest
	deleted *mapsv1.DeletePlaceRequest
	down    bool
}

const homeID = "0b6f3c1e-2a4d-4f8e-9c7a-5d1e2f3a4b5c"

var (
	mall = &mapsv1.Place{PlaceId: "osm:way:7", Name: "Mid Valley Megamall", Address: "Kuala Lumpur", Category: "SHOPPING",
		Point: &commonv1.LatLng{LatE7: 31177000, LngE7: 1016767000}, DistanceM: 2500}
	home = &mapsv1.RiderPlace{Id: homeID, Kind: "HOME", Place: &mapsv1.Place{Name: "Destination", Category: "OTHER",
		Point: &commonv1.LatLng{LatE7: 31390000, LngE7: 1016869000}}}
)

func (f *fakeMaps) Autocomplete(_ context.Context, r *mapsv1.AutocompleteRequest, _ ...grpc.CallOption) (*mapsv1.AutocompleteResponse, error) {
	f.search = r
	if f.down {
		return &mapsv1.AutocompleteResponse{Own: []*mapsv1.RiderPlace{home}, ProviderUnavailable: true}, nil
	}
	return &mapsv1.AutocompleteResponse{Places: []*mapsv1.Place{mall}}, nil
}

func (f *fakeMaps) ReverseGeocode(context.Context, *mapsv1.ReverseGeocodeRequest, ...grpc.CallOption) (*mapsv1.ReverseGeocodeResponse, error) {
	return &mapsv1.ReverseGeocodeResponse{}, nil
}

func (f *fakeMaps) SavePlace(_ context.Context, r *mapsv1.SavePlaceRequest, _ ...grpc.CallOption) (*mapsv1.SavePlaceResponse, error) {
	f.save = r
	return &mapsv1.SavePlaceResponse{Place: home}, nil
}

func (f *fakeMaps) DeletePlace(_ context.Context, r *mapsv1.DeletePlaceRequest, _ ...grpc.CallOption) (*mapsv1.DeletePlaceResponse, error) {
	f.deleted = r
	return &mapsv1.DeletePlaceResponse{}, nil
}

func TestSearchPlaces(t *testing.T) {
	e := newEnv(t)
	res, m := e.do(t, "POST", "/v1/places/search", "r1", `{"text":"mid val","near":{"lat":3.139,"lng":101.6869},"lang":"ms"}`)
	if res.Code != 200 || len(m["own"].([]any)) != 0 || m["search_unavailable"] != nil {
		t.Fatalf("%d %v", res.Code, m)
	}
	p := m["places"].([]any)[0].(map[string]any)
	if p["place_id"] != "osm:way:7" || p["distance_m"] != 2500.0 || p["point"].(map[string]any)["lat"] != 3.1177 {
		t.Errorf("%v", p)
	}
	if r := e.maps.search; r.RiderId != "r1" || r.Lang != "ms" || r.Near.GetLatE7() != 31390000 {
		t.Errorf("%v", r)
	}
	e.maps.down = true
	if res, m = e.do(t, "POST", "/v1/places/search", "r1", `{"text":"home"}`); res.Code != 200 || m["search_unavailable"] != true || len(m["own"].([]any)) != 1 {
		t.Errorf("%d %v", res.Code, m)
	}
	if res, _ = e.do(t, "POST", "/v1/places/search", "", `{"text":"home"}`); res.Code != 401 {
		t.Errorf("signed out: %d", res.Code)
	}
}

func TestOwnPlacesBelongToTheTokensRider(t *testing.T) {
	e := newEnv(t)
	res, m := e.do(t, "POST", "/v1/me/places", "r1", `{"kind":"HOME","place":{"name":"Destination","address":"","category":"OTHER","point":{"lat":3.139,"lng":101.6869}}}`)
	if res.Code != 200 || m["id"] != homeID || e.maps.save.RiderId != "r1" || e.maps.save.Place.GetName() != "Destination" {
		t.Fatalf("%d %v", res.Code, m)
	}
	if res, _ = e.do(t, "DELETE", "/v1/me/places/"+homeID, "r1", ""); res.Code != 204 || e.maps.deleted.RiderId != "r1" || e.maps.deleted.Id != homeID {
		t.Fatalf("%d %v", res.Code, e.maps.deleted)
	}
}

func TestNothingAtThePin(t *testing.T) {
	if res, m := newEnv(t).do(t, "POST", "/v1/places/at", "r1", `{"point":{"lat":3.139,"lng":101.6869}}`); res.Code != 200 || len(m) != 0 {
		t.Fatalf("%d %v", res.Code, m)
	}
}
