package geostore

import (
	"context"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/valkey-io/valkey-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/h2a26/go/internal/obs"
)

// Group is the reconcile queue's consumer group.
const Group = "loc-reco"

// RecoMaxLen trims the stream; an entry is a driver ID, so this is a few MB at most.
const RecoMaxLen = 100_000

// Enqueue implements app.ReconcileQueue. The entry carries the caller's trace context,
// so the reconciliation shows up in the trace of the ping or event that asked for it.
func (s Store) Enqueue(ctx context.Context, driverID, cause string) error {
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	fv := s.Client.B().Xadd().Key(s.stream()).Maxlen().Almost().Threshold(strconv.Itoa(RecoMaxLen)).Id("*").
		FieldValue().FieldValue("driver_id", driverID).FieldValue("cause", cause)
	for k, v := range carrier {
		fv = fv.FieldValue(k, v)
	}
	return s.Client.Do(ctx, fv.Build()).Error()
}

// RecoWorker consumes the reconcile queue in group loc-reco (TSD §5.5). Every ingest pod
// runs one; an entry whose handler fails stays pending and is claimed again after
// ClaimIdle, by whichever pod gets to it.
type RecoWorker struct {
	Store     Store
	Handle    func(ctx context.Context, driverID string) error
	Consumer  string        // default: host name
	ClaimIdle time.Duration // default 30 s
	Batch     int64         // default 50
}

type entry struct {
	id      string
	driver  string
	cause   string
	carrier propagation.MapCarrier
}

// Run consumes until ctx ends.
func (w *RecoWorker) Run(ctx context.Context) error {
	if w.Consumer == "" {
		w.Consumer, _ = os.Hostname()
	}
	if w.ClaimIdle <= 0 {
		w.ClaimIdle = 30 * time.Second
	}
	if w.Batch <= 0 {
		w.Batch = 50
	}
	cl, stream := w.Store.Client, w.Store.stream()
	if err := cl.Do(ctx, cl.B().XgroupCreate().Key(stream).Group(Group).Id("0").Mkstream().Build()).Error(); err != nil &&
		!strings.Contains(err.Error(), "BUSYGROUP") {
		return err
	}
	claimFrom, lastClaim := "0-0", time.Time{}
	for ctx.Err() == nil {
		var batch []entry
		var err error
		if time.Since(lastClaim) > w.ClaimIdle/2 {
			batch, claimFrom, err = w.claim(ctx, claimFrom)
			if claimFrom == "0-0" {
				lastClaim = time.Now() // scanned the whole pending list
			}
		}
		if err == nil && len(batch) == 0 {
			batch, err = w.read(ctx)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil //nolint:nilerr // shutting down: the read failed because ctx ended
			}
			slog.WarnContext(ctx, "reconcile queue read failed", obs.Err(err))
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
			continue
		}
		w.handle(ctx, batch)
	}
	return nil
}

func (w *RecoWorker) read(ctx context.Context) ([]entry, error) {
	cl := w.Store.Client
	res, err := cl.Do(ctx, cl.B().Xreadgroup().Group(Group, w.Consumer).Count(w.Batch).Block(2000).
		Streams().Key(w.Store.stream()).Id(">").Build()).AsXRead()
	if valkey.IsValkeyNil(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return entries(res[w.Store.stream()]), nil
}

func (w *RecoWorker) claim(ctx context.Context, from string) ([]entry, string, error) {
	cl := w.Store.Client
	vals, err := cl.Do(ctx, cl.B().Xautoclaim().Key(w.Store.stream()).Group(Group).Consumer(w.Consumer).
		MinIdleTime(strconv.FormatInt(w.ClaimIdle.Milliseconds(), 10)).Start(from).Count(w.Batch).Build()).ToArray()
	if err != nil {
		return nil, from, err
	}
	if len(vals) < 2 {
		return nil, "0-0", nil
	}
	next, _ := vals[0].ToString()
	msgs, err := vals[1].AsXRange()
	if err != nil {
		return nil, from, err
	}
	return entries(msgs), next, nil
}

func entries(ms []valkey.XRangeEntry) []entry {
	out := make([]entry, 0, len(ms))
	for _, m := range ms {
		e := entry{id: m.ID, driver: m.FieldValues["driver_id"], cause: m.FieldValues["cause"], carrier: propagation.MapCarrier{}}
		for k, v := range m.FieldValues {
			if k != "driver_id" && k != "cause" {
				e.carrier[k] = v
			}
		}
		out = append(out, e)
	}
	return out
}

// handle reconciles each driver once per batch and acks every entry for it on success.
func (w *RecoWorker) handle(ctx context.Context, batch []entry) {
	byDriver := map[string][]entry{}
	var order []string
	for _, e := range batch {
		if _, ok := byDriver[e.driver]; !ok {
			order = append(order, e.driver)
		}
		byDriver[e.driver] = append(byDriver[e.driver], e)
	}
	tracer := otel.Tracer("github.com/h2a26/go/services/location")
	cl := w.Store.Client
	for _, d := range order {
		es := byDriver[d]
		ids := make([]string, len(es))
		for i, e := range es {
			ids[i] = e.id
		}
		if d == "" {
			_ = cl.Do(ctx, cl.B().Xack().Key(w.Store.stream()).Group(Group).Id(ids...).Build()).Error()
			continue
		}
		pctx := otel.GetTextMapPropagator().Extract(ctx, es[0].carrier)
		pctx, span := tracer.Start(pctx, "reconcile driver", trace.WithSpanKind(trace.SpanKindConsumer),
			trace.WithAttributes(attribute.String("cause", es[0].cause), attribute.Int("entries", len(es))))
		err := w.Handle(pctx, d)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			slog.WarnContext(pctx, "reconcile failed; will retry", obs.DriverID(d), "cause", es[0].cause, obs.Err(err))
		} else if err := cl.Do(pctx, cl.B().Xack().Key(w.Store.stream()).Group(Group).Id(ids...).Build()).Error(); err != nil {
			slog.WarnContext(pctx, "reconcile ack failed", obs.DriverID(d), obs.Err(err))
		}
		span.End()
	}
}
