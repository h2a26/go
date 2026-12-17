//go:build e2e

package e2e

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"testing"

	"github.com/h2a26/go/gen/openapi/driverapi"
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
