package app

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/valhalla"
	"github.com/h2a26/go/internal/valhallafake"
)

// TestTurns reads maneuvers as Valhalla 3.9.3 sent them for Kuala Lumpur.
func TestTurns(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"the start is nothing to do", `[{"type":1},{"type":2},{"type":3}]`, `[]`},
		{"a turn onto a named road", `[{"type":10,"begin_shape_index":12,"end_shape_index":30,"street_names":["Jalan Sultan Ismail"]}]`,
			`[{"at_index":12,"end_index":12,"kind":"TURN_RIGHT","road":"Jalan Sultan Ismail"}]`},
		{"names and numbers apart; the name at the turn", `[{"type":16,"street_names":["Lebuhraya DUKE"],"begin_street_names":["E33","AH2","Jalan PJU 8/1","B9"]}]`,
			`[{"kind":"SLIGHT_LEFT","road":"Jalan PJU 8/1","route_numbers":["E33","AH2","B9"]}]`},
		{"going straight on", `[{"type":8,"street_names":["Jalan PJU 10/1"]},{"type":22},{"type":7}]`, `[]`},
		{"straight on where lanes part", `[{"type":8,"street_names":["E1"],"lanes":[{"directions":16},{"directions":2,"active":2}]}]`,
			`[{"kind":"KEEP_STRAIGHT","route_numbers":["E1"],"lanes":[{"arrows":["SLIGHT_LEFT"]},{"arrows":["STRAIGHT"],"use":true}]}]`},
		{"a motorway exit", `[{"type":21,"sign":{"exit_number_elements":[{"text":"222"}],"exit_branch_elements":[{"text":"E11"}],
			"exit_toward_elements":[{"text":"E11"},{"text":"2"},{"text":"Ipoh"},{"text":"Kepong"},{"text":"Klang"}]}}]`,
			`[{"kind":"EXIT_LEFT","route_numbers":["E11"],"exit_number":"222","toward":["Ipoh","Kepong"]}]`},
		{"two places in one text, and a place that looks like a number", `[{"type":20,"sign":{"exit_toward_elements":[{"text":"Kuantan/Gombak"}]}},
			{"type":20,"sign":{"exit_toward_elements":[{"text":"SS25"},{"text":"Jalan PJU 8/1"}]}}]`,
			`[{"kind":"EXIT_RIGHT","toward":["Kuantan","Gombak"]},{"kind":"EXIT_RIGHT","toward":["SS25","Jalan PJU 8/1"]}]`},
		{"numbers only on the sign", `[{"type":23,"street_names":["E11"],"sign":{"exit_toward_elements":[{"text":"E11"},{"text":"E10"}]}}]`,
			`[{"kind":"KEEP_RIGHT","route_numbers":["E11"],"toward":["E10"]}]`},
		{"only the exit's name", `[{"type":21,"sign":{"exit_name_elements":[{"text":"Sunway"}]}}]`, `[{"kind":"EXIT_LEFT","toward":["Sunway"]}]`},
		{"a ramp that turns, and one that leaves gently", `[{"type":18,"bearing_before":353,"bearing_after":65},{"type":19,"bearing_before":20,"bearing_after":290},
			{"type":18,"bearing_before":283,"bearing_after":283},{"type":19,"bearing_before":10,"bearing_after":350},{"type":17}]`,
			`[{"kind":"TURN_RIGHT"},{"kind":"TURN_LEFT"},{"kind":"EXIT_RIGHT"},{"kind":"EXIT_LEFT"},{"kind":"KEEP_STRAIGHT"}]`},
		{"a roundabout is one turn", `[{"type":26,"begin_shape_index":45,"end_shape_index":69,"roundabout_exit_count":3,"street_names":["Bulatan Sultan Muhammad"]},
			{"type":27,"begin_shape_index":69,"end_shape_index":99,"street_names":["Jalan Syed Putra","2"],"sign":{}},{"type":4,"begin_shape_index":99}]`,
			`[{"at_index":45,"end_index":69,"kind":"ROUNDABOUT","road":"Jalan Syed Putra","route_numbers":["2"],"roundabout_exit":3},{"at_index":99,"end_index":99,"kind":"ARRIVE"}]`},
		{"already in the roundabout", `[{"type":27,"street_names":["Jalan Kinabalu"]}]`, `[{"kind":"EXIT_LEFT","road":"Jalan Kinabalu"}]`},
		{"an arrival has no road", `[{"type":5,"street_names":["Jalan Ampang"]},{"type":6}]`, `[{"kind":"ARRIVE_RIGHT"},{"kind":"ARRIVE_LEFT"}]`},
		{"the arrow to follow first, an empty lane", `[{"type":10,"lanes":[{"directions":0},{"directions":2},{"directions":66,"active":64}]}]`,
			`[{"kind":"TURN_RIGHT","lanes":[{},{"arrows":["STRAIGHT"]},{"arrows":["RIGHT","STRAIGHT"],"use":true}]}]`},
		{"lanes that would also do, when none is best", `[{"type":15,"lanes":[{"directions":8,"valid":8},{"directions":2}]}]`,
			`[{"kind":"TURN_LEFT","lanes":[{"arrows":["LEFT"],"use":true},{"arrows":["STRAIGHT"]}]}]`},
		{"every lane will do, or none is known", `[{"type":23,"lanes":[{"directions":2,"active":2},{"directions":2,"active":2}]},{"type":23,"lanes":[{"directions":2}]}]`,
			`[{"kind":"KEEP_RIGHT"},{"kind":"KEEP_RIGHT"}]`},
		{"a ferry", `[{"type":28}]`, `[{"kind":"KEEP_STRAIGHT"}]`},
	} {
		t.Run(c.name, func(t *testing.T) {
			var ms []valhalla.Maneuver
			if err := json.Unmarshal([]byte(c.in), &ms); err != nil {
				t.Fatal(err)
			}
			var want mapsv1.RouteResponse
			if err := protojson.Unmarshal([]byte(`{"turns":`+c.want+`}`), &want); err != nil {
				t.Fatal(err)
			}
			if got := (&mapsv1.RouteResponse{Turns: turns(ms)}); !proto.Equal(got, &want) {
				t.Fatalf("got  %v\nwant %v", got, &want)
			}
		})
	}
}

// TestRouteOfACar: the direction goes to Valhalla only when it means something, with a radius
// that follows the accuracy; turns only when switched on; neither is cached.
func TestRouteOfACar(t *testing.T) {
	deg := func(v uint32) *uint32 { return &v }
	for _, c := range []struct {
		name           string
		heading        *uint32
		speed, acc     uint32
		turns, enabled bool
		want           *valhalla.Heading
	}{
		{name: "not a car"},
		{name: "direction not known", speed: 120, acc: 6},
		{name: "too slow to know it", heading: deg(90), speed: 29, acc: 6},
		{name: "driving", heading: deg(90), speed: 30, acc: 9, want: &valhalla.Heading{Deg: 90, ToleranceDeg: 45, RadiusM: 18}},
		{name: "north, very exact", heading: deg(360), speed: 120, acc: 3, want: &valhalla.Heading{Deg: 0, ToleranceDeg: 45, RadiusM: 15}},
		{name: "not exact", heading: deg(10), speed: 120, acc: 400, want: &valhalla.Heading{Deg: 10, ToleranceDeg: 45, RadiusM: 35}},
		{name: "accuracy not known", heading: deg(10), speed: 120, want: &valhalla.Heading{Deg: 10, ToleranceDeg: 45, RadiusM: 35}},
		{name: "turns switched off", turns: true},
		{name: "turns", turns: true, enabled: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := &stub{}
			s, _ := newService(st, offPeak, nil)
			s.Params.TurnsEnabled = c.enabled
			s.Cache = &memCache{m: map[string][]byte{}}
			req := &mapsv1.RouteRequest{Origin: ll(klcc), Destination: ll(merdeka), HeadingDeg: c.heading, SpeedDmps: c.speed, AccuracyM: c.acc, Turns: c.turns}
			for range 2 {
				if _, err := s.Route(context.Background(), req); err != nil {
					t.Fatal(err)
				}
			}
			h := st.asked.Heading
			if (h == nil) != (c.want == nil) || (h != nil && *h != *c.want) || st.asked.Maneuvers != (c.turns && c.enabled) {
				t.Fatalf("asked %+v, heading %+v", st.asked, h)
			}
			calls := 1
			if c.want != nil || (c.turns && c.enabled) {
				calls = 2
			}
			if st.calls != calls {
				t.Fatalf("Valhalla asked %d times, want %d", st.calls, calls)
			}
		})
	}
}

// TestRouteWithoutARoadThatWay: a direction no road has is dropped, not an answer without a route.
func TestRouteWithoutARoadThatWay(t *testing.T) {
	srv := httptest.NewServer(&valhallafake.Server{NoHeading: true})
	defer srv.Close()
	s, _ := newService(valhalla.NewClient(srv.URL, 2), offPeak, nil)
	s.Params.TurnsEnabled = true
	east := uint32(90)
	r, err := s.Route(context.Background(), &mapsv1.RouteRequest{Origin: ll(klcc), Destination: ll(merdeka), HeadingDeg: &east, SpeedDmps: 100, Turns: true})
	if err != nil || r.Degraded || r.DistanceM == 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if len(r.Turns) != 1 || r.Turns[0].Kind != "ARRIVE" || r.Turns[0].AtIndex == 0 {
		t.Fatalf("turns %v", r.Turns)
	}
}
