package integrity

import (
	"testing"
	"time"

	"github.com/h2a26/go/internal/geo"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
)

func TestMockIsPaced(t *testing.T) {
	w, r, now := New(), domain.DefaultRiskRules(), time.Unix(1_800_000_000, 0)
	mock := Point{Seq: 1, Mock: true}
	if !w.Ping("d", mock, r, now).Mock {
		t.Fatal("first mock ping not reported")
	}
	if !w.Ping("d", mock, r, now.Add(time.Second)).Mock {
		t.Fatal("a mock ping not yet reported is reported again")
	}
	w.Done("d", Signals{Mock: true}, now)
	if w.Ping("d", mock, r, now.Add(30*time.Second)).Mock {
		t.Fatal("reported again within a minute")
	}
	if !w.Ping("d", mock, r, now.Add(MockEvery)).Mock {
		t.Fatal("not reported after a minute")
	}
}

func TestImpossibleSpeed(t *testing.T) {
	w, r := New(), domain.DefaultRiskRules()
	t0 := time.Unix(1_800_000_000, 0)
	at := geo.Point{Lat: 3.1390, Lng: 101.6869}
	far := geo.Point{Lat: 3.1390 + 0.01, Lng: 101.6869} // ~1.1 km
	pt := func(seq uint64, p geo.Point, s int) Point {
		return Point{Seq: seq, P: p, AccM: 5, At: t0.Add(time.Duration(s) * time.Second)}
	}

	w.Ping("d", pt(1, at, 0), r, t0)
	if w.Ping("d", pt(2, far, 10), r, t0).Speed { // ~400 km/h: one hit
		t.Fatal("one hit reported")
	}
	if w.Ping("d", pt(2, at, 11), r, t0).Speed {
		t.Fatal("a redelivered seq counted")
	}
	if w.Ping("d", pt(3, far, 70), r, t0).Speed { // 1.1 km in 60 s is 66 km/h
		t.Fatal("a plausible move counted")
	}
	if !w.Ping("d", pt(4, at, 80), r, t0).Speed {
		t.Fatal("second hit within the window not reported")
	}
	w.Done("d", Signals{Speed: true}, t0)
	if w.Ping("d", pt(5, far, 90), r, t0).Speed {
		t.Fatal("hits not reset after reporting")
	}
	// Hits further apart than the window do not add up.
	w.Ping("d", pt(6, at, 90+int(r.SpeedWindow.Seconds())+10), r, t0)
	if w.Ping("d", pt(7, far, 90+int(r.SpeedWindow.Seconds())+20), r, t0).Speed {
		t.Fatal("hits outside the window counted")
	}
}

func TestJumpWithinAccuracyIsNotSpeed(t *testing.T) {
	w, r := New(), domain.DefaultRiskRules()
	t0 := time.Unix(1_800_000_000, 0)
	a, b := geo.Point{Lat: 3.1390, Lng: 101.6869}, geo.Point{Lat: 3.1390 + 0.002, Lng: 101.6869} // ~220 m
	w.Ping("d", Point{Seq: 1, P: a, AccM: 150, At: t0}, r, t0)
	for i := uint64(2); i < 6; i++ {
		p := a
		if i%2 == 0 {
			p = b
		}
		if w.Ping("d", Point{Seq: i, P: p, AccM: 150, At: t0.Add(time.Duration(i) * time.Second)}, r, t0).Speed {
			t.Fatal("GPS noise within the accuracies counted")
		}
	}
}
