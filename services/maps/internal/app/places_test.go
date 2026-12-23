package app

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/services/maps/internal/photon"
)

const rider = "0b6f3c1e-2a4d-4f8e-9c7a-5d1e2f3a4b5c"

type index struct {
	places []photon.Place
	err    error
	lang   string
}

func (i *index) Search(_ context.Context, _ string, _ *geo.Point, lang string, _ int) ([]photon.Place, error) {
	i.lang = lang
	return i.places, i.err
}

func (i *index) At(context.Context, geo.Point, string) (*photon.Place, error) {
	if len(i.places) == 0 {
		return nil, i.err
	}
	return &i.places[0], i.err
}

type ownPlaces struct {
	list  []RiderPlace
	err   error
	saved RiderPlace
}

func (o *ownPlaces) RiderPlaces(context.Context, uuid.UUID) ([]RiderPlace, error) {
	return o.list, o.err
}
func (o *ownPlaces) SaveRiderPlace(_ context.Context, _ uuid.UUID, p RiderPlace, _, _ int) (RiderPlace, error) {
	o.saved = p
	return p, o.err
}
func (o *ownPlaces) DeleteRiderPlace(context.Context, uuid.UUID, uuid.UUID) error { return o.err }

func placesService(t *testing.T, i *index, o *ownPlaces) *Service {
	s, _ := newService(fakeValhalla(t), offPeak, nil)
	s.Search, s.Places = i, o
	return s
}

func TestAutocompleteOwnPlacesFirstAndOnce(t *testing.T) {
	mall := photon.Place{ID: "osm:way:7", Name: "Mid Valley Megamall", Point: klcc, Category: "SHOPPING"}
	i := &index{places: []photon.Place{mall, {ID: "osm:node:8", Name: "Mid Valley KTM", Point: merdeka}}}
	o := &ownPlaces{list: []RiderPlace{
		{ID: uuid.New(), Kind: KindHome, Name: "Jalan Telawi", Point: merdeka},
		{ID: uuid.New(), Kind: KindCustom, Label: "Gym", PlaceID: mall.ID, Name: mall.Name, Point: klcc},
		{ID: uuid.New(), Kind: KindRecent, PlaceID: mall.ID, Name: mall.Name, Point: klcc},
	}}
	s := placesService(t, i, o)
	r, err := s.Autocomplete(context.Background(), &mapsv1.AutocompleteRequest{RiderId: rider, Text: "  mid   VAL ", Near: ll(merdeka), Lang: "ms"})
	if err != nil || i.lang != "ms" {
		t.Fatal(err, i.lang)
	}
	if len(r.Own) != 1 || r.Own[0].Label != "Gym" || r.Own[0].Place.DistanceM < 3000 {
		t.Errorf("own: %v", r.Own)
	}
	if len(r.Places) != 1 || r.Places[0].Name != "Mid Valley KTM" {
		t.Errorf("places: %v", r.Places)
	}
}

func TestAutocompleteWhenAPartIsDown(t *testing.T) {
	o := &ownPlaces{list: []RiderPlace{{ID: uuid.New(), Kind: KindHome, Name: "Jalan Telawi", Point: merdeka}}}
	s := placesService(t, &index{err: errors.New("down")}, o)
	r, err := s.Autocomplete(context.Background(), &mapsv1.AutocompleteRequest{RiderId: rider, Text: "home"})
	if err != nil || !r.ProviderUnavailable || len(r.Own) != 1 {
		t.Fatalf("no index: %v %v", r, err)
	}
	s = placesService(t, &index{places: []photon.Place{{ID: "osm:node:1", Name: "Homestay", Point: klcc}}}, &ownPlaces{err: errors.New("down")})
	r, err = s.Autocomplete(context.Background(), &mapsv1.AutocompleteRequest{RiderId: rider, Text: "home"})
	if err != nil || r.ProviderUnavailable || len(r.Places) != 1 {
		t.Fatalf("no database: %v %v", r, err)
	}
}

func TestMatches(t *testing.T) {
	p := RiderPlace{Kind: KindCustom, Label: "Mak's house", Name: "柏威年广场 Pavilion", Address: "Jalan Bukit Bintang"}
	for text, want := range map[string]bool{"mak": true, "bint pav": true, "广场": true, "avilion": false, "house kl": false, "custom": false} {
		if matches(p, text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}

func TestReverseGeocode(t *testing.T) {
	s := placesService(t, &index{}, &ownPlaces{})
	if r, err := s.ReverseGeocode(context.Background(), &mapsv1.ReverseGeocodeRequest{Point: ll(klcc)}); err != nil || r.Place != nil {
		t.Fatalf("nothing near: %v %v", r, err)
	}
	s = placesService(t, &index{err: errors.New("down")}, &ownPlaces{})
	if _, err := s.ReverseGeocode(context.Background(), &mapsv1.ReverseGeocodeRequest{Point: ll(klcc)}); apperr.ReasonOf(err) != ReasonProviderUnavailable {
		t.Fatal(err)
	}
}

func TestSavePlaceChecksItsInput(t *testing.T) {
	o := &ownPlaces{}
	s := placesService(t, &index{}, o)
	ok := &mapsv1.Place{Name: "Destination", Point: ll(klcc)}
	for name, r := range map[string]*mapsv1.SavePlaceRequest{
		"no label": {RiderId: rider, Kind: KindCustom, Place: ok}, "kind": {RiderId: rider, Kind: "GYM", Place: ok},
		"no name":  {RiderId: rider, Kind: KindHome, Place: &mapsv1.Place{Point: ll(klcc)}},
		"no point": {RiderId: rider, Kind: KindHome, Place: &mapsv1.Place{Name: "x"}}, "no place": {RiderId: rider, Kind: KindHome},
		"rider": {RiderId: "me", Kind: KindHome, Place: ok},
	} {
		if _, err := s.SavePlace(context.Background(), r); apperr.KindOf(err) != apperr.Invalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	r, err := s.SavePlace(context.Background(), &mapsv1.SavePlaceRequest{RiderId: rider, Kind: KindHome, Label: "ignored", Place: ok})
	if err != nil || r.Place.Label != "" || o.saved.Category != "OTHER" || !o.saved.LastUsedAt.Equal(offPeak) {
		t.Fatalf("%v %v", r, err)
	}
}
