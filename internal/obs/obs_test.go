package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func lines(t *testing.T, b *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not JSON: %s", l)
		}
		out = append(out, m)
	}
	return out
}

func newTest(t *testing.T, level slog.Level) (*Telemetry, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	tel, err := setup(context.Background(), Config{Service: "trip", Version: "1.2.3", Env: "test", Level: level, SampleRatio: 1}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tel.Shutdown(context.Background()) })
	return tel, &buf
}

// OBS-5: every line written inside a span carries its trace and span IDs, plus the schema.
func TestLinesCarryTraceAndSchema(t *testing.T) {
	_, buf := newTest(t, slog.LevelInfo)
	ctx, span := otel.Tracer("test").Start(context.Background(), "CreateTrip")
	slog.InfoContext(ctx, "trip created", TripID("t-1"), RiderID("r-9"), Duration("duration_ms", 1500*time.Microsecond))
	span.End()
	slog.Info("started") // outside a span: allowed at start-up, no trace fields

	ls := lines(t, buf)
	if len(ls) != 2 {
		t.Fatalf("%d lines", len(ls))
	}
	l := ls[0]
	sc := span.SpanContext()
	for k, want := range map[string]any{"msg": "trip created", "level": "INFO", "service": "trip", "version": "1.2.3", "env": "test",
		"trace_id": sc.TraceID().String(), "span_id": sc.SpanID().String(), "trip_id": "t-1", "rider_id": "r-9", "duration_ms": 1.5} {
		if l[k] != want {
			t.Errorf("%s = %v, want %v", k, l[k], want)
		}
	}
	if _, err := time.Parse("2006-01-02T15:04:05.000Z07:00", l["ts"].(string)); err != nil || !strings.HasSuffix(l["ts"].(string), "Z") {
		t.Errorf("ts %v is not UTC RFC 3339 with milliseconds", l["ts"])
	}
	if _, ok := ls[1]["trace_id"]; ok {
		t.Error("trace_id on a line outside any span")
	}
}

// A trace started by the app continues: the server's lines carry the app's trace ID.
func TestIncomingTraceparentIsContinued(t *testing.T) {
	_, buf := newTest(t, slog.LevelInfo)
	carrier := propagation.HeaderCarrier{}
	carrier.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	ctx := otel.GetTextMapPropagator().Extract(context.Background(), carrier)
	ctx, span := otel.Tracer("test").Start(ctx, "POST /v1/trips")
	slog.InfoContext(ctx, "request done")
	span.End()
	if got := lines(t, buf)[0]["trace_id"]; got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("trace_id %v", got)
	}
	if !strings.HasPrefix(TraceResponse(ctx), "00-4bf92f3577b34da6a3ce929d0e0e4736-") || TraceID(ctx) != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatal(TraceResponse(ctx))
	}
}

// OBS-8: personal data never reaches a log line, whatever the developer passed.
func TestPersonalDataIsRedacted(t *testing.T) {
	_, buf := newTest(t, slog.LevelDebug)
	slog.Info("otp sent", "phone", "+60123456789", "rider_phone", "0123456789", "otp", "123456", "email", "a@b.my",
		"lat", 3.139, slog.Group("rider", "full_name", "Siti"), "service_name", "trip", "driver_id", "d-1")
	slog.Debug("pickup", CoarseLocation(3.139012, 101.686855))
	ls := lines(t, buf)
	l := ls[0]
	for _, k := range []string{"phone", "rider_phone", "otp", "email", "lat"} {
		if l[k] != redacted {
			t.Errorf("%s = %v", k, l[k])
		}
	}
	if l["rider"].(map[string]any)["full_name"] != redacted {
		t.Errorf("grouped name leaked: %v", l["rider"])
	}
	if l["service_name"] != "trip" || l["driver_id"] != "d-1" {
		t.Errorf("allowed fields redacted: %v", l)
	}
	loc := ls[1]["loc"].(map[string]any)
	if loc["lat3"] != 3.139 || loc["lng3"] != 101.687 {
		t.Errorf("coarse location %v", loc)
	}
}

func TestErrorsAndLevels(t *testing.T) {
	tel, buf := newTest(t, slog.LevelInfo)
	slog.Debug("hidden")
	err := fmt.Errorf("assign driver: %w", errors.New("FAILED_PRECONDITION"))
	slog.Error("accept failed", Err(err))
	tel.RaiseLevel(slog.LevelDebug, 20*time.Millisecond)
	tel.RaiseLevel(slog.LevelDebug, 50*time.Millisecond) // raised again: still back to the configured level
	slog.Debug("visible")
	time.Sleep(120 * time.Millisecond)
	slog.Debug("hidden again")
	ls := lines(t, buf)
	if len(ls) != 2 || ls[0]["error"] != "assign driver: FAILED_PRECONDITION" || ls[1]["msg"] != "visible" {
		t.Fatalf("%v", ls)
	}
}

func TestLevelHandler(t *testing.T) {
	tel, _ := newTest(t, slog.LevelInfo)
	for query, want := range map[string]int{"level=debug&for=1m": 204, "level=loud&for=1m": 400, "level=debug": 400} {
		w := httptest.NewRecorder()
		LevelHandler(w, httptest.NewRequest(http.MethodPut, "/loglevel?"+query, nil))
		if w.Code != want {
			t.Errorf("%s: %d, want %d", query, w.Code, want)
		}
	}
	if tel.Level.Level() != slog.LevelDebug {
		t.Fatal("not raised")
	}
}

func TestConfigFromEnv(t *testing.T) {
	t.Setenv("ENV", "local")
	t.Setenv("LOG_LEVEL", "debug")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://localhost:4317")
	t.Setenv("OTEL_LOGS_EXPORTER", "otlp")
	c := ConfigFromEnv("dispatch", "dev")
	if c.Service != "dispatch" || c.Level != slog.LevelDebug || !c.LogsOTLP || c.OTLPEndpoint == "" || c.SampleRatio != 1 {
		t.Fatalf("%+v", c)
	}
	if ep, insecure, err := grpcEndpoint(c.OTLPEndpoint); err != nil || ep != "localhost:4317" || !insecure {
		t.Fatal(ep, insecure, err)
	}
	if _, _, err := grpcEndpoint("localhost:4317"); err == nil {
		t.Fatal("an endpoint without a scheme must be rejected")
	}
}

// With an OTLP endpoint, Setup builds the exporters (they connect lazily) and fans logs
// out to stdout and OTLP.
func TestSetupWithExporters(t *testing.T) {
	var buf bytes.Buffer
	tel, err := setup(context.Background(), Config{Service: "trip", Env: "local", OTLPEndpoint: "http://127.0.0.1:1", LogsOTLP: true, SampleRatio: 1}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tel.Logger.Handler().(fanout); !ok {
		t.Fatalf("handler %T, want fan-out to stdout and OTLP", tel.Logger.Handler())
	}
	slog.Info("hello", "phone", "+60123456789")
	if !strings.Contains(buf.String(), redacted) {
		t.Fatal(buf.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_ = tel.Shutdown(ctx) // nothing listens on :1; shutdown must still return
}

func TestRunJobStartsARootSpan(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)))
	parent, ps := otel.Tracer("t").Start(context.Background(), "parent")
	var inJob string
	err := RunJob(parent, "sweep", func(ctx context.Context) error {
		inJob = TraceID(ctx)
		return errors.New("boom")
	})
	ps.End()
	if err == nil || inJob == "" || inJob == ps.SpanContext().TraceID().String() {
		t.Fatalf("err %v, job trace %q (parent %s)", err, inJob, ps.SpanContext().TraceID())
	}
	ended := sr.Ended()
	if len(ended) != 2 || ended[0].Name() != "job sweep" || ended[0].Status().Code != codes.Error {
		t.Fatalf("spans: %+v", ended)
	}
}
