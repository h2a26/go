package pricingclient

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// down is a pricing that answers UNAVAILABLE, or fees until it goes down.
type down struct {
	pricingv1.PricingServiceClient
	fees    int64
	feesErr bool
	byVer   map[string]int64 // fees by version, when set
	asked   int
}

func (down) ClaimQuote(context.Context, *pricingv1.ClaimQuoteRequest, ...grpc.CallOption) (*pricingv1.ClaimQuoteResponse, error) {
	return nil, status.Error(codes.Unavailable, "pricing down")
}

func (d *down) GetFeeSchedule(_ context.Context, r *pricingv1.GetFeeScheduleRequest, _ ...grpc.CallOption) (*pricingv1.GetFeeScheduleResponse, error) {
	d.asked++
	if d.feesErr {
		return nil, status.Error(codes.Unavailable, "pricing down")
	}
	if v := r.GetParamsVersion(); v != "" {
		fee, ok := d.byVer[v]
		if !ok {
			return nil, status.Error(codes.NotFound, "never active")
		}
		return &pricingv1.GetFeeScheduleResponse{CancellationFeeMinor: fee, NoShowFeeMinor: fee + 100}, nil
	}
	return &pricingv1.GetFeeScheduleResponse{CancellationFeeMinor: d.fees}, nil
}

func signed(t *testing.T, priv ed25519.PrivateKey, q *pricingv1.Quote) []byte {
	t.Helper()
	b, _ := proto.Marshal(q)
	out, _ := proto.Marshal(&pricingv1.SignedQuote{Quote: b, Signature: ed25519.Sign(priv, b)})
	return out
}

func TestLocalVerificationWhenPricingIsDown(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	clk := clock.NewFake(time.Now())
	c := &Client{C: &down{}, Clock: clk, keys: map[string]ed25519.PublicKey{}, fees: map[string]feeEntry{}}
	var err error
	if c.fallback, err = ParseKeys("k1=" + base64.StdEncoding.EncodeToString(pub)); err != nil {
		t.Fatal(err)
	}
	q := &pricingv1.Quote{QuoteId: "q1", Kid: "k1", RiderId: "r1", City: "KUL", Tier: "car", DispatchRegionId: 3,
		TotalMinor: 1850, ExpiresAtMs: clk.Now().Add(time.Minute).UnixMilli()}
	ctx := context.Background()

	got, err := c.Claim(ctx, "q1", "r1", "req", signed(t, priv, q))
	if err != nil || got.FareSen != 1850 || got.RegionID != 3 || got.Tier != "car" || len(got.Snapshot) == 0 {
		t.Fatalf("local verification: %+v %v", got, err)
	}
	if _, err := c.Claim(ctx, "q1", "r1", "req", nil); apperr.KindOf(err) != apperr.Unavailable {
		t.Fatalf("no signed copy: %v", err)
	}
	if _, err := c.Claim(ctx, "q1", "r2", "req", signed(t, priv, q)); apperr.ReasonOf(err) != domain.ReasonQuoteInvalid {
		t.Fatalf("other rider: %v", err)
	}
	if _, err := c.Claim(ctx, "q2", "r1", "req", signed(t, priv, q)); apperr.ReasonOf(err) != domain.ReasonQuoteInvalid {
		t.Fatalf("other quote id: %v", err)
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := c.Claim(ctx, "q1", "r1", "req", signed(t, other, q)); apperr.ReasonOf(err) != domain.ReasonQuoteInvalid {
		t.Fatalf("wrong key: %v", err)
	}
	unknown := proto.Clone(q).(*pricingv1.Quote)
	unknown.Kid = "k9"
	if _, err := c.Claim(ctx, "q1", "r1", "req", signed(t, priv, unknown)); apperr.ReasonOf(err) != domain.ReasonQuoteInvalid {
		t.Fatalf("unknown kid: %v", err)
	}
	clk.Advance(2 * time.Minute)
	if _, err := c.Claim(ctx, "q1", "r1", "req", signed(t, priv, q)); apperr.ReasonOf(err) != domain.ReasonQuoteExpired {
		t.Fatalf("expired: %v", err)
	}
}

func TestFeesCachedAndStaleWhenDown(t *testing.T) {
	clk := clock.NewFake(time.Now())
	p := &down{fees: 500}
	c := &Client{C: p, Clock: clk, keys: map[string]ed25519.PublicKey{}, fees: map[string]feeEntry{}}
	ctx := context.Background()
	car := domain.Quote{City: "KUL", Tier: "car"}
	if f, err := c.Schedule(ctx, car); err != nil || f.CancellationFeeSen != 500 {
		t.Fatal(f, err)
	}
	p.fees = 700
	if f, _ := c.Schedule(ctx, car); f.CancellationFeeSen != 500 {
		t.Fatalf("within TTL: %d", f)
	}
	clk.Advance(FeesTTL + time.Second)
	if f, _ := c.Schedule(ctx, car); f.CancellationFeeSen != 700 {
		t.Fatalf("after TTL: %d", f)
	}
	p.feesErr = true
	clk.Advance(FeesTTL + time.Second)
	if f, err := c.Schedule(ctx, car); err != nil || f.CancellationFeeSen != 700 {
		t.Fatalf("stale while down: %d %v", f, err)
	}
	if _, err := c.Schedule(ctx, domain.Quote{City: "KUL", Tier: "car_xl"}); apperr.KindOf(err) != apperr.Unavailable {
		t.Fatalf("never fetched, pricing down: %v", err)
	}
}

func TestParseKeys(t *testing.T) {
	if _, err := ParseKeys("k1=bm90LWEta2V5"); err == nil {
		t.Fatal("short key accepted")
	}
	if m, err := ParseKeys(" "); err != nil || len(m) != 0 {
		t.Fatal(m, err)
	}
}

// A trip keeps the fees its quote was priced with, also when they change and when pricing is away.
func TestFeesAreThoseOfTheQuote(t *testing.T) {
	clk := clock.NewFake(time.Now())
	p := &down{fees: 700, byVer: map[string]int64{"v1": 500, "v2": 700}}
	c := &Client{C: p, Clock: clk, keys: map[string]ed25519.PublicKey{}, fees: map[string]feeEntry{}}
	ctx := context.Background()
	at := func(version string) domain.Quote {
		return domain.Quote{City: "KUL", Tier: "car", PriceVersion: version}
	}
	for v, want := range map[string]int64{"v1": 500, "v2": 700} {
		if f, err := c.Schedule(ctx, at(v)); err != nil || f.CancellationFeeSen != want || f.NoShowFeeSen != want+100 {
			t.Fatalf("%s: %+v %v", v, f, err)
		}
	}
	p.feesErr = true
	clk.Advance(time.Hour)
	if f, err := c.Schedule(ctx, at("v1")); err != nil || f.CancellationFeeSen != 500 || p.asked != 2 {
		t.Fatalf("a version never changes, so it is read once: %+v %v, asked %d times", f, err, p.asked)
	}
	if f, err := c.Schedule(ctx, at("v3")); err != nil || f.CancellationFeeSen == 0 {
		t.Fatalf("never read, pricing away: %+v %v", f, err)
	}
	p.feesErr, p.fees = false, 900
	if f, err := c.Schedule(ctx, at("gone")); err != nil || f.CancellationFeeSen != 900 {
		t.Fatalf("a version pricing cannot read: %+v %v", f, err)
	}
}
