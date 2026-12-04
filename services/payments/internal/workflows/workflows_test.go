package workflows

import (
	"context"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/h2a26/go/services/payments/internal/app"
)

// collectScript answers Collect attempts in order, then MarkUnpaid.
type collectScript struct {
	answers []app.CollectResult
	calls   int
	unpaid  bool
	at      []time.Duration // workflow time of each Collect, from the start
}

func run(t *testing.T, s *collectScript, schedule []time.Duration) error {
	t.Helper()
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	start := env.Now()
	env.RegisterWorkflowWithOptions(CollectWorkflow, workflowOpts(CollectName))
	env.RegisterActivityWithOptions(func(ctx context.Context, step CollectStep) (app.CollectResult, error) {
		s.at = append(s.at, env.Now().Sub(start))
		r := s.answers[min(s.calls, len(s.answers)-1)]
		s.calls++
		return r, nil
	}, activity.RegisterOptions{Name: "Collect"})
	env.RegisterActivityWithOptions(func(ctx context.Context, in app.CollectInput) error {
		s.unpaid = true
		return nil
	}, activity.RegisterOptions{Name: "MarkUnpaid"})
	env.ExecuteWorkflow(CollectName, app.CollectInput{TripID: "t1", Kind: app.CollectTrip, Amount: 1860, Schedule: schedule})
	if !env.IsWorkflowCompleted() {
		t.Fatal("workflow did not complete")
	}
	return env.GetWorkflowError()
}

var payP02 = []time.Duration{0, time.Hour, 24 * time.Hour, 72 * time.Hour}

func TestCollectSucceedsFirstTime(t *testing.T) {
	s := &collectScript{answers: []app.CollectResult{{Done: true}}}
	if err := run(t, s, payP02); err != nil || s.calls != 1 || s.unpaid {
		t.Fatalf("%v calls %d unpaid %v", err, s.calls, s.unpaid)
	}
}

// PAY-FR-04: retries on PAY-P-02 (now, +1 h, +24 h, +72 h), then UNPAID.
func TestCollectRetriesOnTheScheduleThenMarksUnpaid(t *testing.T) {
	s := &collectScript{answers: []app.CollectResult{{Code: "INSUFFICIENT_FUNDS"}}}
	if err := run(t, s, payP02); err != nil || s.calls != 4 || !s.unpaid {
		t.Fatalf("%v calls %d unpaid %v", err, s.calls, s.unpaid)
	}
	want := []time.Duration{0, time.Hour, 25 * time.Hour, 97 * time.Hour}
	for i, at := range s.at {
		if at < want[i] || at > want[i]+time.Minute {
			t.Fatalf("attempt %d at %s, want %s", i, at, want[i])
		}
	}
}

// Waiting for the authorisation does not use up an attempt.
func TestCollectWaitsForTheAuthorisation(t *testing.T) {
	s := &collectScript{answers: []app.CollectResult{{Pending: true}, {Pending: true}, {Code: "X"}, {Done: true}}}
	if err := run(t, s, []time.Duration{0, time.Second}); err != nil || s.calls != 4 || s.unpaid {
		t.Fatalf("%v calls %d unpaid %v", err, s.calls, s.unpaid)
	}
}

func workflowOpts(name string) workflow.RegisterOptions { return workflow.RegisterOptions{Name: name} }
