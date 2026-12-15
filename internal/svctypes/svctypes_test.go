package svctypes

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestDefaultIsValidAndKeepsLaunchBits(t *testing.T) {
	r := Default()
	if err := r.Validate(nil); err != nil {
		t.Fatal(err)
	}
	// tier_mask values already in Valkey, events and rows depend on these.
	if r.Mask("car") != 1 || r.Mask("car_plus") != 2 || r.Mask("car_xl") != 4 {
		t.Fatal(r.Mask("car"), r.Mask("car_plus"), r.Mask("car_xl"))
	}
	if !slices.Equal(r.IDs(), []string{"car", "car_plus", "car_xl"}) {
		t.Fatal(r.IDs())
	}
}

func TestUnknownIsSkippedNotFailed(t *testing.T) {
	r := Default()
	if r.Mask("boat", "car") != 1 || r.Has(7, "boat") || r.Mask("boat") != 0 {
		t.Fatal("unknown ID matched")
	}
	if got := r.Names(1 | 2 | 1<<9); !slices.Equal(got, []string{"car", "car_plus"}) {
		t.Fatal(got)
	}
	if r.Family("boat") != "" {
		t.Fatal("family of an unknown type")
	}
}

func premium() Registry {
	r := Default()
	r.Families = append(r.Families, "premium")
	r.Types = append(r.Types, Type{ID: "car_premium", Bit: 3, Class: "car", Family: "premium"})
	return r
}

func TestAddingACarTypeIsConfigurationOnly(t *testing.T) {
	cur := Default()
	next := premium()
	if err := next.Validate(&cur); err != nil {
		t.Fatal(err)
	}
	if next.Mask("car_premium") != 8 || !next.Has(15, "car_premium") {
		t.Fatal("new type not encoded")
	}
}

func TestChangesThatWouldBreakReadersAreRefused(t *testing.T) {
	cur := premium()
	cases := map[string]func(*Registry){
		"removed":   func(r *Registry) { r.Types = r.Types[:3] },
		"bit moved": func(r *Registry) { r.Types[3].Bit = 5 },
		"bit reused": func(r *Registry) {
			r.Types = append(r.Types, Type{ID: "bike", Bit: 1, Class: "car", Family: "standard"})
		},
		"class change": func(r *Registry) { r.Types[0].Class = "bike" },
		"unbuilt": func(r *Registry) {
			r.Types = append(r.Types, Type{ID: "bike", Bit: 4, Class: "bike", Family: "standard"})
		},
		"bit 32": func(r *Registry) {
			r.Types = append(r.Types, Type{ID: "far", Bit: 32, Class: "car", Family: "standard"})
		},
		"bad id": func(r *Registry) {
			r.Types = append(r.Types, Type{ID: "Car X", Bit: 4, Class: "car", Family: "standard"})
		},
		"duplicate": func(r *Registry) {
			r.Types = append(r.Types, Type{ID: "car", Bit: 4, Class: "car", Family: "standard"})
		},
		"family": func(r *Registry) { r.Types[3].Family = "luxury" },
		"unretired": func(r *Registry) {
			r.Types[3].Retired = true
			prev := *r
			prev.Types = slices.Clone(r.Types)
			r.Types[3].Retired = false
			cur = prev
		},
	}
	for name, change := range cases {
		cur = premium()
		next := premium()
		next.Types = slices.Clone(next.Types)
		change(&next)
		if err := next.Validate(&cur); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRetiredTypeKeepsItsBitButIsNotServed(t *testing.T) {
	cur := premium()
	next := premium()
	next.Types = slices.Clone(next.Types)
	next.Types[3].Retired = true
	if err := next.Validate(&cur); err != nil {
		t.Fatal(err)
	}
	if next.Active("car_premium") || next.Mask("car_premium") != 0 || slices.Contains(next.Names(8), "car_premium") {
		t.Fatal("retired type still served")
	}
	next.Types = append(next.Types, Type{ID: "car_lux", Bit: 3, Class: "car", Family: "premium"})
	if err := next.Validate(&cur); err == nil || !strings.Contains(err.Error(), "already used") {
		t.Fatalf("retired bit reused: %v", err)
	}
}

func TestReaderKeepsLastGoodRegistry(t *testing.T) {
	var fail bool
	r := NewReader(func(context.Context) (Registry, error) {
		if fail {
			return Registry{}, errors.New("pricing down")
		}
		return premium(), nil
	})
	if r.Get().Active("car_premium") {
		t.Fatal("cold start is not the launch registry")
	}
	if err := r.Refresh(context.Background()); err != nil || !r.Get().Active("car_premium") {
		t.Fatal(err)
	}
	fail = true
	if err := r.Refresh(context.Background()); err == nil || !r.Get().Active("car_premium") {
		t.Fatal("lost the last registry")
	}
	var nilReader *Reader
	if !nilReader.Get().Active("car") {
		t.Fatal("nil reader")
	}
}

func TestReaderRefusesAnInvalidRegistry(t *testing.T) {
	r := NewReader(func(context.Context) (Registry, error) { return Registry{}, nil })
	if err := r.Refresh(context.Background()); err == nil || !r.Get().Active("car") {
		t.Fatal("replaced with an empty registry")
	}
}

func TestWireRoundTrip(t *testing.T) {
	r := premium()
	r.Version = "pricing.service_types@/v2"
	r.Types[3].Retired = true
	got := FromProto(ToProto(r))
	if got.Version != r.Version || !slices.Equal(got.Families, r.Families) || !slices.Equal(got.Types, r.Types) {
		t.Fatalf("%+v", got)
	}
}
