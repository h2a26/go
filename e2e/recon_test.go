//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/h2a26/go/gen/openapi/opsapi"
	"github.com/h2a26/go/gen/openapi/riderapi"
)

// sandbox calls the stand-in PSP's sandbox controls (rails/sim), as a vendor's sandbox.
func (r *run) sandbox(t *testing.T, path string, body any, out any) {
	t.Helper()
	b, _ := json.Marshal(body)
	res, err := plain.Post(r.pspBase+path, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("sandbox %s: %s", path, res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		t.Fatal(err)
	}
}

// reconciled is slice E2 (PAY-FR-10, PAY-BR-24..26; TSD §5.13): the trip's capture is an
// instruction; the stand-in PSP settles it in a batch paid into the stand-in bank, and
// reconciliation matches all three and posts the settlement; a transfer nobody announced
// goes to suspense as a break that Finance resolves with a four-eyes manual journal.
func (r *run) reconciled(t *testing.T) {
	fin, fin2 := r.staff(t, "finance"), r.staff(t, "finance2")
	var p riderapi.TripPayment
	r.rider.do(t, http.MethodGet, "/trips/"+r.tripID+"/payment", nil).expect(t, http.StatusOK, &p)
	if len(p.Charges) == 0 {
		t.Fatalf("payment: %+v", p)
	}
	charge := p.Charges[0].ChargeId
	var ins opsapi.InstructionList
	fin.do(t, http.MethodGet, "/recon/instructions?source_id="+charge, nil).expect(t, http.StatusOK, &ins)
	if len(ins.Instructions) != 1 || ins.Instructions[0].Kind != "CAPTURE" || ins.Instructions[0].State != "ACCEPTED" ||
		ins.Instructions[0].AmountMinor != r.fare || ins.Instructions[0].LedgerRef != "charge:"+charge+":capture" {
		t.Fatalf("instruction: %+v", ins)
	}

	var cut struct {
		BatchID string `json:"batch_id"`
	}
	r.sandbox(t, "/sandbox/settlements", struct{}{}, &cut)
	stray := int64(1000 + rand.IntN(9000))
	var credit struct {
		BankRef string `json:"bank_ref"`
	}
	r.sandbox(t, "/sandbox/bank/credits", map[string]any{"amount_minor": stray, "reference": "e2e transfer " + r.tripID[:8]}, &credit)
	if cut.BatchID == "" || credit.BankRef == "" {
		t.Fatalf("sandbox: %+v %+v", cut, credit)
	}

	r.staff(t, "cs1").do(t, http.MethodGet, "/recon/breaks", nil).
		refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/ROLE_REQUIRED")
	var run opsapi.ReconRun
	fin.do(t, http.MethodPost, "/recon/run", nil).expect(t, http.StatusOK, &run)
	if run.BatchesImported < 1 || run.BankLinesImported < 2 {
		t.Fatalf("run: %+v", run)
	}
	fin.do(t, http.MethodGet, "/recon/instructions?source_id="+charge, nil).expect(t, http.StatusOK, &ins)
	if i := ins.Instructions[0]; i.State != "SETTLED" || i.BatchId == nil || *i.BatchId != cut.BatchID {
		t.Fatalf("not settled in %s: %+v", cut.BatchID, i)
	}
	var batches opsapi.SettlementBatchList
	fin.do(t, http.MethodGet, "/recon/batches?limit=20", nil).expect(t, http.StatusOK, &batches)
	i := slices.IndexFunc(batches.Batches, func(b opsapi.SettlementBatch) bool { return b.BatchId == cut.BatchID })
	if i < 0 || batches.Batches[i].BankRef == nil || batches.Batches[i].FeeMinor <= 0 || batches.Batches[i].MatchedLines < 1 {
		t.Fatalf("batch %s: %+v", cut.BatchID, batches)
	}
	batch := batches.Batches[i]

	// The ledger posts the batch and its payout: the card money leaves psp_clearing for the bank.
	for _, ref := range []string{"settle:devpsp:" + cut.BatchID, "bank:operating:" + *batch.BankRef} {
		if err := eventually(context.Background(), 15*time.Second, func() error {
			res := fin.do(t, http.MethodGet, "/ledger/journal?ref="+url.QueryEscape(ref), nil)
			if res.status != http.StatusOK {
				return fmt.Errorf("%s: %s", ref, res)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	// The transfer nobody announced is a break whose money is in suspense.
	var breaks opsapi.ReconBreakList
	fin.do(t, http.MethodGet, "/recon/breaks?limit=200", nil).expect(t, http.StatusOK, &breaks)
	k := slices.IndexFunc(breaks.Breaks, func(b opsapi.ReconBreak) bool { return b.Subject == "operating:"+credit.BankRef })
	if k < 0 || breaks.Breaks[k].Kind != "UNEXPLAINED_BANK_LINE" || !breaks.Breaks[k].Suspense ||
		breaks.Breaks[k].AmountMinor != stray || len(breaks.Open) == 0 {
		t.Fatalf("break for %s: %+v", credit.BankRef, breaks)
	}
	brk := breaks.Breaks[k].BreakId
	fin.do(t, http.MethodPost, "/recon/breaks/"+brk+"/resolve", opsapi.BreakResolution{Resolution: "NO_ACTION",
		Note: "e2e: we know who sent it"}).refused(t, http.StatusUnprocessableEntity, "https://errors.payments.rh/ADJUSTMENT_REQUIRED")

	// It was the driver paying their commission debt by transfer: out of suspense, four-eyes.
	move := opsapi.AdjustmentProposal{Kind: opsapi.MANUAL, ReasonCode: opsapi.CORRECTION,
		Note: "e2e: the driver paid their commission debt by bank transfer", Lines: &[]opsapi.AdjustmentLine{
			{AccountCode: "suspense", Direction: opsapi.AdjustmentLineDirectionD, AmountMinor: stray},
			{AccountCode: "driver_commission_receivable:" + r.driverID, Direction: opsapi.AdjustmentLineDirectionC, AmountMinor: stray}}}
	var a opsapi.Adjustment
	fin.do(t, http.MethodPost, "/ledger/adjustments", move).expect(t, http.StatusOK, &a)
	fin2.do(t, http.MethodPost, "/ledger/adjustments/"+a.AdjustmentId+"/approve", opsapi.AdjustmentDecision{}).expect(t, http.StatusOK, &a)
	if a.ExternalRef == nil {
		t.Fatalf("adjustment: %+v", a)
	}
	resolve := opsapi.BreakResolution{Resolution: "ADJUSTED", JournalRef: a.ExternalRef,
		Note: "e2e: moved to the driver's commission debt"}
	var b opsapi.ReconBreak
	fin.do(t, http.MethodPost, "/recon/breaks/"+brk+"/resolve", resolve).expect(t, http.StatusOK, &b)
	if b.State != "RESOLVED" || b.Resolution == nil || *b.Resolution != "ADJUSTED" || b.ResolvedBy == nil {
		t.Fatalf("resolved: %+v", b)
	}
	fin2.do(t, http.MethodPost, "/recon/breaks/"+brk+"/resolve", resolve).
		refused(t, http.StatusConflict, "https://errors.payments.rh/BREAK_RESOLVED")

	today := time.Now().In(time.FixedZone("MYT", 8*60*60)).Format(time.DateOnly)
	var tb opsapi.TrialBalance
	fin.do(t, http.MethodGet, "/ledger/trial-balance?date="+today, nil).expect(t, http.StatusOK, &tb)
	if tb.DebitTotalMinor != tb.CreditTotalMinor {
		t.Fatalf("trial balance: %+v", tb)
	}
}
