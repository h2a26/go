package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Refund states (payments-ledger TSD §3.1).
const (
	RefundRequested = "REQUESTED"
	RefundInReview  = "IN_REVIEW"
	RefundApproved  = "APPROVED"
	RefundPaid      = "PAID"
	RefundRejected  = "REJECTED"
)

// Liable parties (PAY-BR-15).
const (
	LiableDriver   = "DRIVER"
	LiablePlatform = "PLATFORM"
	LiableGoodwill = "GOODWILL"
)

// Refund destinations (PAY-BR-18).
const (
	DestOriginal = "ORIGINAL_METHOD"
	DestVoucher  = "VOUCHER"
	DestBank     = "BANK_TRANSFER"
)

// Fare-review corrections (pricing TSD §5.7); NONE means no fare review.
const (
	ReviewNone          = "NONE"
	ReviewRouteDetour   = "ROUTE_DETOUR"
	ReviewUnplannedToll = "UNPLANNED_TOLL"
	ReviewFalseWaiting  = "FALSE_WAITING"
)

// Reason audiences.
const (
	AudienceRider = "RIDER"
	AudienceAgent = "AGENT"
	AudienceBoth  = "BOTH"
)

// Method kinds the destination and routing policies are keyed by. A trip's method kind
// is CASH, or the saved method's kind.
const (
	KindCash    = "CASH"
	KindCard    = "CARD"
	KindEWallet = "EWALLET"
)

// Reasons (ErrorInfo.reason) for refunds.
const (
	ReasonRefundNotFound      = "REFUND_NOT_FOUND"
	ReasonRefundReason        = "REFUND_REASON_UNKNOWN"
	ReasonRefundWindowClosed  = "REFUND_WINDOW_CLOSED"
	ReasonRefundAlreadyOpen   = "REFUND_ALREADY_OPEN"
	ReasonRefundNotRefundable = "TRIP_NOT_REFUNDABLE"
	ReasonRefundTooLarge      = "REFUND_AMOUNT_TOO_LARGE"
	ReasonRefundOverLimit     = "REFUND_OVER_ROLE_LIMIT"
	ReasonRefundOwnRequest    = "REFUND_OWN_REQUEST"
	ReasonRefundDestination   = "REFUND_DESTINATION_NOT_ALLOWED"
	ReasonRefundState         = "REFUND_NOT_IN_REVIEW"
	// Bank-transfer refunds (slice E3c, PAY-BR-31).
	ReasonNoBankAccount         = "NO_BANK_ACCOUNT"
	ReasonVoucherNotConvertible = "VOUCHER_NOT_CONVERTIBLE"
)

// Reason is one entry of the refund reason catalog (PAY-P-14, PAY-BR-19).
type Reason struct {
	Code string
	// Liable is who bears it: DRIVER, PLATFORM or GOODWILL.
	Liable string
	// FareReview is the pricing correction the reason uses, or NONE.
	FareReview string
	// Evidence is what an agent must look at before deciding.
	Evidence string
	// Audience is who may choose it: RIDER, AGENT or BOTH.
	Audience string
	// Retired reasons are no longer offered, but stay readable on old refunds.
	Retired bool `json:",omitempty"`
}

// Offered reports whether the reason is offered to an audience.
func (r Reason) Offered(audience string) bool {
	return !r.Retired && (r.Audience == AudienceBoth || r.Audience == audience)
}

// ByCity is a per-city parameter: Default unless the city has its own value.
type ByCity[T any] struct {
	Default T
	Cities  map[string]T `json:",omitempty"`
}

// For is the value for a city.
func (b ByCity[T]) For(city string) T {
	if v, ok := b.Cities[city]; ok {
		return v
	}
	return b.Default
}

func (b ByCity[T]) each(fn func(scope string, v T) error) error {
	if err := fn("default", b.Default); err != nil {
		return err
	}
	for c, v := range b.Cities {
		if err := fn(c, v); err != nil {
			return err
		}
	}
	return nil
}

// RefundParams are the refund parameters (PAY FSD §4) and the staff refund limits.
type RefundParams struct {
	// Window is PAY-P-09: how long after the trip a rider may ask.
	Window time.Duration
	// AutoReviewLimit is PAY-P-11 (sen): the most a fare review refunds without an agent.
	AutoReviewLimit ByCity[int64]
	// Destinations is PAY-P-12: per method kind, the allowed destinations, first = default.
	Destinations ByCity[map[string][]string]
	// VoucherValidity is PAY-P-13.
	VoucherValidity time.Duration
	// Reasons is PAY-P-14.
	Reasons []Reason
	// Routing is PAY-P-15: which PSP adapter serves each method kind.
	Routing ByCity[map[string]string]
	// RoleLimits are OPS-P-01 and OPS-P-02 (sen) by staff role; 0 means no limit. A role
	// that is not listed cannot approve refunds.
	RoleLimits map[string]int64
}

// DefaultReasons is the launch catalog (payments-ledger TSD §5.9).
func DefaultReasons() []Reason {
	r := func(code, liable, review, evidence, audience string) Reason {
		return Reason{Code: code, Liable: liable, FareReview: review, Evidence: evidence, Audience: audience}
	}
	return []Reason{
		r("ROUTE_DETOUR", LiableDriver, ReviewRouteDetour, "matched route against the planned route", AudienceBoth),
		r("UNPLANNED_TOLL", LiableDriver, ReviewUnplannedToll, "toll crossings against the planned route", AudienceBoth),
		r("FALSE_WAITING", LiableDriver, ReviewFalseWaiting, "arrival and boarding times in the trace", AudienceBoth),
		r("FALSE_NO_SHOW", LiableDriver, ReviewNone, "driver position at the pickup and call log", AudienceBoth),
		r("TRIP_NOT_ENDED", LiableDriver, ReviewNone, "trace after the drop-off", AudienceBoth),
		r("WRONG_CASH_COLLECTED", LiableDriver, ReviewNone, "fare shown against the rider's account", AudienceBoth),
		r("PRICING_ERROR", LiablePlatform, ReviewNone, "quote and final fare lines", AudienceAgent),
		r("MAP_ERROR", LiablePlatform, ReviewNone, "route and map-match confidence", AudienceAgent),
		r("APP_ERROR", LiablePlatform, ReviewNone, "app logs and trace", AudienceBoth),
		r("DUPLICATE_CHARGE", LiablePlatform, ReviewNone, "the trip's charges", AudienceBoth),
		r("GOODWILL", LiableGoodwill, ReviewNone, "the complaint", AudienceAgent),
	}
}

// DefaultRefundParams are the FSD's values.
func DefaultRefundParams() RefundParams {
	return RefundParams{
		Window:          30 * 24 * time.Hour,
		AutoReviewLimit: ByCity[int64]{Default: 1_000},
		Destinations: ByCity[map[string][]string]{Default: map[string][]string{
			KindCash: {DestVoucher, DestBank}, KindCard: {DestOriginal}, KindEWallet: {DestOriginal}}},
		VoucherValidity: 90 * 24 * time.Hour,
		Reasons:         DefaultReasons(),
		Routing:         ByCity[map[string]string]{Default: map[string]string{KindCard: "devpsp", KindEWallet: "devpsp"}},
		RoleLimits:      map[string]int64{"cs_l1": 2_000, "cs_l2": 20_000, "finance": 0},
	}
}

// Reason returns the catalog entry for code, retired ones included.
func (p RefundParams) Reason(code string) (Reason, bool) {
	i := slices.IndexFunc(p.Reasons, func(r Reason) bool { return r.Code == code })
	if i < 0 {
		return Reason{}, false
	}
	return p.Reasons[i], true
}

// Allowed is the destination list for a city and method kind.
func (p RefundParams) Allowed(city, kind string) []string { return p.Destinations.For(city)[kind] }

// Destination picks the destination: want when allowed, else the first allowed one.
// BANK_TRANSFER is only ever chosen by name (an agent, or the rider converting a voucher,
// slice E3c), never as the default: it needs the rider's bank account.
func (p RefundParams) Destination(city, kind, want string) (string, error) {
	all := p.Allowed(city, kind)
	allowed := slices.DeleteFunc(slices.Clone(all), func(d string) bool { return d == DestBank })
	switch {
	case want != "" && slices.Contains(all, want):
		return want, nil
	case want != "":
	case len(allowed) == 0:
		return "", fmt.Errorf("no refund destination other than a bank transfer is allowed for %s in %q", kind, city)
	default:
		return allowed[0], nil
	}
	return "", fmt.Errorf("destination %s is not allowed for %s in %q", want, kind, city)
}

// MayApprove reports whether a staff member with roles may approve amount: the highest
// limit among their roles, 0 meaning none.
func (p RefundParams) MayApprove(roles []string, amount int64) bool {
	for _, r := range roles {
		if lim, ok := p.RoleLimits[r]; ok && (lim == 0 || amount <= lim) {
			return true
		}
	}
	return false
}

var (
	liables      = []string{LiableDriver, LiablePlatform, LiableGoodwill}
	reviews      = []string{ReviewNone, ReviewRouteDetour, ReviewUnplannedToll, ReviewFalseWaiting}
	audiences    = []string{AudienceRider, AudienceAgent, AudienceBoth}
	destinations = []string{DestOriginal, DestVoucher, DestBank}
	kinds        = []string{KindCash, KindCard, KindEWallet}
)

// Validate refuses refund parameters that could not be applied. It depends on nothing but
// the set itself, so a stored version always loads (conventions §7).
func (p RefundParams) Validate() error {
	if p.Window <= 0 || p.VoucherValidity <= 0 {
		return errors.New("refund window and voucher validity must be positive (PAY-P-09, PAY-P-13)")
	}
	if err := p.AutoReviewLimit.each(func(c string, v int64) error {
		if v < 0 {
			return fmt.Errorf("PAY-P-11 for %s is negative", c)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := p.Destinations.each(func(c string, m map[string][]string) error {
		for k, ds := range m {
			if !slices.Contains(kinds, k) {
				return fmt.Errorf("PAY-P-12 for %s: unknown method kind %q", c, k)
			}
			if len(ds) == 0 {
				return fmt.Errorf("PAY-P-12 for %s: %s has no destination", c, k)
			}
			for _, d := range ds {
				if !slices.Contains(destinations, d) {
					return fmt.Errorf("PAY-P-12 for %s: unknown destination %q", c, d)
				}
				if d == DestOriginal && k == KindCash {
					return fmt.Errorf("PAY-P-12 for %s: a cash trip has no original method to refund", c)
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := p.Routing.each(func(c string, m map[string]string) error {
		for k, a := range m {
			if !slices.Contains(kinds, k) || k == KindCash || strings.TrimSpace(a) == "" {
				return fmt.Errorf("PAY-P-15 for %s: bad route %q → %q", c, k, a)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, r := range p.Reasons {
		switch {
		case r.Code == "" || strings.ToUpper(r.Code) != r.Code:
			return fmt.Errorf("PAY-P-14: reason code %q must be upper case", r.Code)
		case seen[r.Code]:
			return fmt.Errorf("PAY-P-14: reason %s is listed twice", r.Code)
		case !slices.Contains(liables, r.Liable):
			return fmt.Errorf("PAY-P-14: reason %s has unknown liable party %q", r.Code, r.Liable)
		case !slices.Contains(reviews, r.FareReview):
			return fmt.Errorf("PAY-P-14: reason %s has unknown fare review %q", r.Code, r.FareReview)
		case !slices.Contains(audiences, r.Audience):
			return fmt.Errorf("PAY-P-14: reason %s has unknown audience %q", r.Code, r.Audience)
		}
		seen[r.Code] = true
	}
	for role, lim := range p.RoleLimits {
		if lim < 0 {
			return fmt.Errorf("refund limit for %s is negative", role)
		}
	}
	return nil
}

// CheckChange refuses a reason catalog that drops a code the active one has: codes are
// retired, never removed or reused (PAY-BR-19), so old refunds stay readable.
func (p RefundParams) CheckChange(active RefundParams) error {
	for _, r := range active.Reasons {
		if _, ok := p.Reason(r.Code); !ok {
			return fmt.Errorf("PAY-P-14: reason %s cannot be removed; set Retired instead", r.Code)
		}
	}
	return nil
}

// CheckRoutes refuses routes naming an adapter the running service has not registered
// (PAY-P-15); run on proposals only, since adapters are a property of the build.
func (p RefundParams) CheckRoutes(registered func(string) bool) error {
	return p.Routing.each(func(c string, m map[string]string) error {
		for k, a := range m {
			if !registered(a) {
				return fmt.Errorf("PAY-P-15 for %s: %s routes to %q, which is not registered", c, k, a)
			}
		}
		return nil
	})
}

// Refundable is what may still be refunded on a trip: what the rider paid less what was
// already refunded (PAY-BR-06).
func Refundable(paid, refunded int64) int64 { return max(0, paid-refunded) }

// CommissionShare is the commission on the refunded part of a fare, rounded down to the
// sen, so the platform never gives back more commission than it took.
func CommissionShare(refund, commission, total int64) int64 {
	if total <= 0 || commission <= 0 || refund <= 0 {
		return 0
	}
	return min(commission, refund*commission/total)
}
