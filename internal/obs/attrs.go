package obs

import (
	"log/slog"
	"math"
	"time"
)

// Typed attributes for the IDs that may appear in logs (opaque UUIDv7s, ADR-0014 D5).
// Using these keeps key names identical across services, so a search by trip_id finds
// every line of a trip in every service.

func TripID(id string) slog.Attr    { return slog.String("trip_id", id) }
func RiderID(id string) slog.Attr   { return slog.String("rider_id", id) }
func DriverID(id string) slog.Attr  { return slog.String("driver_id", id) }
func OfferID(id string) slog.Attr   { return slog.String("offer_id", id) }
func RequestID(id string) slog.Attr { return slog.String("request_id", id) }
func PaymentID(id string) slog.Attr { return slog.String("payment_id", id) }
func CaseID(id string) slog.Attr    { return slog.String("case_id", id) }
func City(code string) slog.Attr    { return slog.String("city", code) }
func Tier(t string) slog.Attr       { return slog.String("tier", t) }

// Err is the error attribute; pass the wrapped chain (fmt.Errorf with %w), log it once.
func Err(err error) slog.Attr {
	if err == nil {
		return slog.String(KeyError, "")
	}
	return slog.String(KeyError, err.Error())
}

// Duration is a duration in milliseconds under key (for example "duration_ms").
func Duration(key string, d time.Duration) slog.Attr {
	return slog.Float64(key, math.Round(float64(d)/float64(time.Microsecond))/1000)
}

// CoarseLocation is a position rounded to 3 decimals (about 100 m), the only precision
// allowed in logs, and only at DEBUG (ADR-0014 D5).
func CoarseLocation(lat, lng float64) slog.Attr {
	r := func(v float64) float64 { return math.Round(v*1000) / 1000 }
	return slog.Group("loc", slog.Float64("lat3", r(lat)), slog.Float64("lng3", r(lng)))
}
