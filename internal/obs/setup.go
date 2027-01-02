package obs

import (
	"context"
	"errors"
	"fmt"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"google.golang.org/grpc"
)

// Telemetry holds what Setup built. Shutdown flushes and stops the exporters; call it
// last in the shutdown order (conventions §8), after the servers have drained.
type Telemetry struct {
	Logger *slog.Logger
	Level  *slog.LevelVar

	shutdown []func(context.Context) error
	mu       sync.Mutex
	base     slog.Level // the configured level
	revert   *time.Timer
}

// current is the process's telemetry, for LevelHandler.
var current atomic.Pointer[Telemetry]

// Setup configures logging, tracing, metrics and propagation for the process and
// installs them as the slog default and the OpenTelemetry globals.
func Setup(ctx context.Context, c Config) (*Telemetry, error) {
	return setup(ctx, c, os.Stdout)
}

func setup(ctx context.Context, c Config, out io.Writer) (*Telemetry, error) {
	if c.Service == "" {
		return nil, errors.New("obs: service name is required")
	}
	t := &Telemetry{Level: new(slog.LevelVar), base: c.Level}
	t.Level.Set(c.Level)

	// Schemaless, so the SDK's own schema version applies: two different ones are an error, and
	// an SDK update would stop every service at startup.
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(
		semconv.ServiceName(c.Service), semconv.ServiceVersion(c.Version), semconv.DeploymentEnvironmentNameKey.String(c.Env)))
	if err != nil {
		return nil, fmt.Errorf("obs: resource: %w", err)
	}

	// W3C Trace Context plus Baggage (ADR-0014 D1).
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	tpOpts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(c.SampleRatio)))}
	var handlers fanout
	handlers = append(handlers, traceHandler{newJSONHandler(out, t.Level, c)})

	if c.OTLPEndpoint != "" {
		endpoint, insecure, err := grpcEndpoint(c.OTLPEndpoint)
		if err != nil {
			return nil, err
		}
		te, err := otlptracegrpc.New(ctx, traceOpts(endpoint, insecure)...)
		if err != nil {
			return nil, fmt.Errorf("obs: trace exporter: %w", err)
		}
		tpOpts = append(tpOpts, sdktrace.WithBatcher(te))

		me, err := otlpmetricgrpc.New(ctx, metricOpts(endpoint, insecure)...)
		if err != nil {
			return nil, fmt.Errorf("obs: metric exporter: %w", err)
		}
		mp := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res),
			sdkmetric.WithReader(sdkmetric.NewPeriodicReader(me, sdkmetric.WithInterval(15*time.Second))))
		otel.SetMeterProvider(mp)
		t.shutdown = append(t.shutdown, mp.Shutdown)
		// Go runtime: goroutines, heap, GC and scheduler latency (go.* metrics).
		if err := runtime.Start(runtime.WithMeterProvider(mp)); err != nil {
			return nil, fmt.Errorf("obs: runtime metrics: %w", err)
		}

		if c.LogsOTLP {
			le, err := otlploggrpc.New(ctx, logOpts(endpoint, insecure)...)
			if err != nil {
				return nil, fmt.Errorf("obs: log exporter: %w", err)
			}
			lp := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(le)))
			t.shutdown = append(t.shutdown, lp.Shutdown)
			// The bridge takes trace context from ctx itself and sends structured records;
			// PII keys are redacted before they reach it, as on stdout.
			handlers = append(handlers, levelFilter{redactHandler{otelslog.NewHandler(c.Service, otelslog.WithLoggerProvider(lp))}, t.Level})
		}
	}
	tp := sdktrace.NewTracerProvider(tpOpts...)
	otel.SetTracerProvider(tp)
	t.shutdown = append([]func(context.Context) error{tp.Shutdown}, t.shutdown...)

	h := handlers[0]
	if len(handlers) > 1 {
		h = handlers
	}
	t.Logger = slog.New(h)
	slog.SetDefault(t.Logger)
	current.Store(t)
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		t.Logger.Warn("telemetry export failed", Err(err))
	}))
	return t, nil
}

// RaiseLevel lowers the threshold (for example to DEBUG) for at most d, then restores the
// configured level: production debugging without a redeploy (ADR-0014 D5).
func (t *Telemetry) RaiseLevel(l slog.Level, d time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.revert != nil {
		t.revert.Stop()
	}
	t.Level.Set(l)
	t.revert = time.AfterFunc(min(d, time.Hour), func() { t.Level.Set(t.base) })
}

// LevelHandler is PUT /loglevel?level=debug&for=15m on a service's admin port, which only
// the cluster's operators reach: RaiseLevel without a redeploy, for at most an hour.
func LevelHandler(w http.ResponseWriter, r *http.Request) {
	var l slog.Level
	d, err := time.ParseDuration(r.FormValue("for"))
	if err != nil || d <= 0 || l.UnmarshalText([]byte(r.FormValue("level"))) != nil {
		http.Error(w, "want level=debug|info|warn|error and for=15m", http.StatusBadRequest)
		return
	}
	t := current.Load()
	if t == nil {
		http.Error(w, "no telemetry", http.StatusServiceUnavailable)
		return
	}
	t.RaiseLevel(l, d)
	t.Logger.WarnContext(r.Context(), "log level changed", "level", l.String(), "for", min(d, time.Hour).String())
	w.WriteHeader(http.StatusNoContent)
}

// Shutdown flushes traces, metrics and logs.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	var errs []error
	for _, f := range t.shutdown {
		errs = append(errs, f(ctx))
	}
	return errors.Join(errs...)
}

// grpcEndpoint turns http://host:4317 into host:4317 plus "insecure" (plaintext).
func grpcEndpoint(raw string) (string, bool, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false, fmt.Errorf("obs: OTLP endpoint %q is not a URL like http://localhost:4317", raw)
	}
	return u.Host, u.Scheme == "http", nil
}

// noDNSConfig skips grpc-go's _grpc_config TXT lookup: a slow resolver otherwise spends
// the export timeout before the collector's address is used.
var noDNSConfig = grpc.WithDisableServiceConfig()

func traceOpts(ep string, insecure bool) []otlptracegrpc.Option {
	o := []otlptracegrpc.Option{otlptracegrpc.WithEndpoint(ep), otlptracegrpc.WithDialOption(noDNSConfig)}
	if insecure {
		o = append(o, otlptracegrpc.WithInsecure())
	}
	return o
}

func metricOpts(ep string, insecure bool) []otlpmetricgrpc.Option {
	o := []otlpmetricgrpc.Option{otlpmetricgrpc.WithEndpoint(ep), otlpmetricgrpc.WithDialOption(noDNSConfig)}
	if insecure {
		o = append(o, otlpmetricgrpc.WithInsecure())
	}
	return o
}

func logOpts(ep string, insecure bool) []otlploggrpc.Option {
	o := []otlploggrpc.Option{otlploggrpc.WithEndpoint(ep), otlploggrpc.WithDialOption(noDNSConfig)}
	if insecure {
		o = append(o, otlploggrpc.WithInsecure())
	}
	return o
}
