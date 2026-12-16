package domain

import "time"

// Voucher states (pricing TSD §3).
const (
	VoucherIssued   = "ISSUED"
	VoucherReserved = "RESERVED"
	VoucherConsumed = "CONSUMED"
	VoucherExpired  = "EXPIRED"
)

// ReasonVoucherNoLongerValid: the quote's voucher was used, reserved elsewhere or expired;
// the app re-quotes.
const ReasonVoucherNoLongerValid = "VOUCHER_NO_LONGER_VALID"

// Voucher is a refund voucher (PAY-BR-18): a single-use grant on a future trip, never a
// balance. ParentID is set on the remainder of a part-used one.
type Voucher struct {
	ID, RefundID, ParentID, RiderID string
	Amount                          int64
	State                           string
	ExpiresAt                       time.Time
	QuoteID, TripID                 string
	Used                            int64
	CreatedAt                       time.Time
}

// Usable reports whether a quote may apply the voucher at now.
func (v Voucher) Usable(now time.Time) bool {
	return v.State == VoucherIssued && now.Before(v.ExpiresAt)
}
