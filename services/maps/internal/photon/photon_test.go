package photon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/h2a26/go/internal/geo"
)

const answer = `{"features":[
 {"properties":{"osm_type":"W","osm_id":7,"osm_key":"shop","osm_value":"mall","name":"Mid Valley Megamall","street":"Lingkaran Syed Putra","district":"Bangsar","city":"Kuala Lumpur","state":"Kuala Lumpur"},"geometry":{"coordinates":[101.6767,3.1177]}},
 {"properties":{"osm_type":"N","osm_id":8,"osm_key":"place","osm_value":"house","housenumber":"12","street":"Jalan Telawi","city":"Kuala Lumpur"},"geometry":{"coordinates":[101.67,3.13]}},
 {"properties":{"osm_type":"N","osm_id":10,"osm_key":"highway","osm_value":"bus_stop","name":"MID VALLEY Megamall"},"geometry":{"coordinates":[101.6768,3.1178]}},
 {"properties":{"osm_type":"N","osm_id":9,"osm_key":"place","osm_value":"house","housenumber":"5"},"geometry":{"coordinates":[101.67,3.13]}}]}`

func TestSearch(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + "?" + r.URL.RawQuery
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	ps, err := NewClient(srv.URL+"/", 1).Search(context.Background(), "双子塔 & co", &geo.Point{Lat: 3.139, Lng: 101.6869}, "zh", 5)
	if err != nil || len(ps) != 2 {
		t.Fatalf("%+v %v", ps, err)
	}
	want := Place{ID: "osm:way:7", Name: "Mid Valley Megamall", Address: "Lingkaran Syed Putra, Bangsar, Kuala Lumpur",
		Point: geo.Point{Lat: 3.1177, Lng: 101.6767}, Category: "SHOPPING"}
	if ps[0] != want {
		t.Errorf("%+v", ps[0])
	}
	if ps[1].Name != "12 Jalan Telawi" || ps[1].Address != "Kuala Lumpur" || ps[1].Category != "HOME" {
		t.Errorf("a house without a name: %+v", ps[1])
	}
	for _, s := range []string{"/api?", "lang=zh", "limit=10", "lat=3.139000", "lon=101.686900", "q=%E5%8F%8C%E5%AD%90%E5%A1%94+%26+co"} {
		if !strings.Contains(got, s) {
			t.Errorf("%s is not in %s", s, got)
		}
	}
}

func TestNothingNear(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"features":[]}`)) }))
	defer srv.Close()
	if p, err := NewClient(srv.URL, 1).At(context.Background(), geo.Point{Lat: 4, Lng: 108}, "en"); p != nil || err != nil {
		t.Fatalf("%+v %v", p, err)
	}
}

// Errors are logged, and what a rider searched for must not be.
func TestErrorsDoNotCarryTheSearch(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "cannot parse "+r.URL.RawQuery, http.StatusBadRequest)
	}))
	defer bad.Close()
	gone := httptest.NewServer(nil)
	gone.Close()
	for _, u := range []string{bad.URL, gone.URL} {
		_, err := NewClient(u, 1).Search(context.Background(), "secretclinic", &geo.Point{Lat: 3.139, Lng: 101.6869}, "en", 5)
		if err == nil || strings.Contains(err.Error(), "secretclinic") || strings.Contains(err.Error(), "3.139") {
			t.Errorf("%v", err)
		}
	}
}
