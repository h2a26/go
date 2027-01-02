// Package workflows runs payments' Temporal workflows (ADR-0008): AuthoriseWorkflow
// (auth-{trip_id}, TSD §5.2), CollectWorkflow (capture-{trip_id} for a fare,
// cancel-{trip_id} for a cancellation, TSD §5.3–5.4) and RefundWorkflow (refund-{id}, §5.9).
// The IDs of the first two reject duplicates, so a redelivered event never starts a second
// collection; PSP idempotency keys make a retried activity harmless. Workflows hold no
// I/O: activities call app.Service.
package workflows

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/services/payments/internal/app"
)

// TaskQueue is payments' Temporal task queue.
const TaskQueue = "payments"

// Workflow names.
const (
	AuthoriseName = "AuthoriseTrip"
	CollectName   = "CollectTrip"
	RefundName    = "RefundToMethod"
)

// While the authorisation is still running, a collection asks again on this schedule.
const (
	pendingPoll  = time.Second
	pendingLimit = 600
)

// AuthInput starts AuthoriseWorkflow.
type AuthInput struct {
	TripID      string
	Traceparent string
}

// CollectStep is one collection attempt.
type CollectStep struct {
	In      app.CollectInput
	Attempt int
}

var activityOptions = workflow.ActivityOptions{
	StartToCloseTimeout: 30 * time.Second,
	RetryPolicy: &temporal.RetryPolicy{InitialInterval: time.Second, BackoffCoefficient: 2, MaximumInterval: time.Minute,
		NonRetryableErrorTypes: []string{"INVALID"}},
}

// AuthoriseWorkflow places the hold.
func AuthoriseWorkflow(ctx workflow.Context, in AuthInput) error {
	ctx = workflow.WithActivityOptions(ctx, activityOptions)
	return workflow.ExecuteActivity(ctx, "Authorise", in).Get(ctx, nil)
}

// CollectWorkflow collects a fare or a cancellation on PAY-P-02: an attempt after each
// wait in the schedule; when the last attempt fails, the balance becomes UNPAID and the
// rider is blocked. Waiting for an authorisation still running does not use up an attempt.
func CollectWorkflow(ctx workflow.Context, in app.CollectInput) error {
	ctx = workflow.WithActivityOptions(ctx, activityOptions)
	schedule := in.Schedule
	if len(schedule) == 0 {
		schedule = []time.Duration{0}
	}
	for attempt, wait := range schedule {
		if wait > 0 {
			if err := workflow.Sleep(ctx, wait); err != nil {
				return err
			}
		}
		for polls := 0; ; polls++ {
			var res app.CollectResult
			if err := workflow.ExecuteActivity(ctx, "Collect", CollectStep{In: in, Attempt: attempt}).Get(ctx, &res); err != nil {
				return err
			}
			if res.Done {
				return nil
			}
			if !res.Pending {
				break // declined: wait for the next attempt
			}
			if polls >= pendingLimit {
				return temporal.NewApplicationError("the authorisation never finished", "AUTH_PENDING")
			}
			if err := workflow.Sleep(ctx, pendingPoll); err != nil {
				return err
			}
		}
	}
	return workflow.ExecuteActivity(ctx, "MarkUnpaid", in).Get(ctx, nil)
}

// RefundInput starts RefundWorkflow.
type RefundInput struct {
	RefundID    string
	Traceparent string
}

// RefundWorkflow pays an approved refund back to the original method. The activity is
// retried until the PSP answers (F22); its key refund:{id} keeps it to one refund.
func RefundWorkflow(ctx workflow.Context, in RefundInput) error {
	ctx = workflow.WithActivityOptions(ctx, activityOptions)
	return workflow.ExecuteActivity(ctx, "PayRefund", in).Get(ctx, nil)
}

// Activities are the workflows' side effects.
type Activities struct{ App *app.Service }

var tracer = otel.Tracer("github.com/h2a26/go/services/payments/internal/workflows")

// traced continues the event's trace in an activity.
func traced(ctx context.Context, traceparent, name string) (context.Context, func()) {
	ctx = otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier{"traceparent": traceparent})
	ctx, span := tracer.Start(ctx, "payments."+name)
	return ctx, func() { span.End() }
}

// nonRetryable stops Temporal retrying an error that cannot succeed.
func nonRetryable(err error) error {
	if err != nil && apperr.KindOf(err) == apperr.Invalid {
		return temporal.NewNonRetryableApplicationError(err.Error(), "INVALID", err)
	}
	return err
}

// Authorise is AuthoriseWorkflow's activity.
func (a *Activities) Authorise(ctx context.Context, in AuthInput) error {
	ctx, end := traced(ctx, in.Traceparent, "authorise")
	defer end()
	return nonRetryable(a.App.Authorise(ctx, in.TripID))
}

// Collect is one CollectWorkflow attempt.
func (a *Activities) Collect(ctx context.Context, step CollectStep) (app.CollectResult, error) {
	ctx, end := traced(ctx, step.In.Traceparent, "collect")
	defer end()
	res, err := a.App.Collect(ctx, step.In, step.Attempt)
	return res, nonRetryable(err)
}

// MarkUnpaid ends a collection that ran out of attempts.
func (a *Activities) MarkUnpaid(ctx context.Context, in app.CollectInput) error {
	ctx, end := traced(ctx, in.Traceparent, "mark-unpaid")
	defer end()
	return nonRetryable(a.App.MarkUnpaid(ctx, in))
}

// PayRefund is RefundWorkflow's activity.
func (a *Activities) PayRefund(ctx context.Context, in RefundInput) error {
	ctx, end := traced(ctx, in.Traceparent, "pay-refund")
	defer end()
	return nonRetryable(a.App.PayRefund(ctx, in.RefundID))
}

// Register puts the workflows and activities on a worker.
func Register(w worker.Registry, acts *Activities) {
	w.RegisterWorkflowWithOptions(AuthoriseWorkflow, workflow.RegisterOptions{Name: AuthoriseName})
	w.RegisterWorkflowWithOptions(CollectWorkflow, workflow.RegisterOptions{Name: CollectName})
	w.RegisterWorkflowWithOptions(RefundWorkflow, workflow.RegisterOptions{Name: RefundName})
	w.RegisterActivity(acts)
}

// Starter implements app.Workflows on a Temporal client.
type Starter struct{ C client.Client }

var (
	_ app.Workflows  = Starter{}
	_ app.RefundRuns = Starter{}
)

// once lets a workflow ID run a single time, whatever its outcome.
const once = enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE

func (s Starter) start(ctx context.Context, tripID, id, name string, reuse enumspb.WorkflowIdReusePolicy, arg any) error {
	_, err := s.C.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: id, TaskQueue: TaskQueue,
		WorkflowIDReusePolicy: reuse, WorkflowExecutionErrorWhenAlreadyStarted: true}, name, arg)
	var started *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &started) {
		return nil // a redelivered event: the workflow already exists
	}
	if err == nil {
		slog.InfoContext(ctx, "payment workflow started", "workflow", name, obs.TripID(tripID))
	}
	return err
}

// Authorise implements app.Workflows.
func (s Starter) Authorise(ctx context.Context, tripID string) error {
	return s.start(ctx, tripID, "auth-"+tripID, AuthoriseName, once, AuthInput{TripID: tripID, Traceparent: obs.Traceparent(ctx)})
}

// Collect implements app.Workflows.
func (s Starter) Collect(ctx context.Context, in app.CollectInput) error {
	prefix := "capture-"
	if in.Kind == app.CollectCancel {
		prefix = "cancel-"
	}
	return s.start(ctx, in.TripID, prefix+in.TripID, CollectName, once, in)
}

// Refund implements app.RefundRuns. A refund the PSP declined can be approved again, so a
// closed run may be followed by another; PayRefund pays only an APPROVED refund.
func (s Starter) Refund(ctx context.Context, refundID string) error {
	return s.start(ctx, "", "refund-"+refundID, RefundName, enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE, RefundInput{RefundID: refundID, Traceparent: obs.Traceparent(ctx)})
}

// QuietLogger is the SDK's logger: only warnings and errors, so the worker's routine
// messages (which name workflow IDs without a trace) stay out of the service log.
func QuietLogger() *slog.Logger { return slog.New(minLevel{slog.Default().Handler(), slog.LevelWarn}) }

type minLevel struct {
	slog.Handler
	min slog.Level
}

func (h minLevel) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= h.min && h.Handler.Enabled(ctx, l)
}

func (h minLevel) WithAttrs(as []slog.Attr) slog.Handler {
	return minLevel{h.Handler.WithAttrs(as), h.min}
}

func (h minLevel) WithGroup(n string) slog.Handler { return minLevel{h.Handler.WithGroup(n), h.min} }
