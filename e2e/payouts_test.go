//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/gen/openapi/driverapi"
	"github.com/h2a26/go/gen/openapi/opsapi"
	"github.com/h2a26/go/gen/openapi/riderapi"
)

// bankAccount is slice E3a (PAY-BR-08, PAY-BR-27; payments TSD §5.14): the driver adds a
// payout account only with a fresh step-up, and only one the bank holds in their legal
// name; it then cools off before any payout.
func (r *run) bankAccount(t *testing.T) {
	// The bank's directory, as the stand-in payout rail's sandbox registers it.
	own := fmt.Sprintf("8%08d1", rand.IntN(100_000_000))
	other := fmt.Sprintf("8%08d1", rand.IntN(100_000_000))
	var ok map[string]string
	r.sandbox(t, "/sandbox/payees", map[string]string{"bank_code": "MBB", "account_number": own, "holder_name": "AMINAH BINTI ALI"}, &ok)
	r.sandbox(t, "/sandbox/payees", map[string]string{"bank_code": "MBB", "account_number": other, "holder_name": "SITI BINTI OMAR"}, &ok)

	var none driverapi.BankAccountView
	r.driver.do(t, http.MethodGet, "/bank-account", nil).expect(t, http.StatusOK, &none)
	if none.HasAccount {
		t.Fatalf("an account before any was added: %+v", none)
	}
	body := driverapi.BankAccountRequest{BankCode: "MBB", AccountNumber: own}
	r.driver.do(t, http.MethodPut, "/bank-account", body).
		refused(t, http.StatusForbidden, "https://errors.identity.rh/STEP_UP_REQUIRED")

	var ch driverapi.OtpChallenge
	r.driver.do(t, http.MethodPost, "/step-up", driverapi.StepUpRequest{Purpose: driverapi.BANKACCOUNT}).expect(t, http.StatusOK, &ch)
	var up driverapi.StepUpToken
	r.driver.do(t, http.MethodPost, "/step-up/verify", driverapi.StepUpVerifyRequest{ChallengeId: ch.ChallengeId, Code: devOTP}).
		expect(t, http.StatusOK, &up)
	if up.Purpose != "BANK_ACCOUNT" || up.AccessToken == "" {
		t.Fatalf("step-up: %+v", up)
	}
	bearer := withHeader("Authorization", "Bearer "+up.AccessToken)

	r.driver.do(t, http.MethodPut, "/bank-account", driverapi.BankAccountRequest{BankCode: "MBB", AccountNumber: other}, bearer).
		refused(t, http.StatusUnprocessableEntity, "https://errors.payments.rh/NAME_MISMATCH")
	var a driverapi.BankAccountView
	r.driver.do(t, http.MethodPut, "/bank-account", body, bearer).expect(t, http.StatusOK, &a)
	if !a.HasAccount || a.Changed == nil || !*a.Changed || *a.Last4 != own[len(own)-4:] || *a.State != "ACTIVE" ||
		a.HolderName != nil || a.CoolOffUntilMs == nil {
		t.Fatalf("account: %+v", a)
	}
	var got driverapi.BankAccountView
	r.driver.do(t, http.MethodGet, "/bank-account", nil).expect(t, http.StatusOK, &got)
	if !got.HasAccount || *got.Last4 != *a.Last4 || *got.BankName != "Maybank" {
		t.Fatalf("read back: %+v", got)
	}
	r.payoutAccount = own
}

// payouts is slice E3b (PAY-BR-28, 29; payments TSD §5.14). Today's earnings are paid once
// the day is closed, after this run; what it shows is the latest due day's batch, made once
// the ledger answered for that day, the driver's own list, and a hold that one person places
// and two Finance users release.
func (r *run) payouts(t *testing.T) {
	fin, fin2, lead := r.staff(t, "finance"), r.staff(t, "finance2"), r.staff(t, "safetylead")
	// A day's batch is due at 02:00 MYT on the next day (PAY-P-21, 26 h after its midnight),
	// so between midnight and 02:00 the latest due day is the one before yesterday.
	due := time.Now().Add(-26 * time.Hour).In(time.FixedZone("MYT", 8*60*60)).Format(time.DateOnly)
	var list opsapi.PayoutList
	if err := eventually(context.Background(), 90*time.Second, func() error {
		list = opsapi.PayoutList{}
		fin.do(t, http.MethodGet, "/payouts?day="+due, nil).expect(t, http.StatusOK, &list)
		if list.Batch == nil {
			return fmt.Errorf("no batch for %s yet", due)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, p := range list.Payouts {
		if p.DriverId == r.driverID {
			t.Fatalf("today's earnings in the batch for %s: %+v", due, p)
		}
	}
	var mine driverapi.PayoutList
	r.driver.do(t, http.MethodGet, "/payouts", nil).expect(t, http.StatusOK, &mine)
	if len(mine.Payouts) != 0 {
		t.Fatalf("a payout before the day closed: %+v", mine)
	}

	body := opsapi.PayoutHoldRequest{DriverId: uuid.MustParse(r.driverID), Reason: "FRAUD_REVIEW", Note: "checking a fraud ring report"}
	r.staff(t, "cs1").do(t, http.MethodPost, "/payouts/holds", body).expect(t, http.StatusForbidden, nil)
	var h opsapi.PayoutHold
	lead.do(t, http.MethodPost, "/payouts/holds", body).expect(t, http.StatusOK, &h)
	if h.Source != "SAFETY" || h.State != "OPEN" {
		t.Fatalf("hold: %+v", h)
	}
	lead.do(t, http.MethodPost, "/payouts/holds/"+h.HoldId+"/release", opsapi.PayoutHoldReleaseRequest{Note: "no fraud found here"}).
		expect(t, http.StatusForbidden, nil)
	fin.do(t, http.MethodPost, "/payouts/holds/"+h.HoldId+"/release", opsapi.PayoutHoldReleaseRequest{Note: "no fraud found here"}).
		expect(t, http.StatusOK, &h)
	fin.do(t, http.MethodPost, "/payouts/holds/"+h.HoldId+"/approve-release", nil).
		refused(t, http.StatusConflict, "https://errors.payments.rh/SAME_STAFF")
	fin2.do(t, http.MethodPost, "/payouts/holds/"+h.HoldId+"/approve-release", nil).expect(t, http.StatusOK, &h)
	if h.State != "RELEASED" || h.ReleasedBy == nil {
		t.Fatalf("released: %+v", h)
	}
	var held opsapi.PayoutHoldList
	fin.do(t, http.MethodGet, "/payouts/holds?driver_id="+r.driverID, nil).expect(t, http.StatusOK, &held)
	if len(held.Holds) != 0 {
		t.Fatalf("still held: %+v", held)
	}
}

// refundToBank is slice E3c (PAY-BR-31): the rider's voucher becomes a bank transfer once
// they have an account; pricing cancels the voucher. The transfer itself waits for the
// account's cool-off (PAY-P-04, a day), so its payment is shown by the integration tests.
func (r *run) refundToBank(t *testing.T) {
	path := "/refunds/" + r.voucherRefundID + "/to-bank"
	r.rider.do(t, http.MethodPost, path, nil).refused(t, http.StatusConflict, "https://errors.payments.rh/NO_BANK_ACCOUNT")

	own := fmt.Sprintf("8%08d1", rand.IntN(100_000_000))
	var ok map[string]string
	r.sandbox(t, "/sandbox/payees", map[string]string{"bank_code": "MBB", "account_number": own, "holder_name": "NUR BINTI AHMAD"}, &ok)
	var ch riderapi.OtpChallenge
	r.rider.do(t, http.MethodPost, "/step-up", riderapi.StepUpRequest{Purpose: riderapi.BANKACCOUNT}).expect(t, http.StatusOK, &ch)
	var up riderapi.StepUpToken
	r.rider.do(t, http.MethodPost, "/step-up/verify", riderapi.StepUpVerifyRequest{ChallengeId: ch.ChallengeId, Code: devOTP}).
		expect(t, http.StatusOK, &up)
	var a riderapi.BankAccountView
	r.rider.do(t, http.MethodPut, "/bank-account", riderapi.BankAccountRequest{BankCode: "MBB", AccountNumber: own},
		withHeader("Authorization", "Bearer "+up.AccessToken)).expect(t, http.StatusOK, &a)

	var f riderapi.Refund
	r.rider.do(t, http.MethodPost, path, nil).expect(t, http.StatusOK, &f)
	if f.State != "APPROVED" || f.Destination == nil || *f.Destination != "BANK_TRANSFER" {
		t.Fatalf("converted: %+v", f)
	}
	var again riderapi.Refund
	r.rider.do(t, http.MethodPost, path, nil).expect(t, http.StatusOK, &again)
	if again.State != f.State || *again.Destination != "BANK_TRANSFER" {
		t.Fatalf("converted twice: %+v", again)
	}
	var vs riderapi.VoucherList
	r.rider.do(t, http.MethodGet, "/me/vouchers", nil).expect(t, http.StatusOK, &vs)
	if !slices.ContainsFunc(vs.Vouchers, func(v riderapi.Voucher) bool { return v.State == "CANCELLED" }) ||
		slices.ContainsFunc(vs.Vouchers, func(v riderapi.Voucher) bool { return v.State == "ISSUED" }) {
		t.Fatalf("vouchers after the conversion: %+v", vs.Vouchers)
	}
}

// statement is slice E3c (PAY-BR-10, 11): this week's statement, provisional as the week
// is not over, adds up from the opening to the closing figure.
func (r *run) statement(t *testing.T) {
	today := time.Now().In(time.FixedZone("MYT", 8*60*60))
	mon := today.AddDate(0, 0, -((int(today.Weekday()) + 6) % 7))
	monday := mon.Format(time.DateOnly)
	var s driverapi.Statement
	r.driver.do(t, http.MethodGet, "/statements?period=WEEK&start="+monday, nil).expect(t, http.StatusOK, &s)
	sum := s.OpeningMinor - s.PayoutsPaidMinor + s.PayoutsReturnedMinor + s.DebtPaidMinor
	for _, l := range s.Earnings {
		sum += l.AmountMinor
	}
	for _, l := range s.Deductions {
		sum -= l.AmountMinor
	}
	if !s.Provisional || sum != s.ClosingMinor || len(s.Earnings) == 0 {
		t.Fatalf("statement does not add up (%d): %+v", sum, s)
	}
	tuesday := mon.AddDate(0, 0, 1).Format(time.DateOnly)
	r.driver.do(t, http.MethodGet, "/statements?period=WEEK&start="+tuesday, nil).
		refused(t, http.StatusUnprocessableEntity, "https://errors.driver-bff.rh/STATEMENT_PERIOD")
}

// debtCheckout is slice E4a (PAY-BR-32) for a driver without debt: nothing to pay. A
// driver's payment is the integration tests' (a run has no cash trips).
func (r *run) debtCheckout(t *testing.T) {
	r.driver.do(t, http.MethodPost, "/debt/checkout", driverapi.DebtCheckoutRequest{Method: driverapi.FPX}).
		refused(t, http.StatusConflict, "https://errors.payments.rh/NOTHING_DUE")
}
