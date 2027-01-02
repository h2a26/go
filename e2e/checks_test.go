//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	opsv1 "github.com/h2a26/go/gen/rh/ops/v1"
)

// auditRecorded reads ops.audit.v1 from the test's start and wants an INTENT and a RESULT for
// every ops write, the RESULT with outcome OK.
func (r *run) auditRecorded(t *testing.T) {
	brokers := strings.Split(st.env["KAFKA_BROKERS"], ",")
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics("ops.audit.v1"),
		kgo.ConsumeResetOffset(kgo.NewOffset().AfterMilli(r.start.Add(-time.Second).UnixMilli())))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	want := map[string]bool{}
	for _, id := range r.audits {
		want[id+"/INTENT"], want[id+"/RESULT"] = true, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for len(want) > 0 && ctx.Err() == nil {
		fs := cl.PollFetches(ctx)
		fs.EachRecord(func(rec *kgo.Record) {
			var a opsv1.AuditRecorded
			if proto.Unmarshal(rec.Value, &a) != nil || !want[a.GetAuditId()+"/"+a.GetPhase()] {
				return
			}
			if a.GetPhase() == "RESULT" && a.GetOutcome() != "OK" {
				t.Errorf("audit %s %s: outcome %s", a.GetAuditId(), a.GetAction(), a.GetOutcome())
			}
			// The request ID is the Idempotency-Key, which a read does not have.
			read := a.GetAction() == "document.view_photos"
			if a.GetStaffId() == "" || a.GetTraceId() == "" || (a.GetRequestId() == "" && !read) {
				t.Errorf("audit %s %s lacks staff, trace or request: %v", a.GetAuditId(), a.GetPhase(), &a)
			}
			delete(want, a.GetAuditId()+"/"+a.GetPhase())
		})
	}
	if len(want) > 0 {
		t.Fatalf("%d of %d audit records missing: %v", len(want), 2*len(r.audits), keys(want))
	}
}

// booking-path services that must appear in the booking's trace (ADR-0014 D8).
var tracePath = []string{"rider-bff", "trip", "dispatch", "push-router", "device-gateway", "driver-bff"}

// oneTrace fetches the booking trace from Tempo (through Grafana) and wants spans from every
// booking-path service, the outbox relay among trip's.
func (r *run) oneTrace(t *testing.T) {
	base := os.Getenv("E2E_TEMPO_URL")
	if base == "" {
		base = "http://localhost:3000/api/datasources/proxy/uid/tempo"
	}
	var missing []string
	err := eventually(context.Background(), 45*time.Second, func() error {
		req, _ := http.NewRequest(http.MethodGet, base+"/api/traces/"+r.bookingTrace, nil)
		req.SetBasicAuth("admin", "admin")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("tempo: %s", res.Status)
		}
		var tr struct {
			Batches []struct {
				Resource struct {
					Attributes []struct {
						Key   string `json:"key"`
						Value struct {
							S string `json:"stringValue"`
						} `json:"value"`
					} `json:"attributes"`
				} `json:"resource"`
				ScopeSpans []struct {
					Scope struct {
						Name string `json:"name"`
					} `json:"scope"`
					Spans []json.RawMessage `json:"spans"`
				} `json:"scopeSpans"`
			} `json:"batches"`
		}
		if err := json.NewDecoder(res.Body).Decode(&tr); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, b := range tr.Batches {
			svc := ""
			for _, a := range b.Resource.Attributes {
				if a.Key == "service.name" {
					svc = a.Value.S
				}
			}
			seen[svc] = true
			for _, ss := range b.ScopeSpans {
				if svc == "trip" && strings.HasSuffix(ss.Scope.Name, "/internal/outbox") && len(ss.Spans) > 0 {
					seen["trip outbox relay"] = true
				}
			}
		}
		missing = missing[:0]
		for _, s := range append(slices.Clone(tracePath), "trip outbox relay") {
			if !seen[s] {
				missing = append(missing, s)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("trace %s has no spans from %v yet", r.bookingTrace, missing)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

var traceIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// logsClean reads every service's log and wants: no ERROR lines; neither phone number nor any
// coordinate or place name of the ride; a trace_id on every line that names the trip, and the booking's on
// those written between booking and acceptance; and lines in the booking's trace from every
// booking-path service (ADR-0014 D8).
func (r *run) logsClean(t *testing.T) {
	if st.logs == "" {
		t.Skip("E2E_EXTERNAL without E2E_LOGS: no logs to check")
	}
	var pii []string
	for _, p := range [][2]float64{r.pickup, r.dropoff, r.dropoff2} {
		for _, v := range p {
			// Five decimals (about 1 m), which no 3-decimal duration matches, and the E7 integer.
			pii = append(pii, strconv.FormatFloat(v, 'f', 5, 64), strconv.Itoa(int(v*1e7)))
		}
	}
	pii = append(pii, strings.TrimPrefix(r.driverPhone, "+"), strings.TrimPrefix(r.riderPhone, "+"),
		appealWords, "binti Ali", "signature=")
	pii = append(pii, r.names...)
	inTrace := map[string]bool{}
	matched := 0.0 // the ride's match confidence
	for _, sv := range append(slices.Clone(services), service{name: "devidp"}) {
		f, err := os.Open(filepath.Join(st.logs, sv.name+".log"))
		if err != nil {
			t.Errorf("%s: %v", sv.name, err)
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for n := 1; sc.Scan(); n++ {
			line := sc.Text()
			var l struct {
				TS      time.Time `json:"ts"`
				Level   string    `json:"level"`
				Msg     string    `json:"msg"`
				TraceID string    `json:"trace_id"`
			}
			if json.Unmarshal([]byte(line), &l) != nil {
				t.Errorf("%s:%d is not JSON: %.200s", sv.name, n, line)
				continue
			}
			if l.Level == "ERROR" {
				t.Errorf("%s:%d ERROR: %.300s", sv.name, n, line)
			}
			for _, s := range pii {
				if strings.Contains(line, s) {
					t.Errorf("%s:%d carries the ride's phone, position or place (%s): %.300s", sv.name, n, s, line)
				}
			}
			if l.TraceID == r.bookingTrace {
				inTrace[sv.name] = true
			}
			if !strings.Contains(line, r.tripID) {
				continue
			}
			if sv.name == "trip" && l.Msg == "trace matched" {
				var m struct{ Confidence float64 }
				_ = json.Unmarshal([]byte(line), &m)
				matched = m.Confidence
			}
			if !traceIDRe.MatchString(l.TraceID) {
				t.Errorf("%s:%d mentions the trip without a trace_id: %.300s", sv.name, n, line)
				continue
			}
			if !l.TS.Before(r.booked) && !l.TS.After(r.accepted) {
				if l.TraceID != r.bookingTrace {
					t.Errorf("%s:%d is about the booking but in trace %s, not %s: %.300s", sv.name, n, l.TraceID, r.bookingTrace, line)
				}
			}
		}
		_ = f.Close()
	}
	// pricing bills the matched distance from PRC-P-17 (0.7) up.
	if matched < 0.7 {
		t.Errorf("the ride's trace matched with confidence %.2f: its fare is not from the map-matched distance", matched)
	}
	for _, s := range tracePath {
		if !inTrace[s] {
			t.Errorf("%s logged nothing about the booking with its trace_id", s)
		}
	}
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
