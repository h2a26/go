package obs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"
)

// Field names of the log schema (ADR-0014 D5, NFR OBS-5).
const (
	KeyTime    = "ts"
	KeyTraceID = "trace_id"
	KeySpanID  = "span_id"
	KeyService = "service"
	KeyVersion = "version"
	KeyEnv     = "env"
	KeyError   = "error"
)

// redacted replaces the value of any attribute whose key names personal data.
const redacted = "[REDACTED]"

// piiKeys are key names (or key suffixes after an underscore) that must never carry a
// value into a log line. The linter rejects them at review time; this is the runtime
// net under it (the collector's redaction processor is the third).
var piiKeys = map[string]bool{
	"phone": true, "msisdn": true, "name": true, "first_name": true, "last_name": true, "full_name": true,
	"email": true, "ic": true, "nric": true, "mykad": true, "passport": true, "token": true, "access_token": true,
	"refresh_token": true, "otp": true, "password": true, "secret": true, "authorization": true, "card": true,
	"pan": true, "cvv": true, "bank_account": true, "chat": true, "message_text": true, "lat": true, "lng": true,
	"latitude": true, "longitude": true, "address": true,
}

func isPII(key string) bool {
	k := strings.ToLower(key)
	if piiKeys[k] {
		return true
	}
	if i := strings.LastIndexByte(k, '_'); i >= 0 && piiKeys[k[i+1:]] {
		return k[i+1:] != "name" || k == "full_name" // "service_name", "topic_name" are fine
	}
	return false
}

// newJSONHandler writes the log schema: ts in UTC with milliseconds, level, msg, the
// service fields, then the record's attributes with personal data redacted.
func newJSONHandler(w io.Writer, level slog.Leveler, c Config) slog.Handler {
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level, ReplaceAttr: replaceAttr})
	return h.WithAttrs([]slog.Attr{
		slog.String(KeyService, c.Service), slog.String(KeyVersion, c.Version), slog.String(KeyEnv, c.Env),
	})
}

func replaceAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey {
		if t, ok := a.Value.Any().(time.Time); ok {
			return slog.String(KeyTime, t.UTC().Format("2006-01-02T15:04:05.000Z07:00"))
		}
	}
	if isPII(a.Key) {
		return slog.String(a.Key, redacted)
	}
	if err, ok := a.Value.Any().(error); ok {
		return slog.String(a.Key, err.Error())
	}
	return a
}

// traceHandler adds trace_id and span_id from the context to every record, so a line
// written while handling a request or event can be joined to its trace (OBS-5).
type traceHandler struct{ next slog.Handler }

func (h traceHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h traceHandler) Handle(ctx context.Context, r slog.Record) error {
	if ctx != nil {
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			r = r.Clone()
			r.AddAttrs(slog.String(KeyTraceID, sc.TraceID().String()), slog.String(KeySpanID, sc.SpanID().String()))
		}
	}
	return h.next.Handle(ctx, r)
}

func (h traceHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return traceHandler{h.next.WithAttrs(as)}
}
func (h traceHandler) WithGroup(n string) slog.Handler { return traceHandler{h.next.WithGroup(n)} }

// fanout sends each record to several handlers (stdout JSON, and OTLP locally).
type fanout []slog.Handler

func (f fanout) Enabled(ctx context.Context, l slog.Level) bool {
	for _, h := range f {
		if h.Enabled(ctx, l) {
			return true
		}
	}
	return false
}

func (f fanout) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	for _, h := range f {
		if h.Enabled(ctx, r.Level) {
			errs = append(errs, h.Handle(ctx, r.Clone()))
		}
	}
	return errors.Join(errs...)
}

func (f fanout) WithAttrs(as []slog.Attr) slog.Handler {
	out := make(fanout, len(f))
	for i, h := range f {
		out[i] = h.WithAttrs(as)
	}
	return out
}

func (f fanout) WithGroup(n string) slog.Handler {
	out := make(fanout, len(f))
	for i, h := range f {
		out[i] = h.WithGroup(n)
	}
	return out
}

// levelFilter applies the runtime level to a handler that has no level option of its own
// (the OTLP bridge), so DEBUG never leaves the process unless it is switched on.
type levelFilter struct {
	slog.Handler
	level slog.Leveler
}

func (h levelFilter) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= h.level.Level() && h.Handler.Enabled(ctx, l)
}
func (h levelFilter) WithAttrs(as []slog.Attr) slog.Handler {
	return levelFilter{h.Handler.WithAttrs(as), h.level}
}
func (h levelFilter) WithGroup(n string) slog.Handler {
	return levelFilter{h.Handler.WithGroup(n), h.level}
}
