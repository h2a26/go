package app

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	mapsv1 "github.com/h2a26/go/gen/rh/maps/v1"
	"github.com/h2a26/go/internal/valhalla"
)

// A car on the road (maps TSD §5.8). The radius was measured at 400 places in Kuala Lumpur with
// GPS errors of 3, 6 and 10 m (ADR-0022): twice the reported accuracy, at least 15 m, starts no
// route on the opposite side, and fewer on a neighbouring road than a fixed 35 m.
const (
	minHeadingSpeedDmps = 30 // below 3 m/s GPS cannot tell the direction
	headingTolerance    = 45
	minRadiusM          = 15
	maxRadiusM          = 35
)

// heading is what the request says about the way the car faces; nil when it is not known.
func heading(req *mapsv1.RouteRequest) *valhalla.Heading {
	if req.HeadingDeg == nil || req.GetSpeedDmps() < minHeadingSpeedDmps {
		return nil
	}
	radius := maxRadiusM
	if a := req.GetAccuracyM(); a > 0 && a < maxRadiusM {
		radius = min(max(2*int(a), minRadiusM), maxRadiusM)
	}
	return &valhalla.Heading{Deg: int(req.GetHeadingDeg() % 360), ToleranceDeg: headingTolerance, RadiusM: radius}
}

// Valhalla's maneuver types.
const (
	vStartLeft       = 3
	vBecomes         = 7
	vContinue        = 8
	vRampStraight    = 17
	vRampRight       = 18
	vRampLeft        = 19
	vStayStraight    = 22
	vRoundaboutEnter = 26
	vRoundaboutExit  = 27
)

// kinds are the maneuvers that need no second look.
var kinds = map[int]string{
	4: "ARRIVE", 5: "ARRIVE_RIGHT", 6: "ARRIVE_LEFT",
	9: "SLIGHT_RIGHT", 10: "TURN_RIGHT", 11: "SHARP_RIGHT", 12: "UTURN",
	13: "UTURN", 14: "SHARP_LEFT", 15: "TURN_LEFT", 16: "SLIGHT_LEFT",
	20: "EXIT_RIGHT", 21: "EXIT_LEFT", 23: "KEEP_RIGHT", 24: "KEEP_LEFT",
	25: "MERGE", 37: "MERGE", 38: "MERGE",
	vRampStraight: "KEEP_STRAIGHT", vRoundaboutEnter: "ROUNDABOUT",
	// Out of a roundabout the car was already in: cars drive on the left, so its exits are there.
	vRoundaboutExit: "EXIT_LEFT",
}

// kind names a maneuver, or "" when there is nothing to do at it.
func kind(m valhalla.Maneuver, choice bool) string {
	switch m.Type {
	case vBecomes, vContinue, vStayStraight:
		if choice {
			return "KEEP_STRAIGHT"
		}
		return ""
	case vRampRight, vRampLeft:
		// "Ramp" is said of a gentle exit and of a turn at a junction alike; the angle tells.
		side, by := "RIGHT", (m.BearingAfter-m.BearingBefore+360)%360
		if m.Type == vRampLeft {
			side, by = "LEFT", (360-by)%360
		}
		if by >= 45 && by <= 180 {
			return "TURN_" + side
		}
		return "EXIT_" + side
	}
	if k, ok := kinds[m.Type]; ok {
		return k
	}
	if m.Type <= vStartLeft {
		return ""
	}
	return "KEEP_STRAIGHT" // a ferry or something newer: follow the road
}

// turns turns Valhalla's maneuvers into what a driver has to do, without a sentence.
func turns(ms []valhalla.Maneuver) []*mapsv1.Turn {
	var out []*mapsv1.Turn
	for i := 0; i < len(ms); i++ {
		m := ms[i]
		ls := lanes(m.Lanes)
		k := kind(m, len(ls) > 0)
		if k == "" {
			continue
		}
		t := &mapsv1.Turn{AtIndex: int32(m.BeginIndex), EndIndex: int32(m.BeginIndex), Kind: k, Lanes: ls} //nolint:gosec // points of a line
		if m.Type == vRoundaboutEnter {
			t.RoundaboutExit, t.EndIndex = int32(m.RoundaboutExit), int32(m.EndIndex) //nolint:gosec // small numbers
			// Leaving it is part of the same turn, and says which road and sign follow.
			if i+1 < len(ms) && ms[i+1].Type == vRoundaboutExit {
				i++
				m = ms[i]
			}
		}
		if !strings.HasPrefix(k, "ARRIVE") {
			describe(t, m)
		}
		out = append(out, t)
	}
	return out
}

// describe fills in the road after the turn and what its sign says.
func describe(t *mapsv1.Turn, m valhalla.Maneuver) {
	names := m.BeginNames
	if len(names) == 0 {
		names = m.Names
	}
	if len(names) == 0 {
		names = texts(m.Sign.Branch)
	}
	for _, n := range names {
		if routeNumber.MatchString(n) {
			t.RouteNumbers = add(t.RouteNumbers, n)
		} else if t.Road == "" {
			t.Road = n
		}
	}
	if n := m.Sign.Number; len(n) > 0 {
		t.ExitNumber = strings.TrimSpace(n[0].Text)
	}
	for _, from := range [][]valhalla.SignText{m.Sign.Toward, m.Sign.Name} {
		for _, text := range texts(from) {
			for _, place := range places(text) {
				if !routeNumber.MatchString(place) && place != t.Road && len(t.Toward) < 2 {
					t.Toward = add(t.Toward, place)
				}
			}
		}
		if len(t.Toward) > 0 {
			return
		}
	}
	for _, n := range texts(m.Sign.Toward) { // a sign with numbers only, such as "E11, E10"
		if n != t.Road && !slices.Contains(t.RouteNumbers, n) && len(t.Toward) < 2 {
			t.Toward = add(t.Toward, n)
		}
	}
}

// routeNumber is a number such as 2, 217, E11, AH2 or B9. Not SS25, which is a place.
var routeNumber = regexp.MustCompile(`^(AH|[A-Z])?[0-9]{1,4}$`)

func add(l []string, s string) []string {
	if s == "" || slices.Contains(l, s) {
		return l
	}
	return append(l, s)
}

func texts(l []valhalla.SignText) []string {
	out := make([]string, 0, len(l))
	for _, e := range l {
		out = append(out, strings.TrimSpace(e.Text))
	}
	return out
}

// places splits "Kuantan/Gombak" but not "Jalan PJU 8/1".
func places(s string) []string {
	parts := strings.Split(s, "/")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
		if r := []rune(parts[i]); len(r) == 0 || !unicode.IsLetter(r[0]) {
			return []string{s}
		}
	}
	return parts
}

// arrows are the bits of Valhalla's lane masks, from left to right.
var arrows = []struct {
	bit  int
	name string
}{
	{256, "UTURN"}, {4, "SHARP_LEFT"}, {8, "LEFT"}, {16, "SLIGHT_LEFT"}, {512, "SLIGHT_LEFT"}, {2, "STRAIGHT"},
	{1024, "SLIGHT_RIGHT"}, {32, "SLIGHT_RIGHT"}, {64, "RIGHT"}, {128, "SHARP_RIGHT"},
}

// lanes says which lanes lead the right way; nil when that is not known or they all do.
func lanes(ls []valhalla.Lane) []*mapsv1.Lane {
	right := func(l valhalla.Lane) int { return l.Active }
	if !slices.ContainsFunc(ls, func(l valhalla.Lane) bool { return l.Active != 0 }) {
		right = func(l valhalla.Lane) int { return l.Valid }
	}
	var out []*mapsv1.Lane
	use := 0
	for _, l := range ls {
		follow := right(l)
		lane := &mapsv1.Lane{Use: follow != 0}
		for _, a := range arrows { // the one to follow first
			if follow&a.bit != 0 {
				lane.Arrows = add(lane.Arrows, a.name)
			}
		}
		for _, a := range arrows {
			if l.Directions&a.bit != 0 {
				lane.Arrows = add(lane.Arrows, a.name)
			}
		}
		if lane.Use {
			use++
		}
		out = append(out, lane)
	}
	if use == 0 || use == len(ls) {
		return nil
	}
	return out
}
