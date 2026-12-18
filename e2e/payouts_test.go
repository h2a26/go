//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/gen/openapi/driverapi"
	"github.com/h2a26/go/gen/openapi/opsapi"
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
// the day is closed, after this run; what it shows is yesterday's batch made once the
// ledger answered for that day, the driver's own list, and a hold that one person places
// and two Finance users release.
func (r *run) payouts(t *testing.T) {
	fin, fin2, lead := r.staff(t, "finance"), r.staff(t, "finance2"), r.staff(t, "safetylead")
	yesterday := time.Now().In(time.FixedZone("MYT", 8*60*60)).AddDate(0, 0, -1).Format(time.DateOnly)
	var list opsapi.PayoutList
	if err := eventually(context.Background(), 90*time.Second, func() error {
		list = opsapi.PayoutList{}
		fin.do(t, http.MethodGet, "/payouts?day="+yesterday, nil).expect(t, http.StatusOK, &list)
		if list.Batch == nil {
			return fmt.Errorf("no batch for %s yet", yesterday)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, p := range list.Payouts {
		if p.DriverId == r.driverID {
			t.Fatalf("today's earnings in yesterday's batch: %+v", p)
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
