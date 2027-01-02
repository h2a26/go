package app_test

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/valkey-io/valkey-go"
	"google.golang.org/protobuf/proto"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/internal/valkeyx/valkeytest"
	"github.com/h2a26/go/services/pricing/internal/adapters/devmaps"
	"github.com/h2a26/go/services/pricing/internal/adapters/geostore"
	"github.com/h2a26/go/services/pricing/internal/adapters/postgres"
	"github.com/h2a26/go/services/pricing/internal/adapters/signing"
	"github.com/h2a26/go/services/pricing/internal/app"
	"github.com/h2a26/go/services/pricing/internal/domain"
	"github.com/h2a26/go/services/pricing/internal/geo"
	"github.com/h2a26/go/services/pricing/migrations"
)

type fakeSupply struct {
	mu  sync.Mutex
	m   map[string][]geo.Point
	err error
}

func (f *fakeSupply) NearbySupply(_ context.Context, _ geo.Point, tiers []string, _ int) (map[string][]geo.Point, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string][]geo.Point{}
	for _, t := range tiers {
		if ps, ok := f.m[t]; ok {
			out[t] = ps
		}
	}
	return out, f.err
}

type fakeEvents struct {
	mu  sync.Mutex
	got []*pricingv1.SurgeUpdated
}

func (f *fakeEvents) SurgeUpdated(_ context.Context, e *pricingv1.SurgeUpdated) error {
	f.mu.Lock()
	f.got = append(f.got, e)
	f.mu.Unlock()
	return nil
}

type env struct {
	svc    *app.Service
	clk    *clock.Fake
	vk     valkey.Client
	pool   *pgxpool.Pool
	promos postgres.Promos
	supply *fakeSupply
	events *fakeEvents
	maps   *devmaps.Maps
	city   string
	centre geo.Point
	signer *signing.Signer
}

// slotKey counts the test cities ever made against the shared Valkey.
const slotKey = "test:pricing:slot"

// setup gives each test its own city and its own cells, so surge, demand and supply keys
// in the shared Valkey never collide. Surge and ecap keys are per city, but demand, rider
// and supply keys are per res-7 cell, so cities must not share cells or their neighbours:
// a slot from a shared counter (unique across tests, -count runs, and runs of other
// processes at the same time) puts each city 0.5° of longitude (55 km) from the next on
// 6°N, between 170°W and 79.5°E, away from where location and dispatch tests put drivers.
// The disk is 15 km plus a ring of neighbours. Slots repeat after 500 cities, long after
// that cell's 30-minute demand keys have expired.
func setup(t *testing.T) *env {
	t.Helper()
	vk := valkeytest.Client(t)
	pool := pgtest.Pool(t, migrations.FS)
	slot, err := vk.Do(context.Background(), vk.B().Incr().Key(slotKey).Build()).AsInt64()
	if err != nil {
		t.Fatal(err)
	}
	city := "T" + strconv.FormatInt(slot, 10)
	centre := geo.FromDeg(6, -170+float64(slot%500)*0.5)

	base := domain.DefaultParams()
	p := base
	p.Version = "test-" + city
	p.Cities = map[string]domain.City{city: base.Cities["KUL"]}
	p.Rules = map[string]domain.FareRule{}
	for k, r := range base.Rules {
		var tier string
		if _, err := fmt.Sscanf(k, "KUL/%s", &tier); err != nil {
			t.Fatal(err)
		}
		p.Rules[city+"/"+tier] = r
	}
	c := p.Cities[city]
	c.Surcharges = map[string]int64{city + "-AIR": 400}
	p.Cities[city] = c
	cat := domain.DefaultCatalog()
	cat.Cities = map[string]domain.CityCatalog{city: cat.Cities["KUL"]}
	cat.Version = "pricing.catalog@/v1"

	signer, err := signing.Generate()
	if err != nil {
		t.Fatal(err)
	}
	keys := &postgres.Keys{Pool: pool}
	if err := keys.Register(context.Background(), signer.Kid(), signer.Public(), time.Now()); err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(time.Now())
	m := &devmaps.Maps{Regions: 6, Confidence: 0.8, Cities: []devmaps.City{{Code: city,
		Area:  devmaps.Area{ID: city, Centre: centre, RadiusM: 15000},
		Zones: []devmaps.Area{{ID: city + "-AIR", Centre: geo.FromDeg(5+0, 116+0), RadiusM: 1}}}}}
	e := &env{clk: clk, vk: vk, pool: pool, promos: postgres.Promos{Pool: pool}, supply: &fakeSupply{m: map[string][]geo.Point{}},
		events: &fakeEvents{}, maps: m, city: city, centre: centre, signer: signer}
	store := geostore.Store{Client: vk}
	e.svc = app.New(app.Deps{Maps: mapsRef{m}, Supply: e.supply, Quotes: store, Surges: store, Events: e.events,
		Promos: e.promos, PromoBlocks: e.promos, Vouchers: postgres.Vouchers{Pool: pool}, VoucherCache: store, CarryCache: store, Signer: signer, Keys: keys, Tolls: &postgres.Tolls{Pool: pool}, Clock: clk, Params: p, Catalog: cat,
		ParamsVersion: func(_ context.Context, v string) (domain.Params, error) {
			if v == p.Version {
				return p, nil
			}
			return domain.ParamsVersion(v)
		},
		Budgets: app.Budgets{Zones: time.Second, Route: time.Second, Supply: time.Second, Promo: time.Second}})
	t.Cleanup(func() {
		ctx := context.Background()
		for _, tier := range c.Tiers {
			vk.Do(ctx, vk.B().Del().Key("surge:"+city+":"+tier).Build())
		}
		vk.Do(ctx, vk.B().Del().Key("ecap:"+city).Build())
	})
	return e
}

// mapsRef lets a test change the stand-in's confidence after setup.
type mapsRef struct{ m *devmaps.Maps }

func (r mapsRef) LookupZones(ctx context.Context, a, b geo.Point) (app.Zones, error) {
	return r.m.LookupZones(ctx, a, b)
}
func (r mapsRef) Route(ctx context.Context, a, b geo.Point) (app.Route, error) {
	return r.m.Route(ctx, a, b)
}
func (r mapsRef) Matrix(ctx context.Context, f []geo.Point, to geo.Point) ([]int, error) {
	return r.m.Matrix(ctx, f, to)
}
func (r mapsRef) CityCells(ctx context.Context, c string) ([]string, error) {
	return r.m.CityCells(ctx, c)
}

func (e *env) offset(dLatM, dLngM float64) geo.Point {
	lat, lng := e.centre.Deg()
	return geo.FromDeg(lat+dLatM/111_320, lng+dLngM/111_320)
}

func (e *env) quote(t *testing.T, rider string, promo string, tiers ...string) ([]app.Offer, string) {
	t.Helper()
	offers, reason, err := e.svc.CreateQuotes(context.Background(), app.QuoteRequest{RiderID: rider, Pickup: e.centre,
		Dropoff: e.offset(6000, 3000), Tiers: tiers, PromoCode: promo})
	if err != nil {
		t.Fatal(err)
	}
	return offers, reason
}

func reason(err error) string { return apperr.ReasonOf(err) }

func TestQuoteClaimFinalize(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	rider := uuid.NewString()
	e.supply.m["car"] = []geo.Point{e.offset(800, 0), e.offset(300, 0)}
	e.supply.m["car_xl"] = []geo.Point{e.offset(2000, 0)}

	offers, promoReason := e.quote(t, rider, "")
	if len(offers) != 3 || promoReason != "" {
		t.Fatalf("offers %d, promo reason %q", len(offers), promoReason)
	}
	byTier := map[string]*pricingv1.Quote{}
	for _, o := range offers {
		byTier[o.Quote.GetTier()] = o.Quote
	}
	car, plus, xl := byTier["car"], byTier["car_plus"], byTier["car_xl"]
	if car.GetPickupEtaS() <= 0 || car.GetNoSupply() || !plus.GetNoSupply() || xl.GetPickupEtaS() <= car.GetPickupEtaS() {
		t.Errorf("etas: car %d/%v plus %v xl %d", car.GetPickupEtaS(), car.GetNoSupply(), plus.GetNoSupply(), xl.GetPickupEtaS())
	}
	if car.GetTotalMinor() >= plus.GetTotalMinor() || plus.GetTotalMinor() >= xl.GetTotalMinor() || car.GetTotalMinor()%10 != 0 {
		t.Errorf("totals car %d plus %d xl %d", car.GetTotalMinor(), plus.GetTotalMinor(), xl.GetTotalMinor())
	}
	if car.GetIsRange() || car.GetSurgeMultiplier() != 1 || car.GetKid() != e.signer.Kid() || car.GetDispatchRegionId() < 0 {
		t.Errorf("quote %+v", car)
	}
	// The quoted lines are the domain's for the route.
	r, _ := e.maps.Route(ctx, e.centre, e.offset(6000, 3000))
	rule, _ := domain.DefaultParams().Rule("KUL", "car")
	if want := domain.Quote(domain.QuoteInput{Rule: rule, DistanceM: r.DistanceM, DurationS: r.DurationS}).Total(); car.GetTotalMinor() != want {
		t.Errorf("car total %d, want %d", car.GetTotalMinor(), want)
	}

	// Claim: the stored copy verifies for its rider only.
	_, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: car.GetQuoteId(), RequestID: "r1", RiderID: uuid.NewString()})
	if reason(err) != app.ReasonQuoteRiderMismatch {
		t.Fatalf("other rider: %v", err)
	}
	q, signed, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: car.GetQuoteId(), RequestID: "r1", RiderID: rider})
	if err != nil || q.GetTotalMinor() != car.GetTotalMinor() || len(signed) == 0 {
		t.Fatalf("claim: %v", err)
	}
	keys, err := e.svc.QuoteKeys(ctx, false)
	if err != nil || len(keys) != 1 || keys[0].Kid != e.signer.Kid() {
		t.Fatalf("keys %v %v", keys, err)
	}

	// FinalizeFare on the snapshot: as quoted when the trip went as planned; the 1.5×
	// duration top-up when it took twice as long.
	b, ver, err := e.svc.FinalizeFare(ctx, app.FinalizeRequest{Snapshot: signed, Actuals: &pricingv1.Actuals{
		MatchedDistanceM: int32(r.DistanceM), MatchedDurationS: int32(r.DurationS), MatchConfidence: 0.9}})
	if err != nil || b.Rider.Total() != car.GetTotalMinor() || len(b.Flags) != 0 || ver != q.GetParamsVersion() {
		t.Fatalf("finalize: %v total %d flags %v", err, b.Rider.Total(), b.Flags)
	}
	b, _, err = e.svc.FinalizeFare(ctx, app.FinalizeRequest{Snapshot: signed, Actuals: &pricingv1.Actuals{
		MatchedDistanceM: int32(r.DistanceM), MatchedDurationS: int32(2 * r.DurationS), MatchConfidence: 0.9}})
	if err != nil || b.Rider.Total() != car.GetTotalMinor() || b.Driver.Topup != int64((r.DurationS*20+30)/60) {
		t.Fatalf("top-up: %v total %d topup %d", err, b.Rider.Total(), b.Driver.Topup)
	}

	// A change of the fees leaves the trips that are booked alone: trip asks for its quote's version.
	dearer := e.svc.Params
	dearer.Version, dearer.Rules = "dearer", maps.Clone(dearer.Rules)
	rc := dearer.Rules[e.city+"/car"]
	rc.CancelFeeMinor, rc.NoShowFeeMinor, rc.WaitPerMinMinor = 900, 950, 99
	dearer.Rules[e.city+"/car"] = rc
	before := e.svc.Params
	e.svc.Params = dearer
	now, err := e.svc.Fees(ctx, e.city, "car", "")
	booked, berr := e.svc.Fees(ctx, e.city, "car", q.GetParamsVersion())
	if err != nil || berr != nil || now.CancelFee != 900 || now.NoShowFee != 950 || now.WaitPerMin != 99 ||
		booked.CancelFee != 500 || booked.NoShowFee != 500 || booked.WaitPerMin != 30 || booked.ParamsVersion != q.GetParamsVersion() {
		t.Fatalf("fees now %+v %v, of the booking %+v %v", now, err, booked, berr)
	}
	e.svc.Params = before

	// A tampered snapshot is refused.
	var sq pricingv1.SignedQuote
	_ = proto.Unmarshal(signed, &sq)
	var tq pricingv1.Quote
	_ = proto.Unmarshal(sq.GetQuote(), &tq)
	tq.TotalMinor -= 500
	sq.Quote, _ = proto.Marshal(&tq)
	bad, _ := proto.Marshal(&sq)
	if _, _, err := e.svc.FinalizeFare(ctx, app.FinalizeRequest{Snapshot: bad}); reason(err) != app.ReasonQuoteInvalid {
		t.Fatalf("tampered finalize: %v", err)
	}

	// A validly signed snapshot whose total its parameter version does not rebuild (fare
	// code or parameters changed under a stored version) is refused, not charged.
	tq.TotalMinor += 500 + 70
	inner, _ := proto.MarshalOptions{Deterministic: true}.Marshal(&tq)
	resigned, _ := proto.Marshal(&pricingv1.SignedQuote{Quote: inner, Signature: e.signer.Sign(inner)})
	if _, _, err := e.svc.FinalizeFare(ctx, app.FinalizeRequest{Snapshot: resigned}); err == nil || apperr.KindOf(err) != apperr.Internal {
		t.Fatalf("inconsistent snapshot: %v", err)
	}

	// Without the stored copy, the caller's signed copy is verified instead; a tampered
	// one is refused; with neither, the quote has expired.
	e.vk.Do(ctx, e.vk.B().Del().Key("q:{"+plus.GetQuoteId()+"}").Build())
	plusSigned := offers[1].Signed
	if _, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: plus.GetQuoteId(), RequestID: "r2", RiderID: rider}); reason(err) != app.ReasonQuoteExpired {
		t.Fatalf("no copy: %v", err)
	}
	if _, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: plus.GetQuoteId(), RequestID: "r2", RiderID: rider, Signed: plusSigned}); err != nil {
		t.Fatalf("caller's copy: %v", err)
	}
	if _, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: car.GetQuoteId(), RequestID: "r3", RiderID: rider, Signed: bad}); err != nil {
		t.Fatalf("the stored copy wins over the caller's: %v", err)
	}

	// Expiry: PRC-P-01 after quoting.
	e.clk.Advance(10*time.Minute + time.Second)
	if _, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: xl.GetQuoteId(), RequestID: "r4", RiderID: rider}); reason(err) != app.ReasonQuoteExpired {
		t.Fatalf("expired: %v", err)
	}
}

func TestQuoteRangesAndFallbacks(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.maps.Confidence = 0.5 // below PRC-P-15
	e.supply.err = apperr.New(apperr.Unavailable, "", "location down")
	offers, _ := e.quote(t, uuid.NewString(), "", "car")
	q := offers[0].Quote
	if !q.GetIsRange() || q.GetTotalLowMinor() >= q.GetTotalHighMinor() || q.GetTotalMinor() != q.GetTotalHighMinor() {
		t.Fatalf("range: %v %d..%d total %d", q.GetIsRange(), q.GetTotalLowMinor(), q.GetTotalHighMinor(), q.GetTotalMinor())
	}
	if q.GetPickupEtaS() != 0 || q.GetNoSupply() {
		t.Fatalf("eta without location: %d %v", q.GetPickupEtaS(), q.GetNoSupply())
	}
	// Outside the service area.
	_, _, err := e.svc.CreateQuotes(ctx, app.QuoteRequest{RiderID: "r", Pickup: e.centre, Dropoff: e.offset(40000, 0)})
	if reason(err) != app.ReasonOutOfServiceArea {
		t.Fatalf("out of area: %v", err)
	}
	if _, _, err := e.svc.CreateQuotes(ctx, app.QuoteRequest{RiderID: "r", Pickup: e.centre, Dropoff: e.offset(100, 0), Tiers: []string{"boat"}}); reason(err) != app.ReasonTierNotOffered || apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("unknown tier: %v", err)
	}
	// The catalog (SVC-FR-01): by city or by a point inside it, in catalog order; a type the
	// city stops quoting leaves the list and cannot be quoted.
	byPoint, err := e.svc.GetCatalog(ctx, "", &e.centre)
	if err != nil || byPoint.City != e.city || len(byPoint.Catalog.Types) != 3 || byPoint.Catalog.Types[1].ID != "car_plus" {
		t.Fatalf("catalog by point: %+v %v", byPoint, err)
	}
	if _, err := e.svc.GetCatalog(ctx, "", &geo.Point{}); reason(err) != app.ReasonOutOfServiceArea {
		t.Fatalf("catalog outside the area: %v", err)
	}
	c := e.svc.Params.Cities[e.city]
	c.Tiers = []string{"car", "car_xl"}
	e.svc.Params.Cities[e.city] = c
	if got, _ := e.svc.GetCatalog(ctx, e.city, nil); len(got.Catalog.Types) != 2 {
		t.Fatalf("catalog without Plus: %+v", got.Catalog.Types)
	}
	if _, _, err := e.svc.CreateQuotes(ctx, app.QuoteRequest{RiderID: "r", Pickup: e.centre, Dropoff: e.offset(100, 0), Tiers: []string{"car_plus"}}); reason(err) != app.ReasonTierNotOffered {
		t.Fatalf("quote for a type not offered: %v", err)
	}
	c.Tiers = []string{"car", "car_plus", "car_xl"}
	e.svc.Params.Cities[e.city] = c
	// Tolls on the route are charged at the rate in force; a crossing off the plan is not.
	pgtest.Exec(t, e.pool, `INSERT INTO toll_rates (id, system, entry_plaza_id, vehicle_class, amount_minor, valid_from, source)
		VALUES (gen_random_uuid(), 'OPEN', 'PLZ-1', 1, 210, now() - interval '1 day', 'test')`)
	signed := offers[0].Signed
	b, _, err := e.svc.FinalizeFare(ctx, app.FinalizeRequest{Snapshot: signed, Actuals: &pricingv1.Actuals{
		MatchedDistanceM: q.GetRoute().GetDistanceM(), MatchedDurationS: q.GetRoute().GetDurationS(), MatchConfidence: 0.9,
		Tolls: []*pricingv1.TollCrossing{{EntryPlazaId: "PLZ-1", AtMs: time.Now().UnixMilli()}}}})
	if err != nil || b.Driver.UnreimbursedTolls != 210 || b.Rider.Tolls != 0 || b.Rider.Total() != q.GetTotalLowMinor() {
		t.Fatalf("unplanned toll: %v %+v %+v", err, b.Rider, b.Driver)
	}
}

func (e *env) campaign(t *testing.T, kind string, value, budget int64, uses int) string {
	t.Helper()
	code := "T" + strconv.Itoa(rand.IntN(1_000_000_000))
	id, err := e.promos.CreateCampaign(context.Background(), domain.Campaign{Code: code, Kind: kind, Value: value,
		Cities: []string{e.city}, UsesPerRider: uses, BudgetMinor: budget, StartsAt: time.Now().Add(-time.Hour),
		EndsAt: time.Now().Add(time.Hour)}, "test")
	if err != nil {
		t.Fatal(err)
	}
	return code + "|" + id
}

func split(c string) (code, id string) {
	for i := range c {
		if c[i] == '|' {
			return c[:i], c[i+1:]
		}
	}
	return c, ""
}

// TSD §11: 200 parallel ClaimQuote on one promo with budget for 50 → exactly 50 reserved.
func TestPromoBudgetUnderConcurrency(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	code, id := split(e.campaign(t, domain.PromoFixed, 300, 50*300, 1))
	type claim struct{ quote, rider string }
	claims := make([]claim, 200)
	for i := range claims {
		rider := uuid.NewString()
		offers, reason := e.quote(t, rider, code, "car")
		if reason != "" || offers[0].Quote.GetPromoDiscountMinor() != 300 {
			t.Fatalf("promo quote: %q %d", reason, offers[0].Quote.GetPromoDiscountMinor())
		}
		claims[i] = claim{offers[0].Quote.GetQuoteId(), rider}
	}
	var mu sync.Mutex
	outcomes := map[string]int{}
	var won []claim
	var wg sync.WaitGroup
	for _, c := range claims {
		wg.Go(func() {
			_, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: c.quote, RequestID: "req-" + c.quote, RiderID: c.rider})
			mu.Lock()
			outcomes[reason(err)]++
			if err == nil {
				won = append(won, c)
			}
			if err != nil && reason(err) == "" {
				outcomes[err.Error()]++
			}
			mu.Unlock()
		})
	}
	wg.Wait()
	if outcomes[""] != 50 || outcomes[domain.ReasonPromoBudgetExhausted] != 150 {
		t.Fatalf("outcomes %v", outcomes)
	}
	if spent, _ := e.promos.Spent(ctx, id); spent != 50*300 {
		t.Fatalf("spent %d", spent)
	}
	// A retry of a reserved claim succeeds and reserves nothing more, budget gone or not.
	for _, c := range won[:5] {
		if _, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: c.quote, RequestID: "req-" + c.quote, RiderID: c.rider}); err != nil {
			t.Fatalf("retry: %v", err)
		}
	}
	if spent, _ := e.promos.Spent(ctx, id); spent != 50*300 {
		t.Fatalf("spent after retries %d", spent)
	}
	// The budget is gone, so new quotes are told so and carry no promo.
	e.clk.Advance(31 * time.Second) // past the campaign cache
	offers, r := e.quote(t, uuid.NewString(), code, "car")
	if r != domain.ReasonPromoBudgetExhausted || offers[0].Quote.GetPromoCampaignId() != "" {
		t.Fatalf("exhausted quote: %q", r)
	}
}

func TestPromoOnePerRiderAndLifecycle(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	code, id := split(e.campaign(t, domain.PromoPercent, 20, 100_000, 1))
	rider := uuid.NewString()
	a, _ := e.quote(t, rider, code, "car")
	b, _ := e.quote(t, rider, code, "car")
	qa, qb := a[0].Quote, b[0].Quote
	if qa.GetPromoDiscountMinor() <= 0 || qa.GetPromo().GetKind() != domain.PromoPercent {
		t.Fatalf("promo quote %+v", qa)
	}
	if _, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: qa.GetQuoteId(), RequestID: "a", RiderID: rider}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: qb.GetQuoteId(), RequestID: "b", RiderID: rider}); reason(err) != domain.ReasonPromoNoLongerValid {
		t.Fatalf("second use: %v", err)
	}
	if _, err := e.svc.CheckPromo(ctx, rider, code, e.city); reason(err) != domain.ReasonPromoNoLongerValid {
		t.Fatalf("CheckPromo after use: %v", err)
	}
	if c, err := e.svc.CheckPromo(ctx, uuid.NewString(), code, e.city); err != nil || c.ID != id {
		t.Fatalf("CheckPromo: %v", err)
	}

	// TripRequested names the trip; TripCancelled gives the budget back, once.
	trip := uuid.NewString()
	ev := app.TripRequested{EventID: uuid.NewString(), TripID: trip, RiderID: rider, QuoteID: qa.GetQuoteId(), Tier: "car",
		Pickup: e.centre, At: e.clk.Now()}
	if err := e.svc.AttachTrip(ctx, ev); err != nil {
		t.Fatal(err)
	}
	cancelID := uuid.NewString()
	for range 2 { // redelivery
		if err := e.svc.TripCancelled(ctx, cancelID, trip); err != nil {
			t.Fatal(err)
		}
	}
	if spent, _ := e.promos.Spent(ctx, id); spent != 0 {
		t.Fatalf("spent after cancel %d", spent)
	}
	// Released, so the rider may use it again.
	if _, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: qb.GetQuoteId(), RequestID: "b", RiderID: rider}); err != nil {
		t.Fatalf("after release: %v", err)
	}
	trip2 := uuid.NewString()
	if err := e.svc.AttachTrip(ctx, app.TripRequested{EventID: uuid.NewString(), TripID: trip2, QuoteID: qb.GetQuoteId()}); err != nil {
		t.Fatal(err)
	}
	// FareFinalized settles at the final discount, at most the reserved one.
	if err := e.svc.FareFinalized(ctx, uuid.NewString(), trip2, qb.GetPromoDiscountMinor()-50); err != nil {
		t.Fatal(err)
	}
	if spent, _ := e.promos.Spent(ctx, id); spent != qb.GetPromoDiscountMinor()-50 {
		t.Fatalf("spent after consume %d", spent)
	}
	var events int
	if err := e.pool.QueryRow(ctx, "SELECT count(*) FROM outbox WHERE topic = $1", postgres.TopicPromo).Scan(&events); err != nil || events != 4 {
		t.Fatalf("promo events %d (%v): redeemed, released, redeemed, consumed", events, err)
	}
}

func TestPromoOrphansAndDegradedBooking(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	code, id := split(e.campaign(t, domain.PromoFixed, 400, 400, 5)) // budget for one
	rider := uuid.NewString()
	a, _ := e.quote(t, rider, code, "car")
	b, _ := e.quote(t, rider, code, "car")
	qa, qb := a[0].Quote, b[0].Quote

	// Claimed, but trip's transaction never committed: released after 15 minutes.
	if _, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: qa.GetQuoteId(), RequestID: "a", RiderID: rider}); err != nil {
		t.Fatal(err)
	}
	if n, err := e.svc.ReleaseOrphans(ctx); err != nil || n != 0 {
		t.Fatalf("early sweep: %d %v", n, err)
	}
	e.clk.Advance(16 * time.Minute)
	if n, err := e.svc.ReleaseOrphans(ctx); err != nil || n != 1 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	if spent, _ := e.promos.Spent(ctx, id); spent != 0 {
		t.Fatalf("spent after sweep %d", spent)
	}
	// Trip did book it after all (its TripRequested was late): reserved again for the trip.
	lateTrip := uuid.NewString()
	if err := e.svc.AttachTrip(ctx, app.TripRequested{EventID: uuid.NewString(), TripID: lateTrip, QuoteID: qa.GetQuoteId()}); err != nil {
		t.Fatal(err)
	}
	var st string
	if err := e.pool.QueryRow(ctx, "SELECT state FROM promo_redemptions WHERE quote_id = $1 AND trip_id = $2",
		qa.GetQuoteId(), lateTrip).Scan(&st); err != nil || st != "RESERVED" {
		t.Fatalf("late trip: %q %v", st, err)
	}
	if err := e.svc.TripCancelled(ctx, uuid.NewString(), lateTrip); err != nil {
		t.Fatal(err)
	}
	if spent, _ := e.promos.Spent(ctx, id); spent != 0 {
		t.Fatalf("spent after the late trip's cancel %d", spent)
	}

	// The budget is used up by another claim...
	other := uuid.NewString()
	c, _ := e.quote(t, other, code, "car")
	if _, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: c[0].Quote.GetQuoteId(), RequestID: "c", RiderID: other}); err != nil {
		t.Fatal(err)
	}
	// ...then trip books qb with local verification (pricing was down): TripRequested
	// reserves it past the budget, because the rider was shown the price.
	trip := uuid.NewString()
	ev := app.TripRequested{EventID: uuid.NewString(), TripID: trip, RiderID: rider, QuoteID: qb.GetQuoteId(), Tier: "car", At: e.clk.Now()}
	for range 2 {
		if err := e.svc.AttachTrip(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	var over bool
	var gotTrip string
	if err := e.pool.QueryRow(ctx, "SELECT over_budget, trip_id::text FROM promo_redemptions WHERE quote_id = $1",
		qb.GetQuoteId()).Scan(&over, &gotTrip); err != nil || !over || gotTrip != trip {
		t.Fatalf("degraded redemption: over %v trip %q %v", over, gotTrip, err)
	}
	if spent, _ := e.promos.Spent(ctx, id); spent != 800 {
		t.Fatalf("spent %d, want 800 (400 over budget)", spent)
	}
}

// seedSupply writes a sup7 sample as location's sampler does.
func (e *env) seedSupply(t *testing.T, cell string, at time.Time, counts map[string]int) {
	t.Helper()
	cmd := e.vk.B().Hset().Key(geostore.SupplyKey(cell, at)).FieldValue()
	for tier, n := range counts {
		cmd = cmd.FieldValue(tier, strconv.Itoa(n))
	}
	ctx := context.Background()
	if err := e.vk.Do(ctx, cmd.Build()).Error(); err != nil {
		t.Fatal(err)
	}
	e.vk.Do(ctx, e.vk.B().Pexpire().Key(geostore.SupplyKey(cell, at)).Milliseconds(600_000).Build())
}

func TestSurge(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	cell := geo.Cell(e.centre, geo.ResSurge)
	now := e.clk.Now()

	// No sample in the window: the sampler is down, nothing is written.
	if r, err := e.svc.ComputeSurge(ctx, e.city); err != nil || !r.Skipped {
		t.Fatalf("no samples: %+v %v", r, err)
	}
	e.seedSupply(t, cell, now, map[string]int{"car": 1, "car_plus": 1})
	store := geostore.Store{Client: e.vk}
	for i := range 10 { // ten bookings, the last one redelivered
		eid := uuid.NewString()
		if i == 9 {
			eid = "dup"
		}
		if err := e.svc.CountBooking(ctx, app.TripRequested{EventID: eid, TripID: e.city + "-trip-" + strconv.Itoa(i), Tier: "car", Pickup: e.centre, At: now}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.svc.CountBooking(ctx, app.TripRequested{EventID: "dup", TripID: e.city + "-trip-9", Tier: "car", Pickup: e.centre, At: now}); err != nil {
		t.Fatal(err)
	}
	for i := range 3 { // car_plus: demand 3 against one driver
		if err := e.svc.CountBooking(ctx, app.TripRequested{EventID: uuid.NewString(), TripID: e.city + "-plus-" + strconv.Itoa(i), Tier: "car_plus", Pickup: e.centre, At: now}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.svc.CountNoDriver(ctx, uuid.NewString(), e.city+"-trip-1", now); err != nil {
		t.Fatal(err)
	}
	w, err := store.ReadWindow(ctx, []string{cell}, []time.Time{now})
	if err != nil || w.Bookings[cell]["car"] != 10 || w.NoDriver[cell]["car"] != 1 || w.Supply[cell][now.Unix()/60]["car"] != 1 {
		t.Fatalf("window %+v %v", w, err)
	}

	// Demand 11 against one driver: the curve says 2.0, reached 0.2 per interval.
	// car_plus: smoothed with six quiet neighbours, demand 2 per driver → 1.3, not 3 → 1.6.
	var steps, plus []float64
	for range 6 {
		if _, err := e.svc.ComputeSurge(ctx, e.city); err != nil {
			t.Fatal(err)
		}
		m, _ := store.SurgeMap(ctx, e.city, "car")
		steps = append(steps, float64(m.Cells[cell])/10)
		mp, _ := store.SurgeMap(ctx, e.city, "car_plus")
		plus = append(plus, float64(mp.Cells[cell])/10)
	}
	if fmt.Sprint(steps) != "[1.2 1.4 1.6 1.8 2 2]" || fmt.Sprint(plus) != "[1.2 1.3 1.3 1.3 1.3 1.3]" {
		t.Fatalf("steps car %v car_plus %v", steps, plus)
	}
	if m, _ := store.SurgeMap(ctx, e.city, "car_xl"); len(m.Cells) != 0 {
		t.Fatalf("car_xl has no demand but surges: %v", m.Cells)
	}
	m, _ := store.SurgeMap(ctx, e.city, "car")
	if len(m.Cells) != 1 {
		t.Fatalf("neighbours of a lone busy cell should not surge: %v", m.Cells)
	}
	if e.events.got[len(e.events.got)-1].GetCity() != e.city {
		t.Fatal("SurgeUpdated not produced")
	}

	// Quoting sees it after a refresh, and the quote records it.
	if err := e.svc.RefreshSurge(ctx); err != nil {
		t.Fatal(err)
	}
	offers, _ := e.quote(t, uuid.NewString(), "", "car")
	if q := offers[0].Quote; q.GetSurgeMultiplier() != 2 || q.GetSurgeVersion() != m.Version || q.GetFare().GetSurgeMinor() <= 0 {
		t.Fatalf("surged quote %v %q", q.GetSurgeMultiplier(), q.GetSurgeVersion())
	}
	if sm, err := e.svc.SurgeCells(e.city, "car"); err != nil || sm.Cells[cell] != 20 {
		t.Fatalf("surge map %v %v", sm, err)
	}

	// Leader gone for 7 minutes: quoting decays 0.2 a minute after 5.
	e.clk.Advance(7 * time.Minute)
	offers, _ = e.quote(t, uuid.NewString(), "", "car")
	if got := offers[0].Quote.GetSurgeMultiplier(); got != 1.6 {
		t.Fatalf("decayed multiplier %v, want 1.6", got)
	}

	// Emergency cap: 1.0 at once (PRC-BR-08).
	e.clk.Advance(-7 * time.Minute)
	e.vk.Do(ctx, e.vk.B().Set().Key("ecap:"+e.city).Value("1").Build())
	if _, err := e.svc.ComputeSurge(ctx, e.city); err != nil {
		t.Fatal(err)
	}
	if m, _ := store.SurgeMap(ctx, e.city, "car"); len(m.Cells) != 0 {
		t.Fatalf("emergency cap left %v", m.Cells)
	}
}

// A campaign created after the cache was loaded applies once CampaignMissReload has passed,
// not only after CampaignTTL.
func TestPromoCampaignCacheMiss(t *testing.T) {
	e := setup(t)
	first, _ := split(e.campaign(t, domain.PromoFixed, 300, 100_000, 1))
	if _, r := e.quote(t, uuid.NewString(), first, "car"); r != "" {
		t.Fatalf("first campaign: %q", r)
	}
	second, _ := split(e.campaign(t, domain.PromoFixed, 300, 100_000, 1))
	if _, r := e.quote(t, uuid.NewString(), second, "car"); r != domain.ReasonPromoInvalid {
		t.Fatalf("within the miss interval: %q", r)
	}
	e.clk.Advance(app.CampaignMissReload + time.Second)
	if offers, r := e.quote(t, uuid.NewString(), second, "car"); r != "" || offers[0].Quote.GetPromoDiscountMinor() != 300 {
		t.Fatalf("after the miss interval: %q", r)
	}
}

func (e *env) voucherStates(t *testing.T, rider string) []string {
	t.Helper()
	vs, err := e.svc.ListVouchers(context.Background(), rider)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, v := range vs {
		out = append(out, fmt.Sprintf("%s:%d:%d", v.State, v.Amount, v.Used))
	}
	return out
}

// A refund voucher (PAY-BR-18): issued once per refund, applied to the next quote,
// reserved by the claim, part-used with a remainder, released by a cancellation, reserved
// by a booking verified locally, and expired.
func TestVoucherLifecycle(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	rider, refund := uuid.NewString(), uuid.NewString()
	expires := e.clk.Now().Add(90 * 24 * time.Hour)
	plain, _ := e.quote(t, uuid.NewString(), "", "car")
	if plain[0].Quote.GetVoucherId() != "" {
		t.Fatal("a rider without vouchers got one")
	}
	issue := app.VoucherRefund{EventID: uuid.NewString(), RefundID: refund, RiderID: rider, Amount: 500, ExpiresAt: expires}
	for range 2 { // redelivery
		if err := e.svc.IssueVoucher(ctx, issue); err != nil {
			t.Fatal(err)
		}
	}
	issue.EventID = uuid.NewString() // the same refund on another event: still one voucher
	if err := e.svc.IssueVoucher(ctx, issue); err != nil {
		t.Fatal(err)
	}
	if got := e.voucherStates(t, rider); !slices.Equal(got, []string{"ISSUED:500:0"}) {
		t.Fatalf("issued: %v", got)
	}

	a, _ := e.quote(t, rider, "", "car")
	b, _ := e.quote(t, rider, "", "car")
	qa, qb := a[0].Quote, b[0].Quote
	if qa.GetVoucherMinor() != 500 || qa.GetFare().GetVoucherMinor() != 500 || qa.GetVoucherRefundId() != refund ||
		qa.GetTotalMinor() != plain[0].Quote.GetTotalMinor()-500 {
		t.Fatalf("voucher quote %d of %d (plain %d)", qa.GetVoucherMinor(), qa.GetTotalMinor(), plain[0].Quote.GetTotalMinor())
	}
	stale, err := e.svc.VoucherCache.Vouchers(ctx, rider)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: qa.GetQuoteId(), RequestID: "a", RiderID: rider}); err != nil {
		t.Fatal(err)
	}
	// A cache left behind still offers the voucher: the refusal puts it right, or every
	// new quote would be refused the same way.
	if err := e.svc.VoucherCache.PutVouchers(ctx, rider, stale); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.ClaimQuote(ctx, app.ClaimRequest{QuoteID: qb.GetQuoteId(), RequestID: "b", RiderID: rider}); reason(err) != domain.ReasonVoucherNoLongerValid {
		t.Fatalf("second use: %v", err)
	}
	if c, _ := e.quote(t, rider, "", "car"); c[0].Quote.GetVoucherId() != "" {
		t.Fatal("a reserved voucher was quoted again")
	}

	// The trip uses 300 of it: consumed, with a new voucher for the 200 left.
	trip := uuid.NewString()
	if err := e.svc.VoucherBooked(ctx, app.TripRequested{EventID: uuid.NewString(), TripID: trip, RiderID: rider,
		QuoteID: qa.GetQuoteId()}); err != nil {
		t.Fatal(err)
	}
	fin := uuid.NewString()
	for range 2 {
		if err := e.svc.VoucherTrip(ctx, fin, trip, true, 300); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.voucherStates(t, rider); !slices.Equal(got, []string{"ISSUED:200:0", "CONSUMED:500:300"}) {
		t.Fatalf("after use: %v", got)
	}

	// Booked while ClaimQuote was down: TripRequested reserves the remainder; a
	// cancellation gives it back.
	c, _ := e.quote(t, rider, "", "car")
	if c[0].Quote.GetVoucherMinor() != 200 {
		t.Fatalf("remainder quote %d", c[0].Quote.GetVoucherMinor())
	}
	trip2 := uuid.NewString()
	booked := app.TripRequested{EventID: uuid.NewString(), TripID: trip2, RiderID: rider, QuoteID: c[0].Quote.GetQuoteId()}
	for range 2 {
		if err := e.svc.VoucherBooked(ctx, booked); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.voucherStates(t, rider); got[0] != "RESERVED:200:0" {
		t.Fatalf("degraded booking: %v", got)
	}
	if err := e.svc.VoucherTrip(ctx, uuid.NewString(), trip2, false, 0); err != nil {
		t.Fatal(err)
	}

	// Unused at expiry.
	if n, err := e.svc.ExpireVouchers(ctx); err != nil || n != 0 {
		t.Fatalf("early expiry: %d %v", n, err)
	}
	e.clk.Advance(91 * 24 * time.Hour)
	if n, err := e.svc.ExpireVouchers(ctx); err != nil || n != 1 {
		t.Fatalf("expiry: %d %v", n, err)
	}
	if got := e.voucherStates(t, rider); !slices.Equal(got, []string{"CONSUMED:500:300", "EXPIRED:200:0"}) &&
		!slices.Equal(got, []string{"EXPIRED:200:0", "CONSUMED:500:300"}) {
		t.Fatalf("after expiry: %v", got)
	}
	rows, err := e.pool.Query(ctx, "SELECT ce_type FROM outbox WHERE topic = $1 AND msg_key = $2 ORDER BY created_at",
		postgres.TopicPromo, []byte(rider))
	if err != nil {
		t.Fatal(err)
	}
	types, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"rh.pricing.v1.VoucherIssued", "rh.pricing.v1.VoucherConsumed", "rh.pricing.v1.VoucherIssued",
		"rh.pricing.v1.VoucherExpired"}
	if !slices.Equal(types, want) {
		t.Fatalf("voucher events %v", types)
	}
}

// PAY-BR-13: payments' OPEN carried fees are a separate line on the next quote, not
// surged or discounted; the final fare keeps the line and names the trips; an older event
// never brings back what a newer one cleared.
func TestCarriedFeesOnQuotes(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	rider, from := uuid.NewString(), uuid.NewString()
	plain, _ := e.quote(t, uuid.NewString(), "", "car")
	at := e.clk.Now()
	if err := e.svc.OutstandingChanged(ctx, rider, []app.OutstandingItem{
		{TripID: from, Kind: "CARRIED_FEE", State: "OPEN", Amount: 500},
		{TripID: uuid.NewString(), Kind: "CARRIED_FEE", State: "COLLECTING", Amount: 300},
		{TripID: uuid.NewString(), Kind: "FAILED_CHARGE", State: "OPEN", Amount: 1800},
	}, at); err != nil {
		t.Fatal(err)
	}
	offers, _ := e.quote(t, rider, "", "car")
	q := offers[0].Quote
	if q.GetCarriedMinor() != 500 || len(q.GetCarried()) != 1 || q.GetCarried()[0].GetFromTripId() != from ||
		q.GetTotalMinor() != plain[0].Quote.GetTotalMinor()+500 || q.GetFare().GetCarriedMinor() != 500 {
		t.Fatalf("carried quote %d of %d (plain %d)", q.GetCarriedMinor(), q.GetTotalMinor(), plain[0].Quote.GetTotalMinor())
	}
	b, _, err := e.svc.FinalizeFare(ctx, app.FinalizeRequest{Snapshot: offers[0].Signed, Actuals: &pricingv1.Actuals{
		MatchedDistanceM: q.GetRoute().GetDistanceM(), MatchedDurationS: q.GetRoute().GetDurationS(), MatchConfidence: 0.95}})
	if err != nil || b.Rider.Carried != 500 || len(b.Carried) != 1 || b.Carried[0].FromTripID != from {
		t.Fatalf("final %+v %v", b, err)
	}

	if err := e.svc.OutstandingChanged(ctx, rider, nil, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.OutstandingChanged(ctx, rider, []app.OutstandingItem{{TripID: from, Kind: "CARRIED_FEE", State: "OPEN",
		Amount: 500}}, at); err != nil {
		t.Fatal(err)
	}
	if again, _ := e.quote(t, rider, "", "car"); again[0].Quote.GetCarriedMinor() != 0 {
		t.Fatal("an older event brought the carried fee back")
	}
}

// SAF-BR-05: trust-safety's BLOCK_PROMO makes a rider's promo codes not apply until every
// flag on the rider is cleared; redeliveries change nothing.
func TestPromoBlock(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	code, _ := split(e.campaign(t, domain.PromoFixed, 300, 100*300, 5))
	rider := uuid.NewString()
	f1, f2 := uuid.NewString(), uuid.NewString()
	for _, f := range []string{f1, f1, f2} {
		if err := e.promos.SetPromoBlock(ctx, f, rider, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, reason := e.quote(t, rider, code, "car"); reason != domain.ReasonPromoNotEligible {
		t.Fatalf("blocked rider: %q", reason)
	}
	if offers, reason := e.quote(t, uuid.NewString(), code, "car"); reason != "" || offers[0].Quote.GetPromoDiscountMinor() != 300 {
		t.Fatalf("another rider: %q", reason)
	}
	_ = e.promos.SetPromoBlock(ctx, f1, rider, true)
	if _, reason := e.quote(t, rider, code, "car"); reason != domain.ReasonPromoNotEligible {
		t.Fatalf("one flag of two cleared: %q", reason)
	}
	_ = e.promos.SetPromoBlock(ctx, f2, rider, true)
	if offers, reason := e.quote(t, rider, code, "car"); reason != "" || offers[0].Quote.GetPromoDiscountMinor() != 300 {
		t.Fatalf("all flags cleared: %q", reason)
	}
}
