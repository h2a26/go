// Package pricingclient is trip's pricing adapter: ClaimQuote at booking, with local
// signature verification when pricing is unavailable (trip TSD §6), and the fee schedule
// for cancellation fees (§5.4), and FinalizeFare for the fare finaliser (§5.3).
package pricingclient

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/grpcx"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/trip/internal/app"
	"github.com/h2a26/go/services/trip/internal/domain"
)

// Budgets of the pricing calls inside CreateTrip (p99 < 250 ms) and CancelTrip.
const (
	ClaimTimeout = 150 * time.Millisecond
	FeesTimeout  = 150 * time.Millisecond
	// FinalizeTimeout bounds one FinalizeFare; the consumer retries and the sweeper falls back.
	FinalizeTimeout = 2 * time.Second
	// FeesTTL is how long a fee schedule is reused; a stale one is used when pricing is down.
	FeesTTL = time.Minute
)

// Client implements app.Quotes, app.Fees and app.Fares.
type Client struct {
	C     pricingv1.PricingServiceClient
	Clock clock.Clock

	keysMu   sync.RWMutex
	fallback map[string]ed25519.PublicKey // from configuration
	keys     map[string]ed25519.PublicKey // from GetQuoteKeys

	feesMu sync.Mutex
	fees   map[string]feeEntry
}

type feeEntry struct {
	sched app.FeeSchedule
	at    time.Time
}

var (
	_ app.Quotes = (*Client)(nil)
	_ app.Fees   = (*Client)(nil)
	_ app.Fares  = (*Client)(nil)
)

// New wraps a connection from grpcx.Dial. fallbackKeys are trusted public keys from
// configuration ("kid=base64,..."), so bookings verify even before pricing was ever reached.
func New(conn grpc.ClientConnInterface, clk clock.Clock, fallbackKeys string) (*Client, error) {
	fb, err := ParseKeys(fallbackKeys)
	if err != nil {
		return nil, err
	}
	return &Client{C: pricingv1.NewPricingServiceClient(conn), Clock: clk, fallback: fb,
		keys: map[string]ed25519.PublicKey{}, fees: map[string]feeEntry{}}, nil
}

// ParseKeys parses "kid=base64(public key),...".
func ParseKeys(s string) (map[string]ed25519.PublicKey, error) {
	out := map[string]ed25519.PublicKey{}
	for _, kv := range strings.Split(s, ",") {
		kv = strings.TrimSpace(kv)
		if kv == "" {
			continue
		}
		kid, b64, ok := strings.Cut(kv, "=")
		pub, err := base64.StdEncoding.DecodeString(b64)
		if !ok || err != nil || len(pub) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("pricingclient: bad quote key %q (want kid=base64 of 32 bytes)", kid)
		}
		out[kid] = pub
	}
	return out, nil
}

// RefreshKeys loads the booking key set from pricing.GetQuoteKeys; trip runs it at start
// and every few minutes, so a key rotation reaches it before pricing next fails.
func (c *Client) RefreshKeys(ctx context.Context) error {
	r, err := c.C.GetQuoteKeys(ctx, &pricingv1.GetQuoteKeysRequest{})
	if err != nil {
		return grpcx.FromStatus(err)
	}
	keys := map[string]ed25519.PublicKey{}
	for _, k := range r.GetKeys() {
		if len(k.GetPublicKey()) == ed25519.PublicKeySize {
			keys[k.GetKid()] = k.GetPublicKey()
		}
	}
	c.keysMu.Lock()
	c.keys = keys
	c.keysMu.Unlock()
	return nil
}

func (c *Client) key(kid string) (ed25519.PublicKey, bool) {
	c.keysMu.RLock()
	defer c.keysMu.RUnlock()
	if k, ok := c.keys[kid]; ok {
		return k, true
	}
	k, ok := c.fallback[kid]
	return k, ok
}

// Claim implements app.Quotes: pricing.ClaimQuote, which also reserves the quote's promo.
// When pricing is unavailable and the caller passed the signed quote, the signature,
// expiry and rider are checked here and the booking goes ahead; pricing reconciles the
// promo from TripRequested. Single use is trip_quotes' job in both paths.
func (c *Client) Claim(ctx context.Context, quoteID, riderID, requestID string, signed []byte) (domain.Quote, error) {
	cctx, cancel := context.WithTimeout(ctx, ClaimTimeout)
	r, err := c.C.ClaimQuote(cctx, &pricingv1.ClaimQuoteRequest{QuoteId: quoteID, RequestId: requestID, RiderId: riderID,
		SignedQuote: signed})
	cancel()
	if err == nil {
		return toQuote(r.GetQuote(), r.GetSignedQuote())
	}
	err = grpcx.FromStatus(err)
	if apperr.KindOf(err) != apperr.Unavailable || len(signed) == 0 {
		return domain.Quote{}, err
	}
	q, verr := c.verifyLocally(quoteID, riderID, signed)
	if verr != nil {
		return domain.Quote{}, verr
	}
	slog.WarnContext(ctx, "pricing unavailable: quote verified locally", obs.Err(err))
	return q, nil
}

func (c *Client) verifyLocally(quoteID, riderID string, signed []byte) (domain.Quote, error) {
	invalid := apperr.New(apperr.FailedPrecondition, domain.ReasonQuoteInvalid, "quote does not verify")
	var sq pricingv1.SignedQuote
	var q pricingv1.Quote
	if proto.Unmarshal(signed, &sq) != nil || proto.Unmarshal(sq.GetQuote(), &q) != nil {
		return domain.Quote{}, invalid
	}
	pub, ok := c.key(q.GetKid())
	if !ok || !ed25519.Verify(pub, sq.GetQuote(), sq.GetSignature()) || q.GetQuoteId() != quoteID {
		return domain.Quote{}, invalid
	}
	if q.GetRiderId() != riderID {
		return domain.Quote{}, apperr.New(apperr.FailedPrecondition, domain.ReasonQuoteInvalid, "quote belongs to another rider")
	}
	if !c.Clock.Now().Before(time.UnixMilli(q.GetExpiresAtMs())) {
		return domain.Quote{}, apperr.New(apperr.FailedPrecondition, domain.ReasonQuoteExpired, "quote expired")
	}
	return toQuote(&q, signed)
}

func toQuote(q *pricingv1.Quote, signed []byte) (domain.Quote, error) {
	if q == nil || len(signed) == 0 {
		return domain.Quote{}, apperr.New(apperr.Internal, "", "pricing returned no quote")
	}
	var carried []domain.Carried
	for _, c := range q.GetCarried() {
		carried = append(carried, domain.Carried{FromTripID: c.GetFromTripId(), Kind: c.GetKind(), AmountSen: c.GetAmountMinor()})
	}
	return domain.Quote{Carried: carried, ID: q.GetQuoteId(), RiderID: q.GetRiderId(), City: q.GetCity(), Tier: q.GetTier(),
		RegionID: q.GetDispatchRegionId(), PickupPointID: q.GetPickupPointId(),
		Pickup:  domain.LatLng{LatE7: q.GetPickup().GetLatE7(), LngE7: q.GetPickup().GetLngE7()},
		Dropoff: domain.LatLng{LatE7: q.GetDropoff().GetLatE7(), LngE7: q.GetDropoff().GetLngE7()},
		FareSen: q.GetTotalMinor(), ExpiresAt: time.UnixMilli(q.GetExpiresAtMs()).UTC(), Snapshot: signed,
		EstDriverNetSen: q.GetEstDriverNetMinor(), DistanceM: q.GetRoute().GetDistanceM(), DurationS: q.GetRoute().GetDurationS(),
		SurgeX10:    int32(math.Round(max(q.GetSurgeMultiplier(), 1) * 10)),
		PickupZones: q.GetPickupZoneIds(), PriceVersion: q.GetParamsVersion()}, nil
}

// Schedule implements app.Fees from pricing.GetFeeSchedule. The fees of a version never change, so they
// are kept; the fees of now (a quote without a version) are reused for FeesTTL. While pricing is
// unavailable, a version that was never read has the fees last read for its city and tier.
func (c *Client) Schedule(ctx context.Context, q domain.Quote) (app.FeeSchedule, error) {
	latest := q.City + "/" + q.Tier + "/"
	key := latest + q.PriceVersion
	now := c.Clock.Now()
	c.feesMu.Lock()
	e, have := c.fees[key]
	lastRead, haveLast := c.fees[latest]
	c.feesMu.Unlock()
	if have && (q.PriceVersion != "" || now.Sub(e.at) < FeesTTL) {
		return e.sched, nil
	}
	fctx, cancel := context.WithTimeout(ctx, FeesTimeout)
	r, err := c.C.GetFeeSchedule(fctx, &pricingv1.GetFeeScheduleRequest{City: q.City, Tier: q.Tier, ParamsVersion: q.PriceVersion})
	cancel()
	if err != nil {
		err = grpcx.FromStatus(err)
		switch {
		case apperr.KindOf(err) == apperr.Unavailable && haveLast:
			return lastRead.sched, nil
		case apperr.KindOf(err) != apperr.Unavailable && q.PriceVersion != "":
			slog.WarnContext(ctx, "pricing cannot read the fees of the quote's version; the fees of now apply",
				slog.String("params_version", q.PriceVersion), obs.Err(err))
			return c.Schedule(ctx, domain.Quote{City: q.City, Tier: q.Tier})
		}
		return app.FeeSchedule{}, err
	}
	sched := app.FeeSchedule{CancellationFeeSen: r.GetCancellationFeeMinor(), NoShowFeeSen: r.GetNoShowFeeMinor(),
		WaitingPerMinSen: r.GetWaitingFeePerMinMinor(), CommissionBP: r.GetCommissionBp()}
	c.feesMu.Lock()
	c.fees[key] = feeEntry{sched: sched, at: now}
	if q.PriceVersion != "" {
		c.fees[latest] = feeEntry{sched: sched} // no time: whoever asks for the fees of now still reads them
	}
	c.feesMu.Unlock()
	return sched, nil
}

// Finalize implements app.Fares: pricing.FinalizeFare on the stored snapshot and the
// trip's actuals; without actuals pricing keeps the upfront fare (PRC-BR-04).
func (c *Client) Finalize(ctx context.Context, snapshot []byte, billableWaiting time.Duration, actuals *pricingv1.Actuals) (*pricingv1.FareBreakdown, error) {
	fctx, cancel := context.WithTimeout(ctx, FinalizeTimeout)
	defer cancel()
	r, err := c.C.FinalizeFare(fctx, &pricingv1.FinalizeFareRequest{QuoteSnapshot: snapshot,
		BillableWaitingS: int32(billableWaiting / time.Second), Actuals: actuals})
	if err != nil {
		return nil, grpcx.FromStatus(err)
	}
	if r.GetBreakdown() == nil {
		return nil, apperr.New(apperr.Internal, "", "pricing returned no fare breakdown")
	}
	return r.GetBreakdown(), nil
}
