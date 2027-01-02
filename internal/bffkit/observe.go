package bffkit

import (
	"context"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/h2a26/go/internal/obs"
)

// reqState is filled in as a request passes the chain, for the access log and metrics.
type reqState struct {
	route, problem, principal, class string
	replayed                         bool
}

type stateKey struct{}

func stateOf(ctx context.Context) *reqState {
	s, _ := ctx.Value(stateKey{}).(*reqState)
	return s
}

func setProblemType(r *http.Request, p *Problem) {
	if s := stateOf(r.Context()); s != nil {
		s.problem = p.Type
	}
}

type metrics struct {
	duration                             metric.Float64Histogram
	problems, replays, upgrades, limited metric.Int64Counter
}

func newMetrics() *metrics {
	m := otel.Meter("github.com/h2a26/go/internal/bffkit")
	var x metrics
	x.duration, _ = m.Float64Histogram("rh_bff_request_duration_seconds", metric.WithUnit("s"),
		metric.WithDescription("Requests by route, method and status"),
		metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5))
	x.problems, _ = m.Int64Counter("rh_bff_problem_total", metric.WithDescription("Problem responses by type"))
	x.replays, _ = m.Int64Counter("rh_bff_idempotent_replays_total", metric.WithDescription("Responses replayed for a reused Idempotency-Key"))
	x.upgrades, _ = m.Int64Counter("rh_bff_forced_upgrade_total", metric.WithDescription("426 answers by platform and version"))
	x.limited, _ = m.Int64Counter("rh_bff_rate_limited_total", metric.WithDescription("429 answers by rate class"))
	return &x
}

// recorder captures the status, and the body when asked (for idempotency records).
type recorder struct {
	http.ResponseWriter
	status  int
	keep    bool
	body    []byte
	written bool
}

func (r *recorder) WriteHeader(code int) {
	if !r.written {
		r.status, r.written = code, true
		r.ResponseWriter.WriteHeader(code)
	}
}

func (r *recorder) Write(b []byte) (int, error) {
	if !r.written {
		r.WriteHeader(http.StatusOK)
	}
	if r.keep && len(r.body) < maxStored {
		r.body = append(r.body, b...)
	}
	return r.ResponseWriter.Write(b)
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Observe is the outermost middleware (step 1): recover, request ID, a server span that
// continues the app's traceparent, one access-log line and RED metrics per route.
func (k *Kit) Observe(next http.Handler) http.Handler {
	prop := otel.GetTextMapPropagator()
	tracer := otel.Tracer("github.com/h2a26/go/internal/bffkit")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t0 := time.Now()
		ctx := prop.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		st := &reqState{route: k.pattern(r)}
		ctx = context.WithValue(ctx, stateKey{}, st)
		ctx, span := tracer.Start(ctx, r.Method+" "+st.route, trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(attribute.String("http.request.method", r.Method), attribute.String("http.route", st.route)))
		defer span.End()
		reqID := r.Header.Get("X-Request-Id")
		if reqID == "" || len(reqID) > 64 {
			reqID = uuid.NewString()
		}
		w.Header().Set("X-Request-Id", reqID)
		if v := obs.TraceResponse(ctx); v != "" {
			w.Header().Set("Traceresponse", v)
		}
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		r = r.WithContext(ctx)
		defer func() {
			if v := recover(); v != nil {
				slog.ErrorContext(ctx, "panic in handler", "panic", v, "stack", string(debug.Stack()))
				if !rec.written {
					WriteProblem(rec, r, NewProblem(k.cfg.Domain, http.StatusInternalServerError, "INTERNAL", "internal error"))
				}
			}
			d := time.Since(t0)
			span.SetAttributes(attribute.Int("http.response.status_code", rec.status))
			if rec.status >= 500 {
				span.SetStatus(codes.Error, http.StatusText(rec.status))
			}
			attrs := metric.WithAttributes(attribute.String("route", st.route), attribute.String("method", r.Method),
				attribute.String("status", strconv.Itoa(rec.status)))
			k.m.duration.Record(ctx, d.Seconds(), attrs)
			if st.problem != "" {
				k.m.problems.Add(ctx, 1, metric.WithAttributes(attribute.String("type", st.problem)))
			}
			level := slog.LevelInfo
			switch {
			case rec.status >= 500:
				level = slog.LevelError
				if rec.status == http.StatusServiceUnavailable {
					level = slog.LevelWarn
				}
			case rec.status == http.StatusTooManyRequests:
				level = slog.LevelWarn
			}
			args := []any{"http.method", r.Method, "http.route", st.route, "http.status", rec.status,
				"duration_ms", float64(d.Microseconds()) / 1000, "request_id", reqID}
			if st.principal != "" {
				args = append(args, "user_id", st.principal)
			}
			if st.problem != "" {
				args = append(args, "problem", st.problem)
			}
			if st.replayed {
				args = append(args, "idempotent_replay", true)
			}
			slog.Log(ctx, level, "request handled", args...)
		}()
		next.ServeHTTP(rec, r)
	})
}

// pattern resolves the chi route pattern before routing, so the middleware chain knows the
// route (and its policy) for any request.
func (k *Kit) pattern(r *http.Request) string {
	p, _ := k.match(r)
	return p
}

func (k *Kit) match(r *http.Request) (string, map[string]string) {
	if k.mux == nil {
		return r.URL.Path, nil
	}
	rctx := chi.NewRouteContext()
	if !k.mux.Match(rctx, r.Method, r.URL.Path) {
		return "unmatched", nil
	}
	params := make(map[string]string, len(rctx.URLParams.Keys))
	for i, key := range rctx.URLParams.Keys {
		params[key] = rctx.URLParams.Values[i]
	}
	return rctx.RoutePattern(), params
}
