package bffkit

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/status"

	"github.com/h2a26/go/internal/apperr"
)

// Problem is an RFC 9457 problem. Apps switch on Type, never on Detail.
type Problem struct {
	Type     string         `json:"type"`
	Title    string         `json:"title"`
	Status   int            `json:"status"`
	Detail   string         `json:"detail,omitempty"`
	Instance string         `json:"instance,omitempty"`
	TraceID  string         `json:"trace_id,omitempty"`
	Errors   []FieldError   `json:"errors,omitempty"`
	Extra    map[string]any `json:"-"`

	retryAfter int // seconds; sets Retry-After
	cause      error
}

// FieldError points at one invalid part of a request.
type FieldError struct {
	Field   string `json:"field"` // JSON pointer into the body, or "header:X", "query:x", "path:x"
	Message string `json:"message"`
}

func (p *Problem) Error() string { return p.Type + ": " + p.Detail }

// Unwrap returns the error the problem was made from.
func (p *Problem) Unwrap() error { return p.cause }

// MarshalJSON adds the extension members.
func (p *Problem) MarshalJSON() ([]byte, error) {
	type plain Problem
	b, err := json.Marshal((*plain)(p))
	if err != nil || len(p.Extra) == 0 {
		return b, err
	}
	m := map[string]any{}
	_ = json.Unmarshal(b, &m)
	for k, v := range p.Extra {
		m[k] = v
	}
	return json.Marshal(m)
}

// TypeBase prefixes problem types: https://errors.<domain>/<REASON> (BFF TSD §3).
const TypeBase = "https://errors."

// NewProblem is a problem raised by the BFF itself, in its own error domain.
func NewProblem(domain string, status int, reason, detail string) *Problem {
	return &Problem{Type: TypeBase + domain + "/" + reason, Title: http.StatusText(status), Status: status, Detail: detail}
}

// WithRetryAfter sets the Retry-After header.
func (p *Problem) WithRetryAfter(seconds int) *Problem { p.retryAfter = seconds; return p }

var kindStatus = map[apperr.Kind]int{
	apperr.Invalid: http.StatusUnprocessableEntity, apperr.NotFound: http.StatusNotFound,
	apperr.FailedPrecondition: http.StatusConflict, apperr.AlreadyExists: http.StatusConflict,
	apperr.Unavailable: http.StatusServiceUnavailable, apperr.Unauthenticated: http.StatusUnauthorized,
	apperr.PermissionDenied: http.StatusForbidden, apperr.Internal: http.StatusInternalServerError,
}

var kindReason = map[apperr.Kind]string{
	apperr.Invalid: "INVALID_REQUEST", apperr.NotFound: "NOT_FOUND", apperr.FailedPrecondition: "FAILED_PRECONDITION",
	apperr.AlreadyExists: "ALREADY_EXISTS", apperr.Unavailable: "UNAVAILABLE", apperr.Unauthenticated: "UNAUTHENTICATED",
	apperr.PermissionDenied: "PERMISSION_DENIED", apperr.Internal: "INTERNAL",
}

// ProblemFrom maps any error to a problem: a *Problem as is; an apperr (local, or from a domain
// service through grpcx.FromStatus) by kind, with the domain's ErrorInfo as the type.
func ProblemFrom(domain string, err error) *Problem {
	if p, ok := errors.AsType[*Problem](err); ok {
		return p
	}
	kind, reason := apperr.KindOf(err), apperr.ReasonOf(err)
	st := kindStatus[kind]
	p := &Problem{Status: st, Title: http.StatusText(st), cause: err}
	errDomain := domain
	if s, ok := status.FromError(errors.Unwrap(asAppErr(err))); ok {
		for _, d := range s.Details() {
			if ei, ok := d.(*errdetails.ErrorInfo); ok && ei.GetDomain() != "" {
				errDomain = ei.GetDomain()
			}
		}
	}
	if reason == "" { // no ErrorInfo: the type names the kind, in the BFF's domain
		reason, errDomain = kindReason[kind], domain
	}
	p.Type = TypeBase + errDomain + "/" + reason
	switch kind {
	case apperr.Internal:
		p.Detail = "internal error" // the cause goes to the log only
	case apperr.Unavailable:
		p.Detail = "temporarily unavailable; retry"
		p.retryAfter = 1
	default:
		if e, ok := errors.AsType[*apperr.Error](err); ok {
			p.Detail = e.Msg
		}
	}
	return p
}

func asAppErr(err error) error {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e
	}
	return err
}

// WriteProblem writes p as application/problem+json.
func WriteProblem(w http.ResponseWriter, r *http.Request, p *Problem) {
	if sc := trace.SpanContextFromContext(r.Context()); sc.HasTraceID() {
		p.TraceID = sc.TraceID().String()
	}
	if p.Instance == "" {
		p.Instance = r.URL.Path
	}
	h := w.Header()
	h.Set("Content-Type", "application/problem+json")
	h.Set("Cache-Control", "no-store")
	if p.retryAfter > 0 {
		h.Set("Retry-After", strconv.Itoa(p.retryAfter))
	}
	setProblemType(r, p)
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}
