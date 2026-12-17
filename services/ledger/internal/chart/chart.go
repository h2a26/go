// Package chart is the chart of accounts (PAY-P-17, PAY-BR-23; payments-ledger TSD §5.12):
// Finance's names, statement lines and general-ledger codes for every account kind, as the
// four-eyes parameter set ledger.chart. The structure of an account (class, side, owner) is
// code (postings.Describe); the chart must agree with it and cannot drop what the code
// posts to. A platform account (revenue:*, expense:*, equity:*) not in the chart is refused.
package chart

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/ledger/internal/postings"
)

// Entry is one account kind: a family ("driver_payable:*", one account per owner or name)
// or a single account ("revenue:commission").
type Entry struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	Class      string `json:"class"`
	ReportLine string `json:"report_line"`
	GLCode     string `json:"gl_code"`
}

// Family reports whether the entry covers a family of accounts.
func (e Entry) Family() bool { return strings.HasSuffix(e.Key, ":*") }

// Chart is the active chart.
type Chart struct {
	Ref     string  `json:"-"`
	Entries []Entry `json:"entries"`
}

// Lookup returns the entry an account code belongs to.
func (c Chart) Lookup(code string) (Entry, bool) {
	prefix, _, _ := strings.Cut(code, ":")
	for _, e := range c.Entries {
		if e.Key == code || (e.Family() && e.Key == prefix+":*") {
			return e, true
		}
	}
	return Entry{}, false
}

// Allow refuses a code the ledger does not know or the chart does not list.
func (c Chart) Allow(code string) error {
	if _, err := postings.Describe(code); err != nil {
		return err
	}
	if _, ok := c.Lookup(code); !ok {
		return apperr.New(apperr.Invalid, postings.ReasonUnknownAccount, fmt.Sprintf("account %q is not in the chart of accounts (%s)", code, c.Ref))
	}
	return nil
}

var classes = []string{postings.Asset, postings.Liability, postings.Equity, postings.Revenue, postings.Expense}

// Validate checks the chart against the code: every family and every account the code
// posts to is present with the class the code gives it, and nothing else is malformed.
func (c Chart) Validate() error {
	var errs []error
	seen := map[string]bool{}
	for _, e := range c.Entries {
		if seen[e.Key] {
			errs = append(errs, fmt.Errorf("%s: listed twice", e.Key))
			continue
		}
		seen[e.Key] = true
		if !slices.Contains(classes, e.Class) {
			errs = append(errs, fmt.Errorf("%s: class %q is not one of %v", e.Key, e.Class, classes))
			continue
		}
		if strings.TrimSpace(e.Name) == "" || strings.TrimSpace(e.ReportLine) == "" || len(e.Name) > 80 || len(e.ReportLine) > 80 || len(e.GLCode) > 20 {
			errs = append(errs, fmt.Errorf("%s: name and report_line are 1 to 80 characters, gl_code at most 20", e.Key))
		}
		want, err := structural(e)
		if err != nil {
			errs = append(errs, err)
		} else if want != e.Class {
			errs = append(errs, fmt.Errorf("%s: the ledger books it as %s, not %s", e.Key, want, e.Class))
		}
	}
	for _, f := range postings.Families {
		if !seen[f.Prefix+":*"] {
			errs = append(errs, fmt.Errorf("%s:* is missing: the ledger posts to it", f.Prefix))
		}
	}
	for code := range postings.Singles {
		if !seen[code] {
			errs = append(errs, fmt.Errorf("%s is missing: the ledger posts to it", code))
		}
	}
	for _, code := range postings.Platform {
		if !seen[code] {
			errs = append(errs, fmt.Errorf("%s is missing: the ledger posts to it", code))
		}
	}
	return errors.Join(errs...)
}

// structural is the class the code gives an entry's key.
func structural(e Entry) (string, error) {
	if e.Family() {
		prefix := strings.TrimSuffix(e.Key, ":*")
		for _, f := range postings.Families {
			if f.Prefix == prefix {
				return f.Class, nil
			}
		}
		return "", fmt.Errorf("%s: no such family of accounts", e.Key)
	}
	a, err := postings.Describe(e.Key)
	if err != nil {
		return "", fmt.Errorf("%s: %w", e.Key, err)
	}
	if a.OwnerType != "" || slices.ContainsFunc(postings.Families, func(f postings.Family) bool { return strings.HasPrefix(e.Key, f.Prefix+":") }) {
		return "", fmt.Errorf("%s: list the family %s:* instead of one of its accounts", e.Key, strings.SplitN(e.Key, ":", 2)[0])
	}
	return a.Kind, nil
}

// Default is the ADR-0012 chart with ADR-0021's additions (version 1 of ledger.chart).
// Report lines group accounts on the statements; GL codes are left for Finance to fill.
func Default() Chart {
	e := func(key, name, class, line string) Entry {
		return Entry{Key: key, Name: name, Class: class, ReportLine: line}
	}
	const (
		cash        = "Cash and bank"
		clearing    = "Funds in transit"
		receivables = "Receivables"
		driversOwed = "Amounts owed to drivers"
		ridersOwed  = "Amounts owed to riders"
		other       = "Other liabilities"
		equity      = "Equity"
		fees        = "Platform fees"
		otherIncome = "Other income"
		incentives  = "Promotions and incentives"
		refunds     = "Refunds and goodwill"
		credit      = "Bad debt"
		payments    = "Payment costs"
	)
	return Chart{Entries: []Entry{
		e("bank:*", "Platform bank accounts", postings.Asset, cash),
		e("psp_clearing:*", "Card and wallet payments not yet settled", postings.Asset, clearing),
		e("settlement_clearing:*", "Settlements in transit", postings.Asset, clearing),
		e("dispute_clearing:*", "Disputed payments", postings.Asset, clearing),
		e("rider_receivable:*", "Rider receivables", postings.Asset, receivables),
		e("driver_commission_receivable:*", "Driver commission receivables (cash trips)", postings.Asset, receivables),
		e("driver_payable:*", "Driver earnings payable", postings.Liability, driversOwed),
		e(postings.PayoutClearing, "Payouts in transit", postings.Liability, driversOwed),
		e("refund_payable:*", "Refunds payable to riders", postings.Liability, ridersOwed),
		e("voucher_liability:*", "Refund vouchers outstanding", postings.Liability, ridersOwed),
		e(postings.Suspense, "Suspense (unexplained receipts)", postings.Liability, other),
		e(postings.EquityOpening, "Opening balances", postings.Equity, equity),
		e(postings.RevenueCommission, "Commission", postings.Revenue, fees),
		e(postings.RevenueBookingFee, "Booking fees", postings.Revenue, fees),
		e(postings.RevenueCancellation, "Cancellation fee share", postings.Revenue, fees),
		e(postings.RevenueSurcharge, "Surcharges", postings.Revenue, fees),
		e(postings.RevenueRounding, "Fare rounding", postings.Revenue, otherIncome),
		e(postings.RevenueVoucherBreakage, "Expired vouchers (provisional)", postings.Revenue, otherIncome),
		e(postings.RevenueRecovery, "Bad debt recovered", postings.Revenue, otherIncome),
		e(postings.ExpensePromo, "Promotions", postings.Expense, incentives),
		e(postings.ExpenseTopup, "Driver top-ups", postings.Expense, incentives),
		e(postings.ExpenseCompensation, "Driver compensation", postings.Expense, incentives),
		e(postings.ExpenseRefunds, "Platform-liable refunds", postings.Expense, refunds),
		e(postings.ExpenseGoodwill, "Goodwill refunds", postings.Expense, refunds),
		e(postings.ExpenseFailedCapture, "Rider bad debt written off", postings.Expense, credit),
		e(postings.ExpenseDriverBadDebt, "Driver bad debt written off", postings.Expense, credit),
		e(postings.ExpensePSPFees, "Payment provider fees", postings.Expense, payments),
		e(postings.ExpensePayoutFees, "Payout fees", postings.Expense, payments),
		e(postings.ExpenseChargebacks, "Chargebacks", postings.Expense, payments),
	}}
}
