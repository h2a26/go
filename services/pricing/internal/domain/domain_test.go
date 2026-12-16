package domain

import (
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func kul(t *testing.T) (Params, City, FareRule) {
	t.Helper()
	p := DefaultParams()
	c, ok := p.City("KUL")
	r, ok2 := p.Rule("KUL", "car")
	if !ok || !ok2 {
		t.Fatal("KUL/car missing from the parameter set")
	}
	return p, c, r
}

// FSD §5: 10.0 km, 20 min, surge 1.2, one toll RM 2.00 → RM 18.00; driver net RM 14.00;
// a 34-minute trip pays the driver a 14 min × RM 0.20 = RM 2.80 top-up.
func TestWorkedExample(t *testing.T) {
	p, c, r := kul(t)
	u := Quote(QuoteInput{Rule: r, DistanceM: 10000, DurationS: 1200, SurgeX10: 12, Tolls: 200})
	l := u.Lines
	if l.TripFare() != 1250 || l.Surged() != 1500 || u.Total() != 1800 || u.IsRange {
		t.Fatalf("quote: trip %d surged %d total %d range %v", l.TripFare(), l.Surged(), u.Total(), u.IsRange)
	}
	s := Snapshot{City: "KUL", Tier: "car", DistanceM: 10000, DurationS: 1200, SurgeX10: 12, Lines: l, Low: l,
		PlannedTolls: []Toll{{"P1", "P2", 200}}}
	a := Actuals{Present: true, DistanceM: 10100, DurationS: 34 * 60, Confidence: 0.95, Crossings: []Toll{{"P1", "P2", 200}}}
	b := Finalize(p, c, r, s, a, 0)
	if b.Rider.Total() != 1800 {
		t.Errorf("rider total %d, want 1800", b.Rider.Total())
	}
	if b.Driver.Commission != 300 || b.Driver.Net() != 1400+280 || b.Driver.Topup != 280 {
		t.Errorf("driver commission %d net %d topup %d, want 300, 1680, 280", b.Driver.Commission, b.Driver.Net(), b.Driver.Topup)
	}
	if !slices.Equal(b.Flags, []string{FlagDriverTopup}) {
		t.Errorf("flags %v", b.Flags)
	}
	// The offer's estimate is the final net of a trip that goes as quoted.
	asQuoted := Finalize(p, c, r, s, Actuals{Present: true, DistanceM: 10000, DurationS: 1200, Confidence: 0.95,
		Crossings: []Toll{{"P1", "P2", 200}}}, 0)
	if e := u.DriverEstimate(r); e != 1400 || e != asQuoted.Driver.Net() {
		t.Errorf("driver estimate %d, final net as quoted %d, want 1400", e, asQuoted.Driver.Net())
	}
}

// Golden finals: each row is a snapshot and actuals with the expected rider total, driver
// net and flags. A change to fare code must keep these or add a parameter version.
func TestFinalizeGolden(t *testing.T) {
	p, c, r := kul(t)
	quote := func(in QuoteInput) Snapshot {
		in.Rule = r
		u := Quote(in)
		var promo *Promo
		if in.Promo != nil {
			promo = in.Promo
		}
		return Snapshot{City: "KUL", Tier: "car", DistanceM: in.DistanceM, DurationS: in.DurationS, DurationP90S: in.DurationP90S, SurgeX10: in.SurgeX10,
			IsRange: u.IsRange, Lines: u.Lines, Low: u.Low, Promo: promo, ReservedDiscount: u.Lines.Promo}
	}
	plain := quote(QuoteInput{DistanceM: 8000, DurationS: 900})                                   // 200+520+300 = 1020 + 100 = 1120
	ranged := quote(QuoteInput{DistanceM: 8000, DurationS: 900, DurationP90S: 1500, Range: true}) // high 200+520+500 = 1220 + 100
	pct := quote(QuoteInput{DistanceM: 8000, DurationS: 900, Promo: &Promo{"c1", PromoPercent, 20, 300}})
	tolled := Snapshot{City: "KUL", Tier: "car", DistanceM: 8000, DurationS: 900, SurgeX10: 10, PlannedTolls: []Toll{{"A", "B", 150}}}
	tolled.Lines = Quote(QuoteInput{Rule: r, DistanceM: 8000, DurationS: 900, Tolls: 150}).Lines
	tolled.Low = tolled.Lines
	ok := func(d, s int) Actuals { return Actuals{Present: true, DistanceM: d, DurationS: s, Confidence: 0.9} }

	for _, tc := range []struct {
		name  string
		s     Snapshot
		a     Actuals
		waitS int
		total int64
		net   int64
		flags []string
	}{
		{"as quoted", plain, ok(8000, 900), 0, 1120, 816, nil},
		{"no actuals", plain, Actuals{}, 0, 1120, 816, []string{FlagLowMatchConfidence}},
		{"low confidence ignores a short trip", plain, Actuals{Present: true, DistanceM: 1000, DurationS: 100, Confidence: 0.5}, 0, 1120, 816,
			[]string{FlagLowMatchConfidence}},
		{"short trip recomputed", plain, ok(4000, 500), 0, 730, 502, []string{FlagShortTrip}}, // 727 → 730
		{"short trip never above upfront", plain, ok(5000, 3000), 0, 1120, 816 + 700, []string{FlagDriverTopup}},
		{"waiting fee", plain, ok(8000, 900), 300, 1120 + 150, 816 + 150, nil},
		{"range inside", ranged, ok(8000, 1200), 0, 200 + 520 + 400 + 100, 896, nil},
		{"range clamped high", ranged, ok(8000, 2400), 0, 1320, 976 + 300, []string{FlagRangeClamped, FlagDriverTopup}},
		{"range below its top-up ratio", ranged, ok(8000, 2200), 0, 1320, 976, []string{FlagRangeClamped}},
		{"range clamped low", ranged, ok(8000, 600), 0, 1120, 816, []string{FlagRangeClamped}},
		{"percent promo shrinks with the fare", pct, ok(4000, 500), 0, 580, 502, []string{FlagShortTrip}}, // 727 - 145 → 580
		{"planned toll charged", tolled, Actuals{Present: true, DistanceM: 8000, DurationS: 900, Confidence: 0.9,
			Crossings: []Toll{{"A", "B", 150}}}, 0, 1270, 966, nil},
		{"toll not crossed is not charged", tolled, ok(8000, 900), 0, 1120, 816, nil},
		{"unplanned toll is the driver's", plain, Actuals{Present: true, DistanceM: 8000, DurationS: 900, Confidence: 0.9,
			Crossings: []Toll{{"X", "", 250}}}, 0, 1120, 816, []string{FlagUnplannedToll}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := Finalize(p, c, r, tc.s, tc.a, tc.waitS)
			if b.Rider.Total() != tc.total || b.Driver.Net() != tc.net || !slices.Equal(b.Flags, tc.flags) {
				t.Errorf("total %d net %d flags %v; want %d %d %v (lines %+v driver %+v)",
					b.Rider.Total(), b.Driver.Net(), b.Flags, tc.total, tc.net, tc.flags, b.Rider, b.Driver)
			}
			if again := Finalize(p, c, r, tc.s, tc.a, tc.waitS); !slices.Equal(again.Flags, b.Flags) || again.Rider != b.Rider || again.Driver != b.Driver {
				t.Error("Finalize is not deterministic")
			}
		})
	}
}

// TSD §11 properties: the final total never exceeds the upfront total unless there is a
// waiting fee; rounding moves the total by at most RM 0.05; the ledger identity holds.
func TestFinalizeProperties(t *testing.T) {
	p, c, _ := kul(t)
	rapid.Check(t, func(t *rapid.T) {
		tier := rapid.SampledFrom(c.Tiers).Draw(t, "tier")
		r, _ := p.Rule("KUL", tier)
		dist := rapid.IntRange(100, 80000).Draw(t, "dist")
		dur := rapid.IntRange(60, 7200).Draw(t, "dur")
		in := QuoteInput{Rule: r, DistanceM: dist, DurationS: dur, SurgeX10: rapid.IntRange(10, 20).Draw(t, "surge"),
			Surcharges: rapid.SampledFrom([]int64{0, 400}).Draw(t, "surcharge"), Carried: 10 * rapid.Int64Range(0, 100).Draw(t, "carried")}
		if rapid.Bool().Draw(t, "range") {
			in.Range, in.DurationP90S = true, dur+rapid.IntRange(0, 3600).Draw(t, "p90extra")
		}
		var planned []Toll
		for i := range rapid.IntRange(0, 2).Draw(t, "tolls") {
			tl := Toll{Entry: string(rune('A' + i)), AmountMinor: rapid.Int64Range(50, 1500).Draw(t, "toll")}
			planned = append(planned, tl)
			in.Tolls += tl.AmountMinor
		}
		if rapid.Bool().Draw(t, "promo") {
			pr := Promo{CampaignID: "c", Kind: rapid.SampledFrom([]string{PromoPercent, PromoFixed}).Draw(t, "kind")}
			if pr.Kind == PromoPercent {
				pr.Value, pr.CapMinor = rapid.Int64Range(1, 100).Draw(t, "pct"), rapid.Int64Range(0, 2000).Draw(t, "cap")
			} else {
				pr.Value = rapid.Int64Range(1, 5000).Draw(t, "fixed")
			}
			in.Promo = &pr
		}
		if rapid.Bool().Draw(t, "voucher") {
			in.Voucher = rapid.Int64Range(1, 6000).Draw(t, "voucher_minor")
		}
		u := Quote(in)
		s := Snapshot{City: "KUL", Tier: tier, DistanceM: dist, DurationS: dur, DurationP90S: in.DurationP90S, SurgeX10: in.SurgeX10, IsRange: u.IsRange,
			Lines: u.Lines, Low: u.Low, PlannedTolls: planned, Promo: in.Promo, ReservedDiscount: u.Lines.Promo, Voucher: u.Lines.Voucher}
		a := Actuals{Present: rapid.Bool().Draw(t, "present"), DistanceM: rapid.IntRange(0, 120000).Draw(t, "adist"),
			DurationS: rapid.IntRange(0, 14400).Draw(t, "adur"), Confidence: rapid.Float64Range(0, 1).Draw(t, "conf")}
		for _, tl := range planned { // crossed at the quoted rate, or skipped
			if rapid.Bool().Draw(t, "crossed") {
				a.Crossings = append(a.Crossings, tl)
			}
		}
		if rapid.Bool().Draw(t, "unplanned") {
			a.Crossings = append(a.Crossings, Toll{Entry: "Z", AmountMinor: 300})
		}
		wait := rapid.SampledFrom([]int{0, 0, rapid.IntRange(1, 1800).Draw(t, "wait")}).Draw(t, "waitS")
		b := Finalize(p, c, r, s, a, wait)

		if wait == 0 && b.Rider.Total() > u.Total() {
			t.Fatalf("final %d above upfront %d: %+v", b.Rider.Total(), u.Total(), b)
		}
		if b.Rider.Rounding < -5 || b.Rider.Rounding > 5 || b.Rider.Total()%10 != 0 && in.Carried%10 == 0 {
			t.Fatalf("rounding %d, total %d", b.Rider.Rounding, b.Rider.Total())
		}
		if b.Rider.Promo > s.ReservedDiscount {
			t.Fatalf("discount %d above reserved %d", b.Rider.Promo, s.ReservedDiscount)
		}
		if v := b.Rider.Voucher; v > s.Voucher || v > in.Voucher || v%10 != 0 || b.Rider.Total() < 0 {
			t.Fatalf("voucher %d (quoted %d, held %d), total %d", v, s.Voucher, in.Voucher, b.Rider.Total())
		}
		l := b.Rider
		lhs := (l.Total() - l.Carried) + l.Promo + l.Voucher + b.Driver.Topup
		rhs := b.Driver.Net() + b.Driver.Commission + l.BookingFee + l.Surcharges + l.Rounding
		if lhs != rhs {
			t.Fatalf("ledger identity: %d != %d (%+v %+v)", lhs, rhs, l, b.Driver)
		}
	})
}

func TestQuoteRange(t *testing.T) {
	_, _, r := kul(t)
	u := Quote(QuoteInput{Rule: r, DistanceM: 8000, DurationS: 900, DurationP90S: 1500, Range: true})
	if !u.IsRange || u.Low.Total() != 1120 || u.Total() != 1320 {
		t.Fatalf("range %v low %d high %d", u.IsRange, u.Low.Total(), u.Total())
	}
	if m := Quote(QuoteInput{Rule: r, DistanceM: 300, DurationS: 60}); m.Lines.TripFare() != r.MinimumMinor || m.Total() != 600 {
		t.Fatalf("minimum fare: trip %d total %d", m.Lines.TripFare(), m.Total())
	}
}

func TestRound10(t *testing.T) {
	for in, want := range map[int64]int64{0: 0, 4: 0, 5: 10, 14: 10, 15: 20, 1234: 1230, 1235: 1240, -5: -10} {
		if got := Round10(in); got != want {
			t.Errorf("Round10(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestPromoDiscount(t *testing.T) {
	for _, tc := range []struct {
		p    Promo
		base int64
		want int64
	}{
		{Promo{Kind: PromoPercent, Value: 20}, 1500, 300},
		{Promo{Kind: PromoPercent, Value: 20, CapMinor: 250}, 1500, 250},
		{Promo{Kind: PromoFixed, Value: 500}, 1500, 500},
		{Promo{Kind: PromoFixed, Value: 500}, 300, 300},
		{Promo{Kind: "BOGUS", Value: 500}, 300, 0},
	} {
		if got := tc.p.Discount(tc.base); got != tc.want {
			t.Errorf("%+v on %d = %d, want %d", tc.p, tc.base, got, tc.want)
		}
	}
}

func TestCampaignCheck(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	c := Campaign{State: CampaignActive, Cities: []string{"KUL"}, UsesPerRider: 1, BudgetMinor: 1000, SpentMinor: 0,
		StartsAt: now.Add(-time.Hour), EndsAt: now.Add(time.Hour)}
	for _, tc := range []struct {
		name string
		mod  func(*Campaign)
		city string
		uses int
		at   time.Time
		want string
	}{
		{"ok", nil, "KUL", 0, now, ""},
		{"other city", nil, "PEN", 0, now, ReasonPromoInvalid},
		{"not started", nil, "KUL", 0, now.Add(-2 * time.Hour), ReasonPromoInvalid},
		{"ended", nil, "KUL", 0, now.Add(time.Hour), ReasonPromoInvalid},
		{"paused", func(c *Campaign) { c.State = "PAUSED" }, "KUL", 0, now, ReasonPromoInvalid},
		{"used", nil, "KUL", 1, now, ReasonPromoNoLongerValid},
		{"spent", func(c *Campaign) { c.SpentMinor = 1000 }, "KUL", 0, now, ReasonPromoBudgetExhausted},
	} {
		cc := c
		if tc.mod != nil {
			tc.mod(&cc)
		}
		if got := cc.Check(tc.city, tc.uses, tc.at); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestSurgeStep(t *testing.T) {
	for _, tc := range []struct {
		prev, target, cap int
		emergency         bool
		want              int
	}{
		{10, 20, 20, false, 12}, // at most +0.2
		{18, 10, 20, false, 16}, // at most -0.2
		{10, 5, 20, false, 10},  // floor
		{19, 25, 20, false, 20}, // cap
		{18, 18, 15, false, 15}, // a lowered cap applies at once
		{18, 20, 20, true, 10},  // emergency cap at once, no smoothing down
		{0, 13, 20, false, 12},  // a new cell starts from 1.0
	} {
		if got := Step(tc.prev, tc.target, tc.cap, tc.emergency, 10); got != tc.want {
			t.Errorf("Step(%d → %d, cap %d, emergency %v) = %d, want %d", tc.prev, tc.target, tc.cap, tc.emergency, got, tc.want)
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		prev, target := rapid.IntRange(0, 40).Draw(t, "prev"), rapid.IntRange(0, 40).Draw(t, "target")
		cp, em := rapid.IntRange(10, 30).Draw(t, "cap"), rapid.Bool().Draw(t, "emergency")
		got := Step(prev, target, cp, em, 10)
		if got < 10 || got > cp || (em && got != 10) || (!em && prev >= 10 && prev <= cp && (got-prev > MaxStepX10 || prev-got > MaxStepX10)) {
			t.Fatalf("Step(%d, %d, %d, %v) = %d", prev, target, cp, em, got)
		}
	})
}

func TestSurgeCurveSmoothDecay(t *testing.T) {
	_, c, _ := kul(t)
	for ratio, want := range map[float64]int{0: 10, 1: 10, 1.5: 12, 2: 13, 2.5: 15, 4: 20, 9: 20} {
		if got := c.Target(ratio); got != want {
			t.Errorf("Target(%v) = %d, want %d", ratio, got, want)
		}
	}
	if got := Smooth(6, []float64{0, 0, 0, 0, 0, 0}); got != 4 {
		t.Errorf("Smooth of a lone busy cell = %v, want 4", got)
	}
	if got := Smooth(3, []float64{3, 3, 3, 3, 3, 3}); got != 3 {
		t.Errorf("Smooth of a flat area = %v, want 3", got)
	}
	if c.Demand(CellWindow{Bookings: 2, Riders: 10, NoDriver: 1}) != 6 {
		t.Error("demand weights")
	}
	for age, want := range map[time.Duration]int{time.Minute: 18, 5 * time.Minute: 18, 6 * time.Minute: 16, 9 * time.Minute: 10, time.Hour: 10} {
		if got := Decay(18, age); got != want {
			t.Errorf("Decay(1.8, %v) = %d, want %d", age, got, want)
		}
	}
}

// TSD §5.7: a fare review replays Finalize with one input corrected and says whether the
// inputs support the correction.
func TestReview(t *testing.T) {
	p, c, r := kul(t)
	ranged := Quote(QuoteInput{Rule: r, DistanceM: 8000, DurationS: 900, DurationP90S: 1500, Range: true})
	rs := Snapshot{City: "KUL", Tier: "car", DistanceM: 8000, DurationS: 900, DurationP90S: 1500, SurgeX10: 10, IsRange: true,
		Lines: ranged.Lines, Low: ranged.Low}
	plain := Quote(QuoteInput{Rule: r, DistanceM: 8000, DurationS: 900})
	ps := Snapshot{City: "KUL", Tier: "car", DistanceM: 8000, DurationS: 900, SurgeX10: 10, Lines: plain.Lines, Low: plain.Lines}
	ok := func(d, s int) Actuals { return Actuals{Present: true, DistanceM: d, DurationS: s, Confidence: 0.9} }

	for _, tc := range []struct {
		name            string
		in              ReviewInput
		orig, corrected int64
		evidence        bool
	}{
		{"detour on a range is replayed on the planned route", ReviewInput{Snapshot: rs, Actuals: ok(12000, 1500),
			Correction: ReviewRouteDetour}, 1320, 1120, true},
		{"no detour without a confident match", ReviewInput{Snapshot: rs, Actuals: Actuals{Present: true, DistanceM: 12000,
			DurationS: 1500, Confidence: 0.4}, Correction: ReviewRouteDetour}, 1320, 1320, false},
		{"a fixed fare does not rise with a detour", ReviewInput{Snapshot: ps, Actuals: ok(12000, 1000),
			Correction: ReviewRouteDetour}, 1120, 1120, true},
		{"unplanned tolls were never the rider's", ReviewInput{Snapshot: ps, Actuals: Actuals{Present: true, DistanceM: 8000,
			DurationS: 900, Confidence: 0.9, Crossings: []Toll{{"X", "", 250}}}, Correction: ReviewUnplannedToll}, 1120, 1120, true},
		{"unverified arrival drops the waiting, as a suggestion", ReviewInput{Snapshot: ps, Actuals: ok(8000, 900),
			BillableWaitingS: 300, Correction: ReviewFalseWaiting}, 1270, 1120, false},
		{"a verified arrival keeps the waiting", ReviewInput{Snapshot: ps, Actuals: ok(8000, 900), BillableWaitingS: 300,
			Correction: ReviewFalseWaiting, ArrivalVerified: true}, 1270, 1270, false},
		{"none reproduces", ReviewInput{Snapshot: ps, Actuals: ok(8000, 900), Correction: ReviewNone}, 1120, 1120, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, k, ev, valid := Review(p, c, r, tc.in)
			if !valid || o.Rider.Total() != tc.orig || k.Rider.Total() != tc.corrected || ev != tc.evidence {
				t.Errorf("valid %v; %d → %d evidence %v; want %d → %d %v", valid, o.Rider.Total(), k.Rider.Total(), ev,
					tc.orig, tc.corrected, tc.evidence)
			}
		})
	}
	if _, _, _, valid := Review(p, c, r, ReviewInput{Snapshot: ps, Correction: "SURGE"}); valid {
		t.Error("an unknown correction was replayed")
	}
}

// A refund voucher comes off last, in whole RM 0.10, never below zero, and the driver's
// lines do not move (PAY-BR-18; TSD §5.5 step 11).
func TestVoucher(t *testing.T) {
	p, c, r := kul(t)
	in := QuoteInput{Rule: r, DistanceM: 10000, DurationS: 1200, SurgeX10: 12, Tolls: 200}
	plain := Quote(in)
	for _, tc := range []struct{ held, want, total int64 }{{500, 500, 1300}, {505, 500, 1300}, {2500, 1800, 0}, {0, 0, 1800}} {
		in.Voucher = tc.held
		u := Quote(in)
		if u.Lines.Voucher != tc.want || u.Total() != tc.total {
			t.Fatalf("held %d: voucher %d total %d, want %d %d", tc.held, u.Lines.Voucher, u.Total(), tc.want, tc.total)
		}
		s := Snapshot{City: "KUL", Tier: "car", DistanceM: 10000, DurationS: 1200, SurgeX10: 12, Lines: u.Lines, Low: u.Low,
			PlannedTolls: []Toll{{"P1", "P2", 200}}, Voucher: u.Lines.Voucher}
		b := Finalize(p, c, r, s, Actuals{Present: true, DistanceM: 10000, DurationS: 1200, Confidence: 0.95,
			Crossings: []Toll{{"P1", "P2", 200}}}, 0)
		if b.Rider.Voucher != tc.want || b.Rider.Total() != tc.total || b.Driver.Net() != u.DriverEstimate(r) ||
			u.DriverEstimate(r) != plain.DriverEstimate(r) {
			t.Fatalf("held %d: final voucher %d total %d net %d", tc.held, b.Rider.Voucher, b.Rider.Total(), b.Driver.Net())
		}
	}
}
