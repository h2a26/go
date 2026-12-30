//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/h2a26/go/gen/openapi/opsapi"
)

// ledgerOfRecord: Finance reads the books, adjusts them four-eyes, extends the chart of
// accounts and reverses a journal once (PAY-FR-14, PAY-BR-21..23; TSD §5.12).
func (r *run) ledgerOfRecord(t *testing.T) {
	fin, fin2 := r.staff(t, "finance"), r.staff(t, "finance2")
	today := time.Now().In(time.FixedZone("MYT", 8*60*60)).Format(time.DateOnly)

	r.staff(t, "cs1").do(t, http.MethodGet, "/ledger/trial-balance?date="+today, nil).
		refused(t, http.StatusForbidden, "https://errors.ops-bff.rh/ROLE_REQUIRED")
	var tb opsapi.TrialBalance
	fin.do(t, http.MethodGet, "/ledger/trial-balance?date="+today, nil).expect(t, http.StatusOK, &tb)
	if tb.Final || tb.DebitTotalMinor != tb.CreditTotalMinor || !slices.ContainsFunc(tb.Rows, func(x struct {
		Accounts    int               `json:"accounts"`
		CreditMinor int64             `json:"credit_minor"`
		DebitMinor  int64             `json:"debit_minor"`
		Entry       opsapi.ChartEntry `json:"entry"`
	}) bool {
		return x.Entry.Key == "driver_payable:*" && x.CreditMinor > 0
	}) {
		t.Fatalf("trial balance: %+v", tb)
	}
	var j opsapi.Journal
	fin.do(t, http.MethodGet, "/ledger/journal?ref="+url.QueryEscape("trip:"+r.tripID+":completion"), nil).expect(t, http.StatusOK, &j)
	if j.Type != "TRIP_COMPLETION" || j.AccountingDate == "" {
		t.Fatalf("journal: %+v", j)
	}

	// An opening balance: proposed by one Finance user, approved by another.
	opening := opsapi.AdjustmentProposal{Kind: opsapi.MANUAL, ReasonCode: opsapi.AdjustmentProposalReasonCodeOPENINGBALANCE,
		Note: "e2e: opening balance of the operating account", Lines: &[]opsapi.AdjustmentLine{
			{AccountCode: "bank:operating", Direction: opsapi.AdjustmentLineDirectionD, AmountMinor: 100_000},
			{AccountCode: "equity:opening", Direction: opsapi.AdjustmentLineDirectionC, AmountMinor: 100_000}}}
	var a opsapi.Adjustment
	fin.do(t, http.MethodPost, "/ledger/adjustments", opening).expect(t, http.StatusOK, &a)
	if a.State != "PENDING" {
		t.Fatalf("proposal: %+v", a)
	}
	fin.do(t, http.MethodPost, "/ledger/adjustments/"+a.AdjustmentId+"/approve", opsapi.AdjustmentDecision{}).
		refused(t, http.StatusForbidden, "https://errors.ledger.rh/SAME_STAFF")
	fin2.do(t, http.MethodPost, "/ledger/adjustments/"+a.AdjustmentId+"/approve", opsapi.AdjustmentDecision{}).
		expect(t, http.StatusOK, &a)
	if a.State != "POSTED" || a.ExternalRef == nil {
		t.Fatalf("approval: %+v", a)
	}

	// An account not in the chart is refused until Finance adds it (four-eyes; admin cannot).
	office := opsapi.AdjustmentProposal{Kind: opsapi.MANUAL, ReasonCode: opsapi.AdjustmentProposalReasonCodeRECLASSIFICATION,
		Note: "e2e: office costs paid from the operating account", Lines: &[]opsapi.AdjustmentLine{
			{AccountCode: "expense:office", Direction: opsapi.AdjustmentLineDirectionD, AmountMinor: 2_500},
			{AccountCode: "bank:operating", Direction: opsapi.AdjustmentLineDirectionC, AmountMinor: 2_500}}}
	var chart opsapi.ParamSet
	fin.do(t, http.MethodGet, "/params/ledger/ledger.chart/versions/0", nil).expect(t, http.StatusOK, &chart)
	entries, _ := (*chart.Body)["entries"].([]any)
	if !slices.ContainsFunc(entries, func(e any) bool { m, _ := e.(map[string]any); return m["key"] == "expense:office" }) {
		fin.do(t, http.MethodPost, "/ledger/adjustments", office).
			refused(t, http.StatusUnprocessableEntity, "https://errors.ledger.rh/UNKNOWN_ACCOUNT")
		patch := opsapi.ParamProposal{Note: "e2e: an account for office costs", Patch: map[string]any{
			"entries": append(entries, map[string]any{"key": "expense:office", "name": "Office costs", "class": "EXPENSE",
				"report_line": "Overheads", "gl_code": "6100"})}}
		r.staff(t, "admin").do(t, http.MethodPost, "/params/ledger/ledger.chart/proposals", patch).expect(t, http.StatusForbidden, nil)
		var proposed opsapi.ParamResult
		fin.do(t, http.MethodPost, "/params/ledger/ledger.chart/proposals", patch).expect(t, http.StatusOK, &proposed)
		fin2.do(t, http.MethodPost, "/params/ledger/ledger.chart/versions/"+strconv.Itoa(int(proposed.Set.Version))+"/approve",
			opsapi.ParamDecision{Note: "e2e: checked with the GL"}).expect(t, http.StatusOK, nil)
	}
	var spend opsapi.Adjustment
	if err := eventually(context.Background(), 10*time.Second, func() error {
		res := fin.do(t, http.MethodPost, "/ledger/adjustments", office)
		if res.status != http.StatusOK {
			return fmt.Errorf("office costs: %s", res)
		}
		res.expect(t, http.StatusOK, &spend)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fin2.do(t, http.MethodPost, "/ledger/adjustments/"+spend.AdjustmentId+"/approve", opsapi.AdjustmentDecision{}).
		expect(t, http.StatusOK, &spend)

	// Booked by mistake: reversed once, and only once.
	undo := opsapi.AdjustmentProposal{Kind: opsapi.REVERSAL, ReasonCode: opsapi.AdjustmentProposalReasonCodeCORRECTION, ReversesRef: spend.ExternalRef,
		Note: "e2e: the office costs were paid by the landlord"}
	var rev opsapi.Adjustment
	fin2.do(t, http.MethodPost, "/ledger/adjustments", undo).expect(t, http.StatusOK, &rev)
	fin.do(t, http.MethodPost, "/ledger/adjustments", undo).refused(t, http.StatusConflict, "https://errors.ledger.rh/ALREADY_REVERSED")
	fin.do(t, http.MethodPost, "/ledger/adjustments/"+rev.AdjustmentId+"/approve", opsapi.AdjustmentDecision{}).
		expect(t, http.StatusOK, &rev)
	var reversal opsapi.Journal
	fin.do(t, http.MethodGet, "/ledger/journal?ref="+url.QueryEscape(*rev.ExternalRef), nil).expect(t, http.StatusOK, &reversal)
	if reversal.Type != "REVERSAL" || reversal.ReversesTxnId == nil || len(reversal.Entries) != 2 {
		t.Fatalf("reversal: %+v", reversal)
	}

	// The statements balance, and the bank account's history runs from its opening.
	var st opsapi.Statements
	fin.do(t, http.MethodGet, "/ledger/statements?from="+today+"&to="+today, nil).expect(t, http.StatusOK, &st)
	if st.AssetsMinor != st.LiabilitiesMinor+st.EquityMinor+st.EarningsToDateMinor || st.EquityMinor < 100_000 {
		t.Fatalf("statements: %+v", st)
	}
	var h opsapi.AccountHistory
	fin.do(t, http.MethodGet, "/ledger/account-history?account=bank:operating&from="+today+"&to="+today+"&page_size=200", nil).
		expect(t, http.StatusOK, &h)
	running := h.OpeningMinor
	for _, e := range h.Entries {
		if e.Direction == "D" {
			running += e.AmountMinor
		} else {
			running -= e.AmountMinor
		}
		if e.RunningMinor != running {
			t.Fatalf("running balance: %+v", h)
		}
	}
	if len(h.Entries) < 3 {
		t.Fatalf("bank history: %+v", h)
	}
	var days opsapi.LedgerDays
	fin.do(t, http.MethodGet, "/ledger/days?from="+today+"&to="+today, nil).expect(t, http.StatusOK, &days)
	if len(days.Days) != 1 || days.Days[0].Closed || days.Days[0].Journals == 0 || days.Days[0].DebitsMinor != days.Days[0].CreditsMinor {
		t.Fatalf("days: %+v", days)
	}
	fin.do(t, http.MethodPost, "/ledger/months/"+today[:7]+"/propose-close", nil).
		refused(t, http.StatusConflict, "https://errors.ledger.rh/MONTH_NOT_READY")
}
