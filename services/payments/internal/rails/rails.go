// Package rails holds the ports reconciliation reads (payments-ledger TSD §5.13, ADR-0021
// D3): what an acquirer settled to us, in batches, and the statements of the platform's
// bank accounts. Payments themselves go through psp.PSP. Locally the simulators in
// rails/sim implement both; a vendor adapter is accepted by passing rails/railtest.
package rails

import (
	"context"
	"time"
)

// Line kinds in a settlement batch.
const (
	Payment = "PAYMENT"
	Refund  = "REFUND"
)

// BatchHeader names a settlement batch and the day its net is paid.
type BatchHeader struct {
	ID string
	// ValueDate is the business date (YYYY-MM-DD) the bank receives the net.
	ValueDate string
}

// Line is one movement the acquirer settled. Gross is what moved (positive); Net is
// Gross less Fee for a payment and minus Gross less Fee for a refund.
type Line struct {
	Ref             string
	Kind            string
	Gross, Fee, Net int64
}

// Batch is a settlement batch with its lines.
type Batch struct {
	BatchHeader
	Lines []Line
}

// Net is what the batch pays (negative: what it takes).
func (b Batch) Net() int64 {
	var n int64
	for _, l := range b.Lines {
		n += l.Net
	}
	return n
}

// Settlements is what an acquirer settles to the platform.
type Settlements interface {
	// Rail is the adapter's name, as on instructions (psp.PSP.Name).
	Rail() string
	// Batches returns the batches cut after the one named (all when after is empty),
	// oldest first.
	Batches(ctx context.Context, after string) ([]BatchHeader, error)
	// Batch returns one batch; an unknown ID is apperr.NotFound.
	Batch(ctx context.Context, id string) (Batch, error)
}

// BankLine is one line of a bank statement: money in (positive) or out (negative). Ref
// is the bank's own reference, unique per account; Reference is what the payer wrote.
type BankLine struct {
	Ref       string
	ValueDate string
	Amount    int64
	Reference string
}

// Statement is one account's statement for one business day.
type Statement struct {
	Account, Date    string
	Opening, Closing int64
	Lines            []BankLine
}

// BankStatements reads the platform's accounts at one bank.
type BankStatements interface {
	// Accounts are the platform's accounts there (operating, ...), as in bank:{account}.
	Accounts() []string
	// Statement is a day's statement so far; a day that has not started is
	// apperr.FailedPrecondition.
	Statement(ctx context.Context, account, day string) (Statement, error)
}

// MYT is Malaysia time, for business dates.
var MYT = time.FixedZone("MYT", 8*60*60)

// Day is the business date of t.
func Day(t time.Time) string { return t.In(MYT).Format(time.DateOnly) }

// NextBusinessDay is the first business day after day (YYYY-MM-DD) that is not a weekend
// and not in holidays.
func NextBusinessDay(day string, holidays map[string]bool) string {
	return AddBusinessDays(day, 1, holidays)
}

// AddBusinessDays moves day forward by n business days.
func AddBusinessDays(day string, n int, holidays map[string]bool) string {
	d, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return day
	}
	for n > 0 {
		d = d.AddDate(0, 0, 1)
		if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday || holidays[d.Format(time.DateOnly)] {
			continue
		}
		n--
	}
	return d.Format(time.DateOnly)
}
