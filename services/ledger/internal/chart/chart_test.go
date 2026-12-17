package chart

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/ledger/internal/postings"
)

func TestDefaultIsValid(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRefuses(t *testing.T) {
	without := func(key string) Chart {
		c := Default()
		for i, e := range c.Entries {
			if e.Key == key {
				c.Entries = append(c.Entries[:i], c.Entries[i+1:]...)
			}
		}
		return c
	}
	with := func(e Entry) Chart {
		c := Default()
		c.Entries = append(c.Entries, e)
		return c
	}
	reclassed := Default()
	for i := range reclassed.Entries {
		if reclassed.Entries[i].Key == postings.RevenueCommission {
			reclassed.Entries[i].Class = postings.Liability
		}
	}
	for name, c := range map[string]Chart{
		"a family the code posts to":   without("driver_payable:*"),
		"an account the code posts to": without(postings.RevenueCommission),
		"a single the code posts to":   without(postings.Suspense),
		"reclassified":                 reclassed,
		"duplicate":                    with(Entry{Key: postings.ExpensePromo, Name: "x", Class: postings.Expense, ReportLine: "x"}),
		"unknown family":               with(Entry{Key: "widgets:*", Name: "x", Class: postings.Asset, ReportLine: "x"}),
		"one account of a family":      with(Entry{Key: "bank:operating", Name: "x", Class: postings.Asset, ReportLine: "x"}),
		"expense booked as revenue":    with(Entry{Key: "expense:office", Name: "x", Class: postings.Revenue, ReportLine: "x"}),
		"no report line":               with(Entry{Key: "expense:office", Name: "x", Class: postings.Expense}),
		"bad class":                    with(Entry{Key: "expense:office", Name: "x", Class: "COST", ReportLine: "x"}),
		"malformed platform account":   with(Entry{Key: "expense:Office Supplies", Name: "x", Class: postings.Expense, ReportLine: "x"}),
	} {
		if c.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	added := with(Entry{Key: "expense:office", Name: "Office costs", Class: postings.Expense, ReportLine: "Overheads", GLCode: "6100"})
	if err := added.Validate(); err != nil {
		t.Fatalf("Finance adding an expense account: %v", err)
	}
}

func TestAllow(t *testing.T) {
	c := Default()
	for code, ok := range map[string]bool{
		postings.DriverPayable(uuid.NewString()): true,
		postings.Bank("operating"):               true,
		postings.RevenueCommission:               true,
		"expense:office":                         false, // not in the chart until Finance adds it
		"widget:x":                               false,
	} {
		err := c.Allow(code)
		if (err == nil) != ok {
			t.Errorf("%s: %v", code, err)
		}
		if err != nil && apperr.ReasonOf(err) != postings.ReasonUnknownAccount {
			t.Errorf("%s: reason %q", code, apperr.ReasonOf(err))
		}
	}
	e, ok := c.Lookup(postings.DriverPayable(uuid.NewString()))
	if !ok || e.Key != "driver_payable:*" || !strings.Contains(e.ReportLine, "drivers") {
		t.Fatalf("%+v %v", e, ok)
	}
}
