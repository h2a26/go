package events

import (
	"context"
	"fmt"
	"testing"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/kafkax"
	"github.com/h2a26/go/services/ledger/internal/postings"
	"github.com/h2a26/go/services/ledger/internal/store"
)

type poster struct{ refs []string }

func (p *poster) Post(_ context.Context, j postings.Journal) (store.Posted, error) {
	p.refs = append(p.refs, j.Ref)
	return store.Posted{TxnID: "t"}, nil
}

func record(t *testing.T, m proto.Message) *kgo.Record {
	t.Helper()
	b, err := proto.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return &kgo.Record{Value: b, Headers: []kgo.RecordHeader{{Key: kafkax.HeaderType, Value: []byte(name(m))}}}
}

// TestPayouts is led-payout (TSD §5.14): each payout event posts its journal, a bank-account
// change posts nothing, and an event no template can post is Invalid, for the DLQ.
func TestPayouts(t *testing.T) {
	id, drv := "0193f1a2-0000-7000-8000-000000000001", "0193f1a2-0000-7000-8000-000000000002"
	p := &poster{}
	h := Payouts(p)
	ctx := context.Background()
	for _, m := range []proto.Message{
		&paymentsv1.PayoutRequested{PayoutId: id, DriverId: drv, Rail: "simrail", AmountMinor: 900, NettingMinor: 100},
		&paymentsv1.PayoutSettled{PayoutId: id, DriverId: drv, Rail: "simrail", AmountMinor: 900, FeeMinor: 20},
		&paymentsv1.PayoutFailed{PayoutId: id, DriverId: drv, Rail: "simrail", AmountMinor: 900},
		&paymentsv1.PayoutReturned{PayoutId: id, DriverId: drv, Rail: "simrail", AmountMinor: 900},
		&paymentsv1.BankAccountChanged{OwnerType: "DRIVER", OwnerId: drv},
	} {
		if err := h(ctx, record(t, m)); err != nil {
			t.Fatalf("%T: %v", m, err)
		}
	}
	want := []string{"payout:" + id + ":reserve", "payout:" + id + ":paid", "payout:" + id + ":reversed", "payout:" + id + ":returned"}
	if len(p.refs) != len(want) {
		t.Fatalf("posted %v", p.refs)
	}
	for i := range want {
		if p.refs[i] != want[i] {
			t.Fatalf("posted %v, want %v", p.refs, want)
		}
	}
	err := h(ctx, record(t, &paymentsv1.PayoutSettled{PayoutId: "nope", DriverId: drv, Rail: "simrail", AmountMinor: 1}))
	if apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("a bad payout event: %v", err)
	}
}

// TestRefundTransfers is led-payout for bank-transfer refunds and led-voucher for a
// voucher turned into one (TSD §5.14, E3c).
func TestRefundTransfers(t *testing.T) {
	id, rider := "0193f1a2-0000-7000-8000-000000000003", "0193f1a2-0000-7000-8000-000000000004"
	p := &poster{}
	h := Payouts(p)
	ctx := context.Background()
	for _, m := range []proto.Message{
		&paymentsv1.RefundSent{RefundId: id, RiderId: rider, Rail: "simrail", AmountMinor: 700},
		&paymentsv1.RefundTransferSettled{RefundId: id, RiderId: rider, Rail: "simrail", AmountMinor: 700, FeeMinor: 20},
		&paymentsv1.RefundRedirected{RefundId: id, RiderId: rider, Rail: "simrail", AmountMinor: 700, Returned: true},
	} {
		if err := h(ctx, record(t, m)); err != nil {
			t.Fatalf("%T: %v", m, err)
		}
	}
	v := "0193f1a2-0000-7000-8000-000000000005"
	if err := Vouchers(p)(ctx, record(t, &pricingv1.VoucherCancelled{VoucherId: v, RefundId: id, RiderId: rider, AmountMinor: 700})); err != nil {
		t.Fatal(err)
	}
	want := []string{"refund:" + id + ":sent", "refund:" + id + ":paid", "refund:" + id + ":redirected", "voucher:" + v + ":cancelled"}
	if len(p.refs) != len(want) {
		t.Fatalf("posted %v", p.refs)
	}
	for i := range want {
		if p.refs[i] != want[i] {
			t.Fatalf("posted %v, want %v", p.refs, want)
		}
	}
}

// TestDebtPaidConsumer is led-pay posting a driver's debt payment.
func TestDebtPaidConsumer(t *testing.T) {
	p := &poster{}
	co := "0193f1a2-0000-7000-8000-000000000006"
	if err := Payments(p)(context.Background(), record(t, &paymentsv1.DriverDebtPaid{CheckoutId: co,
		DriverId: "0193f1a2-0000-7000-8000-000000000007", AmountMinor: 3_000, Psp: "devpsp"})); err != nil {
		t.Fatal(err)
	}
	if len(p.refs) != 1 || p.refs[0] != "debt:"+co+":paid" {
		t.Fatalf("posted %v", p.refs)
	}
}

// TestChargebackConsumer is led-pay posting a chargeback's debit and outcome.
func TestChargebackConsumer(t *testing.T) {
	p := &poster{}
	id := "0193f1a2-0000-7000-8000-000000000009"
	for _, m := range []proto.Message{
		&paymentsv1.ChargebackOpened{ChargebackId: id, Psp: "devpsp", AmountMinor: 2_000, FeeMinor: 1_500},
		&paymentsv1.ChargebackClosed{ChargebackId: id, Psp: "devpsp", AmountMinor: 2_000, Outcome: "LOST"},
	} {
		if err := Payments(p)(context.Background(), record(t, m)); err != nil {
			t.Fatal(err)
		}
	}
	if fmt.Sprint(p.refs) != fmt.Sprint([]string{"cb:" + id + ":debit", "cb:" + id + ":lost"}) {
		t.Fatalf("posted %v", p.refs)
	}
}
