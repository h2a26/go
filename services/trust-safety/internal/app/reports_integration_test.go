package app_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/trust-safety/internal/app"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
	"github.com/h2a26/go/services/trust-safety/internal/store"
)

// ended is a trip that ended ago.
func (e *env) ended(ago time.Duration) (trip, rider, driver string) {
	trip, rider, driver = e.trip("COMPLETED")
	t := e.trips.m[trip]
	t.Ended = e.clk.Now().Add(-ago)
	e.trips.m[trip] = t
	return
}

func openFlags(t *testing.T, e *env, driverID string) int {
	t.Helper()
	fs, err := store.OpenFlags(context.Background(), e.pool, domain.SubjectDriver, driverID, domain.ActionSuspendDriver)
	if err != nil {
		t.Fatal(err)
	}
	return len(fs)
}

// SAF-FR-07, SAF-BR-14: reports after the trip, by its rider or driver, within SAF-P-09; one
// case per person; a more serious later report raises it; a rider's P2 holds the driver.
func TestReports(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	trip, rider, driver := e.ended(time.Hour)

	if _, err := e.svc.ReportIssue(ctx, trip, rider, "RUDE", "x"); apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("unknown category: %v", err)
	}
	if _, err := e.svc.ReportIssue(ctx, trip, uuid.NewString(), "OTHER", "x"); apperr.ReasonOf(err) != domain.ReasonTripNotFound {
		t.Fatalf("a stranger reported: %v", err)
	}
	live, lr, _ := e.trip("ON_TRIP")
	if _, err := e.svc.ReportIssue(ctx, live, lr, "OTHER", "x"); apperr.ReasonOf(err) != domain.ReasonReportTooEarly {
		t.Fatalf("a live trip: %v", err)
	}
	old, or, _ := e.ended(31 * 24 * time.Hour)
	if _, err := e.svc.ReportIssue(ctx, old, or, "OTHER", "x"); apperr.ReasonOf(err) != domain.ReasonReportClosed {
		t.Fatalf("after SAF-P-09: %v", err)
	}

	c, err := e.svc.ReportIssue(ctx, trip, rider, "DANGEROUS_DRIVING", "ran two red lights")
	if err != nil || c.Kind != domain.KindSafetyReport || c.Priority != 3 || openFlags(t, e, driver) != 0 {
		t.Fatalf("P3 report: %+v %v", c, err)
	}
	if len(e.pages.got) != 0 {
		t.Fatalf("a P3 paged: %v", e.pages.got)
	}
	again, err := e.svc.ReportIssue(ctx, trip, rider, "SEXUAL_MISCONDUCT", "more happened")
	if err != nil || again.ID != c.ID {
		t.Fatalf("second report: %+v %v", again, err)
	}
	if got := caseOf(t, e, c.ID); got.Priority != 2 || !got.AckBy.Before(c.AckBy) {
		t.Fatalf("not raised to P2: %+v", got)
	}
	if openFlags(t, e, driver) != 1 || timeline(t, e, c.ID, "REPORT_TEXT") != 2 || len(e.pages.got) != 1 {
		t.Fatalf("hold %d, texts %d, pages %v", openFlags(t, e, driver), timeline(t, e, c.ID, "REPORT_TEXT"), e.pages.got)
	}
	if _, err := e.svc.ReportIssue(ctx, trip, rider, "OTHER", "and one more thing"); err != nil {
		t.Fatal(err)
	}
	if got := caseOf(t, e, c.ID); got.Priority != 2 || openFlags(t, e, driver) != 1 {
		t.Fatalf("a lesser report changed the case: %+v", got)
	}

	// SAF-BR-21: a category is enough, on a first report and on a later one.
	quiet, qr, _ := e.ended(time.Hour)
	q, err := e.svc.ReportIssue(ctx, quiet, qr, "HARASSMENT", " ")
	if err != nil || timeline(t, e, q.ID, "OPENED") != 1 || timeline(t, e, q.ID, "REPORT_TEXT") != 0 {
		t.Fatalf("a report without words: %+v %v", q, err)
	}
	if _, err := e.svc.ReportIssue(ctx, quiet, qr, "OTHER", ""); err != nil || timeline(t, e, q.ID, "REPORT_TEXT") != 1 {
		t.Fatalf("a second report without words: %v", err)
	}

	// The driver's report about the rider is a case of its own and holds no one.
	d, err := e.svc.ReportIssue(ctx, trip, driver, "PHYSICAL_ASSAULT", "the rider hit me")
	if err != nil || d.ID == c.ID || d.Priority != 2 || openFlags(t, e, driver) != 1 {
		t.Fatalf("driver's report: %+v %v", d, err)
	}
	if n := count(t, e.pool, "rh.safety.v1.RiskFlagged"); n != 1 {
		t.Fatalf("%d risk flags", n)
	}
}

// SAF-FR-09, SAF-BR-15: one lost-item case per trip; it closes RETURNED or NOT_RETURNED; the
// driver's third NOT_RETURNED in SAF-P-10 opens one review.
func TestLostItems(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	agent := staff("agent-1", domain.RoleAgent)
	driver := ""
	var cases []string
	for i := range 4 {
		trip, rider, d := e.ended(time.Hour)
		if driver == "" {
			driver = d
		}
		tr := e.trips.m[trip]
		tr.DriverID = driver
		e.trips.m[trip] = tr
		if _, err := e.svc.ReportLostItem(ctx, trip, driver, "phone"); apperr.ReasonOf(err) != domain.ReasonTripNotFound {
			t.Fatalf("the driver reported a lost item: %v", err)
		}
		c, err := e.svc.ReportLostItem(ctx, trip, rider, "black phone")
		if err != nil || c.Kind != domain.KindLostItem || c.Priority != 4 {
			t.Fatalf("lost item %d: %+v %v", i, c, err)
		}
		if again, _ := e.svc.ReportLostItem(ctx, trip, rider, "in a blue case"); again.ID != c.ID {
			t.Fatal("a second report opened another case")
		}
		cases = append(cases, c.ID)
	}
	if _, err := e.svc.Resolve(agent, cases[0], "NO_ISSUE", false); apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("closed without RETURNED/NOT_RETURNED: %v", err)
	}
	reviews := func() int {
		var n int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM cases WHERE kind = 'QUALITY_REVIEW' AND subject_driver_id = $1`,
			driver).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i, code := range []string{"NOT_RETURNED", "RETURNED", "NOT_RETURNED"} {
		if _, err := e.svc.Resolve(agent, cases[i], code, false); err != nil {
			t.Fatal(err)
		}
	}
	if reviews() != 0 {
		t.Fatal("a review after two")
	}
	if _, err := e.svc.Resolve(agent, cases[3], "NOT_RETURNED", false); err != nil {
		t.Fatal(err)
	}
	if reviews() != 1 {
		t.Fatalf("%d reviews after the third", reviews())
	}
}

type cache struct {
	mu sync.Mutex
	m  map[string][]string
}

func (c *cache) Get(_ context.Context, r string) ([]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ids, ok := c.m[r]
	return ids, ok
}
func (c *cache) Set(_ context.Context, r string, ids []string) {
	c.mu.Lock()
	c.m[r] = ids
	c.mu.Unlock()
}
func (c *cache) Drop(_ context.Context, r string) { c.mu.Lock(); delete(c.m, r); c.mu.Unlock() }

var _ app.BlockCache = (*cache)(nil)

// SAF-FR-08, DSP-BR-06: the rider blocks the trip's driver; a safety agent blocks a case's
// pair; GetBlocks reads through the cache, which a new block drops.
func TestBlocks(t *testing.T) {
	e := setup(t)
	c := &cache{m: map[string][]string{}}
	e.svc.Blocks = c
	ctx := context.Background()
	trip, rider, driver := e.ended(time.Hour)
	if ids, err := e.svc.GetBlocks(ctx, rider); err != nil || len(ids) != 0 {
		t.Fatalf("blocks %v %v", ids, err)
	}
	if _, ok := c.m[rider]; !ok {
		t.Fatal("an empty list was not cached")
	}
	if err := e.svc.BlockDriver(ctx, trip, driver); apperr.ReasonOf(err) != domain.ReasonTripNotFound {
		t.Fatalf("the driver blocked through the rider's route: %v", err)
	}
	for range 2 {
		if err := e.svc.BlockDriver(ctx, trip, rider); err != nil {
			t.Fatal(err)
		}
	}
	if ids, _ := e.svc.GetBlocks(ctx, rider); len(ids) != 1 || ids[0] != driver {
		t.Fatalf("blocks %v", ids)
	}

	trip2, rider2, driver2 := e.ended(time.Hour)
	r, err := e.svc.ReportIssue(ctx, trip2, rider2, "HARASSMENT", "abusive")
	if err != nil {
		t.Fatal(err)
	}
	e.svc.GetBlocks(ctx, rider2) //nolint:errcheck // primes the cache
	if _, err := e.svc.TakeAction(staff("agent-1", domain.RoleAgent), r.ID, domain.ActionBlockPair, "harassment confirmed"); err != nil {
		t.Fatal(err)
	}
	if ids, _ := e.svc.GetBlocks(ctx, rider2); len(ids) != 1 || ids[0] != driver2 || openFlags(t, e, driver2) != 0 {
		t.Fatalf("safety block: %v", ids)
	}
}

// SAF-BR-11/12: only a safety lead logs and discloses; a request naming a case shows in its
// timeline; disclosure is recorded once.
func TestDataRequests(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lead, agent := staff("lead-1", domain.RoleLead), staff("agent-1", domain.RoleAgent)
	trip, rider, _ := e.ended(time.Hour)
	c, err := e.svc.ReportIssue(ctx, trip, rider, "OTHER", "x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.RecordDataRequest(agent, "PDRM", "IP-1", "trace", c.ID, ""); apperr.ReasonOf(err) != domain.ReasonLeadOnly {
		t.Fatalf("an agent logged a request: %v", err)
	}
	d, err := e.svc.RecordDataRequest(lead, "PDRM Dang Wangi", "RPT/123/2026", "trip trace and timeline", c.ID, "")
	if err != nil || d.ApprovedBy != "lead-1" {
		t.Fatalf("request: %+v %v", d, err)
	}
	first, err := e.svc.MarkDisclosed(lead, d.ID)
	if err != nil || first.Disclosed == nil {
		t.Fatalf("disclosed: %+v %v", first, err)
	}
	e.clk.Advance(time.Hour)
	if again, _ := e.svc.MarkDisclosed(lead, d.ID); !again.Disclosed.Equal(*first.Disclosed) {
		t.Fatal("disclosure time changed")
	}
	if timeline(t, e, c.ID, "DATA_REQUEST") != 1 || timeline(t, e, c.ID, "DATA_DISCLOSED") != 1 {
		t.Fatal("not in the case timeline")
	}
	if _, err := e.svc.DataRequests(agent); apperr.ReasonOf(err) != domain.ReasonLeadOnly {
		t.Fatalf("an agent read the log: %v", err)
	}
	if ds, err := e.svc.DataRequests(lead); err != nil || len(ds) != 1 {
		t.Fatalf("log %+v %v", ds, err)
	}
}
