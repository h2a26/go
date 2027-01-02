package photon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
		Street: "Lingkaran Syed Putra", Area: "Bangsar", Point: geo.Point{Lat: 3.1177, Lng: 101.6767}, Category: "SHOPPING"}
	if ps[0] != want {
		t.Errorf("%+v", ps[0])
	}
	if ps[1].Name != "12 Jalan Telawi" || ps[1].Address != "Kuala Lumpur" || ps[1].Category != "HOME" || ps[1].Street != "" || ps[1].Area != "Kuala Lumpur" {
		t.Errorf("a house without a name: %+v", ps[1])
	}
	for _, s := range []string{"/api?", "lang=zh", "limit=10", "lat=3.139000", "lon=101.686900", "q=%E5%8F%8C%E5%AD%90%E5%A1%94+%26+co"} {
		if !strings.Contains(got, s) {
			t.Errorf("%s is not in %s", s, got)
		}
	}
}

// What is at a point, and the part of town people know it by: the nearest suburb, not the one Photon
// files it under, which can be farther away.
func TestAt(t *testing.T) {
	const at = `{"features":[{"properties":{"osm_type":"N","osm_id":1,"osm_key":"amenity","osm_value":"place_of_worship","name":"Masjid Negara; National Mosque",
		"street":"Jalan Perdana","district":"Bukit Bintang","city":"Kuala Lumpur"},"geometry":{"coordinates":[101.6912,3.1412]}}]}`
	suburb := func(name string, lat float64) string {
		return fmt.Sprintf(`{"features":[{"properties":{"osm_type":"N","osm_id":2,"osm_key":"place","osm_value":"suburb","name":"%s"},"geometry":{"coordinates":[101.6912,%f]}}]}`, name, lat)
	}
	for _, c := range []struct{ name, near, area, address string }{
		{"the nearest suburb", suburb("Brickfields", 3.1282), "Brickfields", "Jalan Perdana, Brickfields, Kuala Lumpur"},
		{"its short form", suburb("Kuala Lumpur City Centre (KLCC)", 3.1432), "KLCC", "Jalan Perdana, KLCC, Kuala Lumpur"},
		{"too far, such as over the border", suburb("Woodlands", 3.1182), "Kuala Lumpur", "Jalan Perdana, Kuala Lumpur"},
		{"none", `{"features":[]}`, "Kuala Lumpur", "Jalan Perdana, Kuala Lumpur"},
		{"no answer", "", "Kuala Lumpur", "Jalan Perdana, Kuala Lumpur"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := at
				if tags := r.URL.Query()["osm_tag"]; len(tags) > 0 {
					if !slices.Equal(tags, []string{"place:suburb", "place:quarter"}) || r.URL.Query().Get("lang") != "en" {
						t.Errorf("asked %s", r.URL.RawQuery)
					}
					if body = c.near; body == "" {
						w.WriteHeader(http.StatusInternalServerError)
					}
				}
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			p, err := NewClient(srv.URL, 1).At(context.Background(), geo.Point{Lat: 3.1412, Lng: 101.6912}, "en")
			if err != nil || p == nil || p.Name != "Masjid Negara" || p.Street != "Jalan Perdana" || p.Area != c.area || p.Address != c.address {
				t.Fatalf("%+v %v", p, err)
			}
		})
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
