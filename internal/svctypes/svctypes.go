// Package svctypes is the service type registry (ADR-0020 revision 2, SVC-P-11): which
// service types exist, the tier_mask bit of each, its behaviour class and family. Pricing
// owns the registry as the parameter set pricing.service_types; other services read it
// through a Reader. Nothing here names a type: the launch registry is data.
//
// A registry never breaks a reader (SVC-BR-09): bits are append-only and never reused,
// and every lookup skips an ID or bit it does not know instead of failing.
package svctypes

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
)

// MaxBits is the width of tier_mask (uint32) in Valkey, events and RPCs.
const MaxBits = 32

// Classes are the behaviour classes the code implements. A type that needs other
// behaviour (pooling, metered taxi, bike, delivery) waits for its class to be built.
var Classes = []string{"car"}

// Type is one service type.
type Type struct {
	ID      string
	Bit     int // tier_mask bit, 0..31
	Class   string
	Family  string
	Retired bool // kept for its bit; never offered again
}

// Registry is the set pricing.service_types.
type Registry struct {
	Types    []Type
	Families []string
	Version  string `json:"-"`
}

// Default is the launch registry: the bits tier_mask has used since the start.
func Default() Registry {
	return Registry{Families: []string{"standard"}, Types: []Type{
		{ID: "car", Bit: 0, Class: "car", Family: "standard"},
		{ID: "car_plus", Bit: 1, Class: "car", Family: "standard"},
		{ID: "car_xl", Bit: 2, Class: "car", Family: "standard"},
	}}
}

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,30}$`)

// Validate checks a registry on its own and, when prev is not nil, as a change from the
// active registry: nothing removed, no bit or class moved.
func (r Registry) Validate(prev *Registry) error {
	if len(r.Types) == 0 {
		return errors.New("no service types")
	}
	ids, bits := map[string]bool{}, map[int]bool{}
	for _, t := range r.Types {
		switch {
		case !idPattern.MatchString(t.ID):
			return fmt.Errorf("%q: an ID is lower-case letters, digits and _ (2-31)", t.ID)
		case ids[t.ID]:
			return fmt.Errorf("%s listed twice", t.ID)
		case t.Bit < 0 || t.Bit >= MaxBits:
			return fmt.Errorf("%s: bit %d is outside 0..%d", t.ID, t.Bit, MaxBits-1)
		case bits[t.Bit]:
			return fmt.Errorf("%s: bit %d is already used", t.ID, t.Bit)
		case !slices.Contains(Classes, t.Class):
			return fmt.Errorf("%s: behaviour class %q is not built", t.ID, t.Class)
		case !slices.Contains(r.Families, t.Family):
			return fmt.Errorf("%s: family %q is not in Families", t.ID, t.Family)
		}
		ids[t.ID], bits[t.Bit] = true, true
	}
	if prev == nil {
		return nil
	}
	for _, p := range prev.Types {
		t, ok := r.Lookup(p.ID)
		switch {
		case !ok:
			return fmt.Errorf("%s removed: retire it instead, so its bit is never reused", p.ID)
		case t.Bit != p.Bit:
			return fmt.Errorf("%s: bit moved from %d to %d", p.ID, p.Bit, t.Bit)
		case t.Class != p.Class:
			return fmt.Errorf("%s: class changed from %s to %s", p.ID, p.Class, t.Class)
		case p.Retired && !t.Retired:
			return fmt.Errorf("%s: a retired type stays retired; add a new type", p.ID)
		}
	}
	return nil
}

// Lookup finds a type, retired or not.
func (r Registry) Lookup(id string) (Type, bool) {
	for _, t := range r.Types {
		if t.ID == id {
			return t, true
		}
	}
	return Type{}, false
}

// Active reports whether id is a type that may be offered and served.
func (r Registry) Active(id string) bool {
	t, ok := r.Lookup(id)
	return ok && !t.Retired
}

// IDs are the active types in bit order.
func (r Registry) IDs() []string {
	ts := slices.Clone(r.Types)
	slices.SortFunc(ts, func(a, b Type) int { return a.Bit - b.Bit })
	var out []string
	for _, t := range ts {
		if !t.Retired {
			out = append(out, t.ID)
		}
	}
	return out
}

// Mask encodes IDs; unknown and retired IDs are skipped.
func (r Registry) Mask(ids ...string) uint32 {
	var m uint32
	for _, id := range ids {
		if t, ok := r.Lookup(id); ok && !t.Retired {
			m |= 1 << t.Bit
		}
	}
	return m
}

// Names decodes a mask into active IDs in bit order; unknown bits are skipped.
func (r Registry) Names(mask uint32) []string {
	var out []string
	for _, id := range r.IDs() {
		if mask&r.Mask(id) != 0 {
			out = append(out, id)
		}
	}
	return out
}

// Has reports whether mask includes the active type id.
func (r Registry) Has(mask uint32, id string) bool {
	m := r.Mask(id)
	return m != 0 && mask&m == m
}

// Family is a type's family, or "" for an unknown type.
func (r Registry) Family(id string) string {
	t, _ := r.Lookup(id)
	return t.Family
}
