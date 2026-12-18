package app_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/payments/internal/app"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/psp"
	"github.com/h2a26/go/services/payments/internal/store"
)

// feed is a provider's dispute feed in the test's hands.
type feed struct {
	evs                 []psp.DisputeEvent
	submitted, accepted []string
	pack                []byte
}

func (*feed) Rail() string { return "devpsp" }

func (f *feed) Disputes(_ context.Context, after int64) ([]psp.DisputeEvent, error) {
	var out []psp.DisputeEvent
	for _, e := range f.evs {
		if e.Seq > after {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *feed) SubmitEvidence(_ context.Context, id string, pack []byte) error {
	f.submitted, f.pack = append(f.submitted, id), pack
	return nil
}

func (f *feed) AcceptDispute(_ context.Context, id string) error {
	f.accepted = append(f.accepted, id)
	return nil
}

func (f *feed) add(e psp.DisputeEvent) {
	e.Seq = int64(len(f.evs) + 1)
	f.evs = append(f.evs, e)
}

// TestChargebackOnTripPayment is PAY-BR-33 and 34 on a trip's card payment: the case knows
// the trip, rider and card; its pack has no locations and goes PAY-P-24 before the deadline;
// a lost case removes the card.
func TestChargebackOnTripPayment(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	f := &feed{}
	e.svc.Disputes = f
	rider, trip := uuid.NewString(), uuid.NewString()
	card := e.addCard(t, rider, "4111 1111 1111 1111")
	if err := e.svc.TripRequested(ctx, trip, rider, card, 1800, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Authorise(ctx, trip); err != nil {
		t.Fatal(err)
	}
	e.collect(t, app.CollectInput{TripID: trip, Kind: app.CollectTrip, Amount: 1860, Schedule: make([]time.Duration, 3)})
	_, cs, err := e.svc.TripPayment(ctx, trip)
	if err != nil || len(cs) != 1 {
		t.Fatal(cs, err)
	}
	ins, err := store.Instructions(ctx, e.pool, "", cs[0].ID, 5)
	if err != nil || len(ins) != 1 {
		t.Fatal(ins, err)
	}

	due := e.clk.Now().Add(7 * 24 * time.Hour)
	f.add(psp.DisputeEvent{CaseID: "case1", PaymentRef: ins[0].ProviderRef, State: psp.DisputeOpened, Amount: 1860, Fee: 1500,
		Reason: "FRAUD", DueAt: due, At: e.clk.Now()})
	if n, err := e.svc.ApplyDisputes(ctx); err != nil || n != 1 {
		t.Fatalf("apply %d %v", n, err)
	}
	cbs, err := e.svc.ListChargebacks(ctx, "", 10)
	if err != nil || len(cbs) != 1 || cbs[0].ChargeID != cs[0].ID || cbs[0].TripID != trip || cbs[0].RiderID != rider ||
		cbs[0].MethodID != card {
		t.Fatalf("chargeback %+v %v", cbs, err)
	}
	cb := cbs[0]
	var pack map[string]any
	if err := json.Unmarshal(cb.Evidence, &pack); err != nil || pack["payment_ref"] != ins[0].ProviderRef ||
		pack["card"].(map[string]any)["last4"] != "1111" {
		t.Fatalf("pack %s %v", cb.Evidence, err)
	}
	for _, banned := range []string{"lat", "lng", "pickup", "dropoff", "polyline"} {
		if strings.Contains(string(cb.Evidence), banned) {
			t.Fatalf("the pack carries %q: %s", banned, cb.Evidence)
		}
	}
	if p := e.svc.ChargebackProto(cb, false); p.GetEvidenceJson() != "" || p.GetSubmitAtMs() != due.Add(-24*time.Hour).UnixMilli() {
		t.Fatalf("proto %v", p)
	}

	// Sent PAY-P-24 before the deadline, once.
	if n, err := e.svc.SubmitDueEvidence(ctx); err != nil || n != 0 {
		t.Fatalf("too early: %d %v", n, err)
	}
	e.clk.Advance(6*24*time.Hour + time.Minute)
	if n, err := e.svc.SubmitDueEvidence(ctx); err != nil || n != 1 || len(f.submitted) != 1 || !json.Valid(f.pack) {
		t.Fatalf("due: %d %v %v", n, err, f.submitted)
	}
	if n, _ := e.svc.SubmitDueEvidence(ctx); n != 0 {
		t.Fatal("sent twice")
	}
	if got, _ := e.svc.GetChargeback(ctx, cb.ID); got.State != domain.ChargebackSubmitted || got.AnsweredBy != domain.AnsweredBySystem {
		t.Fatalf("submitted %+v", got)
	}
	if _, err := e.svc.SubmitChargeback(ctx, cb.ID); apperr.ReasonOf(err) != domain.ReasonChargebackNotOpen {
		t.Fatalf("submitted twice: %v", err)
	}

	// Lost: the card goes; the rider owes nothing more.
	f.add(psp.DisputeEvent{CaseID: "case1", PaymentRef: ins[0].ProviderRef, State: psp.DisputeLost, Amount: 1860, Fee: 1500,
		Reason: "FRAUD", DueAt: due, At: e.clk.Now()})
	if n, err := e.svc.ApplyDisputes(ctx); err != nil || n != 1 {
		t.Fatalf("apply lost %d %v", n, err)
	}
	var state, reason string
	if err := e.pool.QueryRow(ctx, `SELECT state, coalesce(removed_reason, '') FROM payment_methods WHERE id = $1`, card).
		Scan(&state, &reason); err != nil || state != "REMOVED" || reason != domain.RemovedChargeback {
		t.Fatalf("card %s %s %v", state, reason, err)
	}
	if _, blocked, owed, _ := e.svc.Outstanding(ctx, rider); blocked || owed != 0 {
		t.Fatal("the rider owes after a lost chargeback")
	}
	if count(t, e.pool, "rh.payments.v1.ChargebackOpened") != 1 || count(t, e.pool, "rh.payments.v1.ChargebackClosed") != 1 {
		t.Fatal("events")
	}
	if _, err := e.svc.GetChargeback(ctx, uuid.NewString()); apperr.ReasonOf(err) != domain.ReasonChargebackNotFound {
		t.Fatalf("unknown: %v", err)
	}
}
