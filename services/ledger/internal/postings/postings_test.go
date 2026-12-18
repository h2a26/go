package postings

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"pgregory.net/rapid"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
	"github.com/h2a26/go/internal/apperr"
)

// fare draws a breakdown the way pricing builds one: driver lines mirror the rider's.
func fare(t *rapid.T) *pricingv1.FareBreakdown {
	n := func(name string, hi int64) int64 { return rapid.Int64Range(0, hi).Draw(t, name) }
	r := &pricingv1.FareLines{BaseMinor: n("base", 500), DistanceMinor: n("dist", 5000), TimeMinor: n("time", 2000),
		MinimumAdjustmentMinor: n("min", 300), SurgeMinor: n("surge", 3000), BookingFeeMinor: n("book", 200),
		TollsMinor: n("tolls", 1500), SurchargesMinor: n("sur", 500), WaitingMinor: n("wait", 600),
		RoundingMinor: rapid.Int64Range(-4, 5).Draw(t, "round"), CarriedMinor: n("carried", 500)}
	surged := r.BaseMinor + r.DistanceMinor + r.TimeMinor + r.MinimumAdjustmentMinor + r.SurgeMinor
	r.PromoMinor = rapid.Int64Range(0, surged).Draw(t, "promo")
	d := &pricingv1.DriverLines{FareMinor: surged, TollsMinor: r.TollsMinor, WaitingMinor: r.WaitingMinor,
		TopupMinor: n("topup", 300), CommissionMinor: (surged*2000 + 5000) / 10000}
	total := surged + r.BookingFeeMinor + r.TollsMinor + r.SurchargesMinor + r.WaitingMinor - r.PromoMinor + r.RoundingMinor + r.CarriedMinor
	b := &pricingv1.FareBreakdown{Rider: r, Driver: d, TopupMinor: d.TopupMinor,
		DriverNetMinor: d.FareMinor + d.TollsMinor + d.WaitingMinor + d.TopupMinor - d.CommissionMinor}
	if total > 0 && rapid.Bool().Draw(t, "voucher") {
		r.VoucherMinor = rapid.Int64Range(1, total).Draw(t, "voucher_minor")
		b.VoucherId, b.VoucherRefundId = uuid.NewString(), uuid.NewString()
	}
	b.RiderTotalMinor = total - r.VoucherMinor
	return b
}

func netOf(j Journal) (net int64) {
	for _, e := range j.Earnings {
		if !Memo(e.Kind) {
			net += e.Amount
		}
	}
	return net
}

// balanceOf is an account's change on its normal side.
func balanceOf(j Journal, account string) (bal int64) {
	a, _ := Describe(account)
	for _, l := range j.Lines {
		if l.Account == account {
			if l.Side == a.NormalSide {
				bal += l.Amount
			} else {
				bal -= l.Amount
			}
		}
	}
	return bal
}

// TestCompletionBalancesAndPaysTheDriverTheirNet is the ADR-0012 property for completions:
// every pricing-shaped fare posts a balanced journal; a cashless rider owes the total less
// carried fees; the driver's earnings are pricing's driver net (plus cash rounding, which
// they keep); and for cash the payable less the receivable is net minus what they collected.
func TestCompletionBalancesAndPaysTheDriverTheirNet(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		bd := fare(t)
		cash := rapid.Bool().Draw(t, "cash")
		e := &tripv1.FareFinalized{TripId: uuid.NewString(), RiderId: uuid.NewString(), DriverId: uuid.NewString(),
			Breakdown: bd, PaymentMethod: map[bool]string{true: "CASH", false: uuid.NewString()}[cash], AtMs: 1_764_900_000_000}
		j, err := Completion(e)
		if err != nil {
			t.Fatal(err)
		}
		collected := bd.RiderTotalMinor - bd.Rider.CarriedMinor
		if bd.Rider.VoucherMinor > 0 && balanceOf(j, VoucherLiability(bd.VoucherRefundId)) != -bd.Rider.VoucherMinor {
			t.Fatalf("voucher %d: liability %d", bd.Rider.VoucherMinor, balanceOf(j, VoucherLiability(bd.VoucherRefundId)))
		}
		payable := balanceOf(j, DriverPayable(e.DriverId)) - balanceOf(j, DriverCommissionReceivable(e.DriverId))
		if cash {
			if netOf(j) != bd.DriverNetMinor+bd.Rider.RoundingMinor || payable != netOf(j)-collected {
				t.Fatalf("cash: net %d payable %d, pricing net %d", netOf(j), payable, bd.DriverNetMinor)
			}
			return
		}
		if balanceOf(j, RiderReceivable(e.RiderId)) != collected || netOf(j) != bd.DriverNetMinor || payable != bd.DriverNetMinor {
			t.Fatalf("cashless: receivable %d net %d payable %d, pricing net %d", balanceOf(j, RiderReceivable(e.RiderId)),
				netOf(j), payable, bd.DriverNetMinor)
		}
	})
}

func TestCompletionRejectsAnUnmirroredBreakdown(t *testing.T) {
	bd := &pricingv1.FareBreakdown{Rider: &pricingv1.FareLines{BaseMinor: 1800}, RiderTotalMinor: 1800,
		Driver: &pricingv1.DriverLines{FareMinor: 1700, CommissionMinor: 340}}
	_, err := Completion(&tripv1.FareFinalized{TripId: uuid.NewString(), RiderId: uuid.NewString(), DriverId: uuid.NewString(),
		Breakdown: bd, PaymentMethod: "pm-1"})
	if apperr.KindOf(err) != apperr.Invalid || apperr.ReasonOf(err) != ReasonUnbalanced {
		t.Fatalf("got %v", err)
	}
}

func TestCancellation(t *testing.T) {
	e := &tripv1.TripCancelled{TripId: uuid.NewString(), RiderId: uuid.NewString(), DriverId: uuid.NewString(),
		FeeSen: 500, FeeCommissionMinor: 100, FeePayer: "RIDER"}
	j, ok, err := Cancellation(e)
	if err != nil || !ok || j.Ref != "trip:"+e.TripId+":cancel-fee" ||
		balanceOf(j, RiderReceivable(e.RiderId)) != 500 || balanceOf(j, DriverPayable(e.DriverId)) != 400 || netOf(j) != 400 {
		t.Fatalf("%v %v %+v", ok, err, j)
	}
	e.FeePayer = "PLATFORM"
	if j, ok, err = Cancellation(e); err != nil || !ok || j.Ref != "trip:"+e.TripId+":compensation" ||
		balanceOf(j, DriverPayable(e.DriverId)) != 500 {
		t.Fatalf("compensation %v %v %+v", ok, err, j)
	}
	e.FeeSen = 0
	if _, ok, err = Cancellation(e); ok || err != nil {
		t.Fatalf("free cancel posted: %v", err)
	}
}

func TestCaptureSettlesEachAllocatedTrip(t *testing.T) {
	a, b := uuid.NewString(), uuid.NewString()
	e := &paymentsv1.ChargeCaptured{ChargeId: uuid.NewString(), RiderId: uuid.NewString(), Psp: "devpsp", AmountMinor: 2300,
		Allocations: []*paymentsv1.Allocation{{TripId: a, AmountMinor: 1800}, {TripId: b, AmountMinor: 500}}}
	j, err := Capture(e)
	if err != nil || balanceOf(j, RiderReceivable(e.RiderId)) != -2300 || balanceOf(j, PSPClearing("devpsp")) != 2300 || len(j.Lines) != 3 {
		t.Fatalf("%v %+v", err, j)
	}
	e.Allocations[1].AmountMinor = 400
	if _, err := Capture(e); apperr.ReasonOf(err) != ReasonUnbalanced {
		t.Fatalf("over-captured allocation: %v", err)
	}
}

func TestDescribe(t *testing.T) {
	for code, ok := range map[string]bool{"rider_receivable:" + uuid.NewString(): true, "driver_payable:x": false,
		"revenue:commission": true, "revenue:": false, "psp_clearing:devpsp": true, "bank:1": true, "bank:Ops": false,
		"widget:x": false, "equity:opening": true, "payout_clearing": true, "suspense": true, "suspense:x": false,
		"expense:office supplies": false} {
		if _, err := Describe(code); (err == nil) != ok {
			t.Errorf("%s: %v", code, err)
		}
	}
}

func TestBusinessDateIsMalaysian(t *testing.T) {
	// 2026-12-04 17:30 UTC is 01:30 on the 5th in Kuala Lumpur.
	if d := BusinessDate(mustTime("2026-12-04T17:30:00Z")); d != "2026-12-05" {
		t.Fatal(d)
	}
}

func mustTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// PAY-BR-15/16: the liable party bears the refund; a driver gets the commission on the
// refunded part back; a card refund leaves through the PSP, a voucher is owed. Balances
// are on each account's normal side.
func TestRefund(t *testing.T) {
	drv, rider := uuid.NewString(), uuid.NewString()
	e := &paymentsv1.Refunded{RefundId: uuid.NewString(), TripId: uuid.NewString(), RiderId: rider, DriverId: drv,
		Psp: "devpsp", AmountMinor: 1500, CommissionMinor: 300, LiableParty: "DRIVER", Destination: "ORIGINAL_METHOD",
		AtMs: mustTime("2026-12-04T17:30:00Z").UnixMilli()}
	j, err := Refund(e)
	if err != nil || balanceOf(j, DriverPayable(drv)) != -1200 || balanceOf(j, RevenueCommission) != -300 ||
		balanceOf(j, PSPClearing("devpsp")) != -1500 || j.Ref != "refund:"+e.RefundId {
		t.Fatalf("%v %+v", err, j)
	}
	if len(j.Earnings) != 1 || j.Earnings[0].Kind != KindRefundRecovery || j.Earnings[0].Amount != -1200 ||
		j.Earnings[0].Date != "2026-12-05" {
		t.Fatalf("earnings %+v", j.Earnings)
	}
	e.LiableParty, e.Destination = "PLATFORM", "VOUCHER"
	if j, err = Refund(e); err != nil || balanceOf(j, ExpenseRefunds) != 1500 || balanceOf(j, RefundPayable(rider)) != 1500 ||
		len(j.Earnings) != 0 {
		t.Fatalf("%v %+v", err, j)
	}
	e.LiableParty = "GOODWILL"
	if j, err = Refund(e); err != nil || balanceOf(j, ExpenseGoodwill) != 1500 {
		t.Fatalf("%v %+v", err, j)
	}
	e.CommissionMinor = 1600
	if _, err := Refund(e); err == nil {
		t.Fatal("commission above the refund was posted")
	}
	e.CommissionMinor, e.LiableParty = 0, "RIDER"
	if _, err := Refund(e); err == nil {
		t.Fatal("unknown liable party was posted")
	}
}

func TestVoucherIssueAndExpiry(t *testing.T) {
	rider, refund, voucher := uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := mustTime("2026-12-04T17:30:00Z").UnixMilli()
	j, ok, err := VoucherIssue(&pricingv1.VoucherIssued{VoucherId: voucher, RefundId: refund, RiderId: rider, AmountMinor: 1500, AtMs: at})
	if err != nil || !ok || balanceOf(j, RefundPayable(rider)) != -1500 || balanceOf(j, VoucherLiability(refund)) != 1500 ||
		j.Ref != "voucher:"+voucher+":issued" {
		t.Fatalf("%v %v %+v", ok, err, j)
	}
	// A remainder moves no money: its parent's liability still holds it.
	if _, ok, err := VoucherIssue(&pricingv1.VoucherIssued{VoucherId: uuid.NewString(), RefundId: refund, RiderId: rider,
		AmountMinor: 500, ParentId: voucher, AtMs: at}); ok || err != nil {
		t.Fatalf("remainder posted: %v %v", ok, err)
	}
	if j, err = VoucherExpiry(&pricingv1.VoucherExpired{VoucherId: voucher, RefundId: refund, RiderId: rider, AmountMinor: 500,
		AtMs: at}); err != nil || balanceOf(j, VoucherLiability(refund)) != -500 || balanceOf(j, RevenueVoucherBreakage) != 500 {
		t.Fatalf("%v %+v", err, j)
	}
	if _, err := Completion(&tripv1.FareFinalized{TripId: uuid.NewString(), RiderId: rider, DriverId: uuid.NewString(),
		PaymentMethod: "pm-1", Breakdown: &pricingv1.FareBreakdown{Rider: &pricingv1.FareLines{BaseMinor: 1000, VoucherMinor: 1000},
			Driver: &pricingv1.DriverLines{FareMinor: 1000}}}); apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("voucher line without its refund: %v", err)
	}
}

// PAY-BR-13: a cash trip's driver collects the carried fees for the platform; each earlier
// trip's receivable closes. A card trip's capture closes them instead.
func TestCarriedCollected(t *testing.T) {
	drv, rider, a, b := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	e := &tripv1.FareFinalized{TripId: uuid.NewString(), RiderId: rider, DriverId: drv, PaymentMethod: "CASH",
		AtMs: mustTime("2026-12-04T17:30:00Z").UnixMilli(), Breakdown: &pricingv1.FareBreakdown{
			Rider:   &pricingv1.FareLines{CarriedMinor: 800},
			Carried: []*pricingv1.CarriedItem{{FromTripId: a, AmountMinor: 500}, {FromTripId: b, AmountMinor: 300}}}}
	j, ok, err := CarriedCollected(e)
	if err != nil || !ok || j.Ref != "trip:"+e.TripId+":carried" || balanceOf(j, DriverCommissionReceivable(drv)) != 800 ||
		balanceOf(j, RiderReceivable(rider)) != -800 || netOf(j) != 0 {
		t.Fatalf("%v %v %+v", ok, err, j)
	}
	subjects := map[string]int64{}
	for _, l := range j.Lines {
		if l.Account == RiderReceivable(rider) {
			subjects[l.Subject] = l.Amount
		}
	}
	if subjects[a] != 500 || subjects[b] != 300 {
		t.Fatalf("receivables closed %v", subjects)
	}
	e.Breakdown.Rider.CarriedMinor = 700
	if _, _, err := CarriedCollected(e); apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("items not matching the line: %v", err)
	}
	e.PaymentMethod = uuid.NewString()
	if _, ok, err := CarriedCollected(e); ok || err != nil {
		t.Fatalf("a card trip posted: %v %v", ok, err)
	}
}

// PAY-BR-17: a written-off balance is bad-debt expense; paying it later is recovery income,
// not a credit to a receivable that left the books.
func TestWriteOffAndRecovery(t *testing.T) {
	rider, trip, other := uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := mustTime("2026-12-04T17:30:00Z").UnixMilli()
	j, err := WriteOff(&paymentsv1.ItemWrittenOff{RiderId: rider, TripId: trip, Kind: "FAILED_CHARGE", AmountMinor: 1860, AtMs: at})
	if err != nil || balanceOf(j, ExpenseFailedCapture) != 1860 || balanceOf(j, RiderReceivable(rider)) != -1860 ||
		j.Ref != "trip:"+trip+":writeoff" {
		t.Fatalf("%v %+v", err, j)
	}
	j, err = Capture(&paymentsv1.ChargeCaptured{ChargeId: uuid.NewString(), RiderId: rider, Psp: "devpsp", AmountMinor: 2360,
		AtMs: at, Allocations: []*paymentsv1.Allocation{{TripId: trip, AmountMinor: 1860, Recovery: true},
			{TripId: other, AmountMinor: 500}}})
	if err != nil || balanceOf(j, RevenueRecovery) != 1860 || balanceOf(j, RiderReceivable(rider)) != -500 ||
		balanceOf(j, PSPClearing("devpsp")) != 2360 {
		t.Fatalf("%v %+v", err, j)
	}
}

func TestSettlementTemplates(t *testing.T) {
	j, err := Settlement(&paymentsv1.SettlementBatchReconciled{Rail: "devpsp", BatchId: "b1", ValueDate: "2026-12-11",
		PaymentsMinor: 1000, RefundsMinor: 1500, FeesMinor: 15, UnexplainedMinor: -20, NetMinor: 1000 - 1500 - 15 - 20})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, l := range j.Lines {
		got[l.Account+"/"+string(l.Side)] = fmt.Sprint(l.Amount)
	}
	want := map[string]string{"settlement_clearing:devpsp/C": "535", "expense:psp_fees/D": "15", "psp_clearing:devpsp/D": "1500",
		"psp_clearing:devpsp/C": "1000", "suspense/D": "20"}
	if fmt.Sprint(got) != fmt.Sprint(want) || j.Ref != "settle:devpsp:b1" {
		t.Fatalf("%s %v", j.Ref, got)
	}
	if _, err := Settlement(&paymentsv1.SettlementBatchReconciled{Rail: "devpsp", BatchId: "b1", PaymentsMinor: 10, NetMinor: 9}); err == nil {
		t.Fatal("a net that does not add up was posted")
	}
	j, err = BankLine(&paymentsv1.BankLineReconciled{Account: "operating", BankRef: "SB9", AmountMinor: -700})
	if err != nil || j.Lines[0].Account != "bank:operating" || j.Lines[0].Side != Credit || j.Lines[1].Account != Suspense ||
		j.Lines[1].Side != Debit {
		t.Fatalf("%+v %v", j, err)
	}
	if _, err := BankLine(&paymentsv1.BankLineReconciled{Account: "operating", BankRef: "SB9", AmountMinor: 5, BatchId: "b1"}); err == nil {
		t.Fatal("a matched line without its rail was posted")
	}
}

// TestPayouts is TSD §5.14: reserve (netting, then the amount), paid with the fee, failed
// back to the driver, returned into the bank.
func TestPayouts(t *testing.T) {
	id, drv := "0193f1a2-0000-7000-8000-000000000001", "0193f1a2-0000-7000-8000-000000000002"
	lines := func(j Journal) string {
		got := map[string]string{}
		for _, l := range j.Lines {
			got[l.Account+"/"+string(l.Side)] = fmt.Sprint(got[l.Account+"/"+string(l.Side)], l.Amount)
		}
		return fmt.Sprint(got)
	}
	j, err := PayoutReserved(&paymentsv1.PayoutRequested{PayoutId: id, DriverId: drv, Rail: "simrail", AmountMinor: 9000, NettingMinor: 500})
	if err != nil || j.Ref != "payout:"+id+":reserve" || len(j.Lines) != 4 ||
		lines(j) != fmt.Sprint(map[string]string{"driver_payable:" + drv + "/D": "5009000", "driver_commission_receivable:" + drv + "/C": "500",
			"payout_clearing/C": "9000"}) {
		t.Fatalf("reserve %s %v %v", j.Ref, lines(j), err)
	}
	// All of it netted: nothing to send, but the debt is still settled.
	if j, err := PayoutReserved(&paymentsv1.PayoutRequested{PayoutId: id, DriverId: drv, Rail: "simrail", NettingMinor: 500}); err != nil || len(j.Lines) != 2 {
		t.Fatalf("netting only: %+v %v", j, err)
	}
	for _, bad := range []*paymentsv1.PayoutRequested{
		{PayoutId: id, DriverId: drv, Rail: "simrail"},
		{PayoutId: id, DriverId: drv, Rail: "simrail", AmountMinor: -1, NettingMinor: 5},
		{PayoutId: "x", DriverId: drv, Rail: "simrail", AmountMinor: 1},
		{PayoutId: id, DriverId: drv, Rail: "Sim Rail", AmountMinor: 1},
	} {
		if _, err := PayoutReserved(bad); err == nil {
			t.Errorf("posted %+v", bad)
		}
	}
	j, err = PayoutPaid(&paymentsv1.PayoutSettled{PayoutId: id, DriverId: drv, Rail: "simrail", AmountMinor: 9000, FeeMinor: 20})
	if err != nil || j.Ref != "payout:"+id+":paid" || lines(j) != fmt.Sprint(map[string]string{"payout_clearing/D": "9000",
		"bank:operating/C": "900020", "expense:payout_fees/D": "20"}) {
		t.Fatalf("paid %v %v", lines(j), err)
	}
	j, err = PayoutReversed(&paymentsv1.PayoutFailed{PayoutId: id, DriverId: drv, Rail: "simrail", AmountMinor: 9000})
	if err != nil || j.Ref != "payout:"+id+":reversed" || lines(j) != fmt.Sprint(map[string]string{"payout_clearing/D": "9000",
		"driver_payable:" + drv + "/C": "9000"}) {
		t.Fatalf("reversed %v %v", lines(j), err)
	}
	j, err = PayoutReturned(&paymentsv1.PayoutReturned{PayoutId: id, DriverId: drv, Rail: "simrail", AmountMinor: 9000})
	if err != nil || j.Ref != "payout:"+id+":returned" || lines(j) != fmt.Sprint(map[string]string{"bank:operating/D": "9000",
		"driver_payable:" + drv + "/C": "9000"}) {
		t.Fatalf("returned %v %v", lines(j), err)
	}
}

// TestRefundTransferJournals is E3c: sent, paid with the fee, redirected from clearing or
// from the bank, and a voucher cancelled back to refund_payable.
func TestRefundTransferJournals(t *testing.T) {
	id, rider := "0193f1a2-0000-7000-8000-000000000003", "0193f1a2-0000-7000-8000-000000000004"
	lines := func(j Journal) string {
		got := map[string]int64{}
		for _, l := range j.Lines {
			got[l.Account+"/"+string(l.Side)] += l.Amount
		}
		return fmt.Sprint(got)
	}
	j, err := RefundSent(&paymentsv1.RefundSent{RefundId: id, RiderId: rider, Rail: "simrail", AmountMinor: 700})
	if err != nil || lines(j) != fmt.Sprint(map[string]int64{"refund_payable:" + rider + "/D": 700, "payout_clearing/C": 700}) {
		t.Fatalf("sent %v %v", lines(j), err)
	}
	j, err = RefundTransferPaid(&paymentsv1.RefundTransferSettled{RefundId: id, RiderId: rider, Rail: "simrail", AmountMinor: 700, FeeMinor: 20})
	if err != nil || lines(j) != fmt.Sprint(map[string]int64{"payout_clearing/D": 700, "bank:operating/C": 720, "expense:payout_fees/D": 20}) {
		t.Fatalf("paid %v %v", lines(j), err)
	}
	j, err = RefundRedirect(&paymentsv1.RefundRedirected{RefundId: id, RiderId: rider, Rail: "simrail", AmountMinor: 700})
	if err != nil || lines(j) != fmt.Sprint(map[string]int64{"payout_clearing/D": 700, "refund_payable:" + rider + "/C": 700}) {
		t.Fatalf("failed %v %v", lines(j), err)
	}
	j, err = RefundRedirect(&paymentsv1.RefundRedirected{RefundId: id, RiderId: rider, Rail: "simrail", AmountMinor: 700, Returned: true})
	if err != nil || lines(j) != fmt.Sprint(map[string]int64{"bank:operating/D": 700, "refund_payable:" + rider + "/C": 700}) {
		t.Fatalf("returned %v %v", lines(j), err)
	}
	j, err = VoucherCancel(&pricingv1.VoucherCancelled{VoucherId: id, RefundId: id, RiderId: rider, AmountMinor: 700})
	if err != nil || j.Ref != "voucher:"+id+":cancelled" ||
		lines(j) != fmt.Sprint(map[string]int64{"voucher_liability:" + id + "/D": 700, "refund_payable:" + rider + "/C": 700}) {
		t.Fatalf("cancelled %v %v", lines(j), err)
	}
	if _, err := RefundSent(&paymentsv1.RefundSent{RefundId: id, RiderId: rider, Rail: "simrail"}); err == nil {
		t.Fatal("a refund of nothing was posted")
	}
}

// TestDebtPaid is E4a: a driver's FPX payment of debt.
func TestDebtPaid(t *testing.T) {
	co, drv := "0193f1a2-0000-7000-8000-000000000006", "0193f1a2-0000-7000-8000-000000000007"
	j, err := DebtPaid(&paymentsv1.DriverDebtPaid{CheckoutId: co, DriverId: drv, AmountMinor: 3_000, Psp: "devpsp"})
	if err != nil || j.Ref != "debt:"+co+":paid" || j.Type != TypeDebtPaid || len(j.Lines) != 2 ||
		j.Lines[0].Account != "psp_clearing:devpsp" || j.Lines[1].Account != DriverCommissionReceivable(drv) ||
		j.Lines[1].Side != Credit || j.Lines[1].Amount != 3_000 {
		t.Fatalf("%+v %v", j, err)
	}
	if _, err := DebtPaid(&paymentsv1.DriverDebtPaid{CheckoutId: co, DriverId: drv, Psp: "devpsp"}); err == nil {
		t.Fatal("a payment of nothing")
	}
}

// TestChargebackTemplates is slice E4b (PAY-BR-33): the debit with its fee, then won or lost,
// and the settlement line that takes both from psp_clearing.
func TestChargebackTemplates(t *testing.T) {
	id := "0193f1a2-0000-7000-8000-000000000009"
	lines := func(j Journal) string {
		got := map[string]string{}
		for _, l := range j.Lines {
			got[l.Account+"/"+string(l.Side)] = fmt.Sprint(l.Amount)
		}
		return fmt.Sprint(got)
	}
	j, err := ChargebackOpened(&paymentsv1.ChargebackOpened{ChargebackId: id, Psp: "devpsp", AmountMinor: 2_000, FeeMinor: 1_500})
	want := map[string]string{"dispute_clearing:devpsp/D": "2000", "expense:chargebacks/D": "1500", "psp_clearing:devpsp/C": "3500"}
	if err != nil || j.Ref != "cb:"+id+":debit" || j.Type != TypeChargeback || lines(j) != fmt.Sprint(want) {
		t.Fatalf("debit %+v %v", j, err)
	}
	j, err = ChargebackClosed(&paymentsv1.ChargebackClosed{ChargebackId: id, Psp: "devpsp", AmountMinor: 2_000, Outcome: "WON"})
	want = map[string]string{"psp_clearing:devpsp/D": "2000", "dispute_clearing:devpsp/C": "2000"}
	if err != nil || j.Ref != "cb:"+id+":won" || lines(j) != fmt.Sprint(want) {
		t.Fatalf("won %+v %v", j, err)
	}
	j, err = ChargebackClosed(&paymentsv1.ChargebackClosed{ChargebackId: id, Psp: "devpsp", AmountMinor: 2_000, Outcome: "LOST"})
	want = map[string]string{"expense:chargebacks/D": "2000", "dispute_clearing:devpsp/C": "2000"}
	if err != nil || j.Ref != "cb:"+id+":lost" || j.Type != TypeChargebackLost || lines(j) != fmt.Sprint(want) {
		t.Fatalf("lost %+v %v", j, err)
	}
	if _, err := ChargebackClosed(&paymentsv1.ChargebackClosed{ChargebackId: id, Psp: "devpsp", AmountMinor: 2_000, Outcome: "MAYBE"}); err == nil {
		t.Fatal("an unknown outcome")
	}
	if _, err := ChargebackOpened(&paymentsv1.ChargebackOpened{ChargebackId: id, Psp: "devpsp", FeeMinor: 1_500}); err == nil {
		t.Fatal("a chargeback of nothing")
	}
	// A batch with a payment, its fee and the chargeback's debit.
	j, err = Settlement(&paymentsv1.SettlementBatchReconciled{Rail: "devpsp", BatchId: "b2", ValueDate: "2026-12-11",
		PaymentsMinor: 3_000, FeesMinor: 45, ChargebacksMinor: 3_500, NetMinor: 3_000 - 45 - 3_500})
	want = map[string]string{"settlement_clearing:devpsp/C": "545", "expense:psp_fees/D": "45", "psp_clearing:devpsp/D": "3500",
		"psp_clearing:devpsp/C": "3000"}
	if err != nil || lines(j) != fmt.Sprint(want) {
		t.Fatalf("settlement %+v %v", j, err)
	}
	// A batch that gives a won chargeback back.
	j, err = Settlement(&paymentsv1.SettlementBatchReconciled{Rail: "devpsp", BatchId: "b3", ValueDate: "2026-12-12",
		ChargebacksMinor: -2_000, NetMinor: 2_000})
	want = map[string]string{"settlement_clearing:devpsp/D": "2000", "psp_clearing:devpsp/C": "2000"}
	if err != nil || lines(j) != fmt.Sprint(want) {
		t.Fatalf("reversal settlement %+v %v", j, err)
	}
	if _, err := Settlement(&paymentsv1.SettlementBatchReconciled{Rail: "devpsp", BatchId: "b4", ValueDate: "2026-12-12",
		ChargebacksMinor: 100, NetMinor: 0}); err == nil {
		t.Fatal("an unbalanced batch")
	}
}
