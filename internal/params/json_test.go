package params

import (
	"reflect"
	"testing"
	"time"
)

type listed struct {
	ID    string
	Names map[string]string
	Ends  time.Duration `json:",omitempty"`
}

type settings struct {
	Limit int
	Rules map[string]int
	Types []listed
	Inner struct{ Cells []string }
	Ref   string `json:"-"`
}

// Services may return one shared value from Default (pricing does): neither a proposal nor
// a stored version may reach into it, nor into the value that is in use.
func TestABodyReplacesMapsAndLists(t *testing.T) {
	shared := settings{Limit: 3, Rules: map[string]int{"car": 1, "car_plus": 2},
		Types: []listed{{"car", map[string]string{"en": "Just Go", "ms": "Pergi"}, time.Minute}}, Ref: "kept"}
	shared.Inner.Cells = []string{"a", "b"}
	before := clone(shared)
	s := Register(&Store{}, Def[settings]{Name: "settings", Default: func() settings { return shared }})

	body, err := s.check([]byte(`{"Rules":{"car":9},"types":[{"ID":"car_xl","Names":{"en":"6 Seats"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(shared, before) || !reflect.DeepEqual(s.Value(), before) {
		t.Fatalf("a proposal changed the value in use: %+v, defaults %+v", s.Value(), shared)
	}
	if _, err := s.apply(body, 2); err != nil {
		t.Fatal(err)
	}
	want := settings{Limit: 3, Rules: map[string]int{"car": 9}, Types: []listed{{ID: "car_xl", Names: map[string]string{"en": "6 Seats"}}}, Ref: "kept"}
	want.Inner.Cells = []string{"a", "b"}
	if got := s.Value(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if !reflect.DeepEqual(shared, before) {
		t.Fatalf("a stored version changed the defaults: %+v", shared)
	}
}
