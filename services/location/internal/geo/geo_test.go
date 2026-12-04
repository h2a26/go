package geo

import (
	"math"
	"math/rand/v2"
	"testing"

	"pgregory.net/rapid"
)

var klcc = FromDeg(3.1579, 101.7116)

func TestCellAndRings(t *testing.T) {
	c := Cell(klcc, ResIndex)
	if !ValidCell(c, ResIndex) {
		t.Fatalf("cell %q not valid res 9", c)
	}
	rs, err := Rings(klcc, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 4 || len(rs[0]) != 1 || rs[0][0] != c || len(rs[1]) != 6 || len(rs[2]) != 12 || len(rs[3]) != 18 {
		t.Fatalf("ring sizes: %d %v", len(rs), rs)
	}
}

// Every point within RingCoverM(k) of the centre has its cell in the k-disk.
func TestRingCoverHolds(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		lat := rapid.Float64Range(1.2, 6.8).Draw(t, "lat") // Malaysia
		lng := rapid.Float64Range(99.6, 119.3).Draw(t, "lng")
		k := rapid.IntRange(1, 24).Draw(t, "k")
		centre := FromDeg(lat, lng)
		rnd := rand.New(rand.NewPCG(uint64(k), uint64(lat*1e6)))
		q := Jitter(centre, RingCoverM(k), rnd)
		if DistanceM(centre, q) > RingCoverM(k)+1 {
			t.Fatalf("jitter overshot")
		}
		rs, err := Rings(centre, k)
		if err != nil {
			t.Fatal(err)
		}
		want := Cell(q, ResIndex)
		for _, r := range rs {
			for _, c := range r {
				if c == want {
					return
				}
			}
		}
		t.Fatalf("point %.0f m away (cover %.0f m) not in the %d-disk", DistanceM(centre, q), RingCoverM(k), k)
	})
}

func TestRingsFor(t *testing.T) {
	if k := RingsFor(6000); k < 15 || k > 30 {
		t.Fatalf("6 km needs k=%d", k)
	}
	if RingCoverM(RingsFor(1500)) < 1500 {
		t.Fatal("RingsFor too small")
	}
}

func TestViewportCells(t *testing.T) {
	cs, err := ViewportCells(Cell(klcc, ResViewport))
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 49 {
		t.Fatalf("got %d res-9 cells, want 7×7", len(cs))
	}
	if _, err := ViewportCells(Cell(klcc, ResIndex)); err == nil {
		t.Fatal("res-9 accepted as a viewport cell")
	}
}

func TestDistanceAndJitter(t *testing.T) {
	// KLCC to KL Sentral is about 3.8 km.
	if d := DistanceM(klcc, FromDeg(3.1340, 101.6865)); math.Abs(d-3820) > 200 {
		t.Fatalf("distance %.0f", d)
	}
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 1000 {
		if d := DistanceM(klcc, Jitter(klcc, 50, rnd)); d > 50.5 {
			t.Fatalf("jitter %.1f m", d)
		}
	}
}

func TestQuantiseHeading(t *testing.T) {
	for in, want := range map[uint32]uint32{0: 0, 22: 0, 23: 45, 90: 90, 350: 0, 337: 315, 359: 0, 720: 0} {
		if got := QuantiseHeading(in); got != want {
			t.Errorf("QuantiseHeading(%d) = %d, want %d", in, got, want)
		}
	}
}
