package stats

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

func TestIndexRoundTrip(t *testing.T) {
	for _, v := range []uint64{0, 1, 127, 128, 129, 255, 256, 1000, 123456, 1 << 40} {
		i := index(v)
		if lo := lowerBound(i); lo > v || lowerBound(i+1) <= v {
			t.Fatalf("v=%d index=%d bounds [%d,%d)", v, i, lo, lowerBound(i+1))
		}
	}
}

func TestQuantileAccuracy(t *testing.T) {
	h := New()
	r := rand.New(rand.NewPCG(1, 2))
	var raw []time.Duration
	for range 100000 {
		d := time.Duration(r.ExpFloat64()*20000) * time.Microsecond
		raw = append(raw, d)
		h.Record(d)
	}
	slices.Sort(raw)
	for _, q := range []float64{0.5, 0.9, 0.99, 0.999} {
		want := raw[int(q*float64(len(raw)))-1]
		got := h.Quantile(q)
		if diff := float64(got-want) / float64(want); diff < -0.01 || diff > 0.01 {
			t.Errorf("q=%v got %v want %v (%.3f)", q, got, want, diff)
		}
	}
	if h.Count() != 100000 {
		t.Fatalf("count %d", h.Count())
	}
}

func TestMerge(t *testing.T) {
	a, b := New(), New()
	a.Record(time.Millisecond)
	b.Record(3 * time.Millisecond)
	a.Merge(b)
	s := a.Summarize()
	if s.Count != 2 || s.MinMs != 1 || s.MaxMs != 3 || s.MeanMs != 2 {
		t.Fatalf("%+v", s)
	}
}

func TestEmpty(t *testing.T) {
	if New().Quantile(0.99) != 0 || New().Summarize().Count != 0 {
		t.Fatal("empty histogram should report zero")
	}
}
