package bffkit

import (
	"encoding/json"
	"log/slog"
	"math"
	"net/http"

	commonv1 "github.com/h2a26/go/gen/rh/common/v1"
	"github.com/h2a26/go/internal/obs"
)

// RequestErrorHandler answers a body the strict server could not decode (validation ran
// first, so this is rare).
func (k *Kit) RequestErrorHandler(w http.ResponseWriter, r *http.Request, err error) {
	p := NewProblem(k.cfg.Domain, http.StatusUnprocessableEntity, "VALIDATION_FAILED", "the request is not valid")
	p.Errors = []FieldError{{Field: "body", Message: err.Error()}}
	WriteProblem(w, r, p)
}

// ResponseErrorHandler answers a handler error: domain errors keep their ErrorInfo reason.
func (k *Kit) ResponseErrorHandler(w http.ResponseWriter, r *http.Request, err error) {
	p := ProblemFrom(k.cfg.Domain, err)
	if p.Status >= 500 && p.Status != http.StatusServiceUnavailable {
		slog.ErrorContext(r.Context(), "request failed", obs.Err(err))
	} else if p.Status == http.StatusServiceUnavailable {
		slog.WarnContext(r.Context(), "dependency unavailable", obs.Err(err))
	}
	WriteProblem(w, r, p)
}

// Fail is a handler error that becomes a problem in the BFF's own domain.
func (k *Kit) Fail(status int, reason, detail string) error {
	return NewProblem(k.cfg.Domain, status, reason, detail)
}

// JSON writes v with status.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// E7 converts degrees to the domain's 1e-7 degree integers.
func E7(deg float64) int32 { return int32(math.Round(deg * 1e7)) }

// Deg converts 1e-7 degree integers to degrees.
func Deg(e7 int32) float64 { return float64(e7) / 1e7 }

// LatLng is a domain point from degrees.
func LatLng(lat, lng float64) *commonv1.LatLng {
	return &commonv1.LatLng{LatE7: E7(lat), LngE7: E7(lng)}
}
