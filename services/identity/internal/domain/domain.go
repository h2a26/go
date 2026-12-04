// Package domain holds identity's rules as plain Go: which phone numbers may sign in,
// when an OTP answer counts, and what a refresh token presented by a device means
// (identity TSD §5). No I/O, no clock, no crypto keys.
package domain

import (
	"strings"
	"time"

	"github.com/h2a26/go/internal/apperr"
)

// Roles.
const (
	Rider  = "RIDER"
	Driver = "DRIVER"
)

// User statuses.
const (
	StatusActive = "ACTIVE"
	StatusLocked = "LOCKED"
)

// ErrorInfo reasons (identity TSD §2).
const (
	ReasonOTPRateLimited  = "OTP_RATE_LIMITED"
	ReasonOTPInvalid      = "OTP_INVALID"
	ReasonOTPExpired      = "OTP_EXPIRED"
	ReasonOTPLocked       = "OTP_LOCKED"
	ReasonPhoneNotAllowed = "PHONE_NOT_ALLOWED"
	ReasonRefreshReused   = "REFRESH_REUSED"
	ReasonRefreshExpired  = "REFRESH_EXPIRED"
	ReasonSessionRevoked  = "SESSION_REVOKED"
	ReasonAccountLocked   = "ACCOUNT_LOCKED"
	ReasonDeviceNotFound  = "DEVICE_NOT_FOUND"
)

// Params are the IDN-P parameters (identity TSD §8).
type Params struct {
	OTPValidity      time.Duration // IDN-P-01
	OTPAttempts      int           // IDN-P-02
	OTPLock          time.Duration // lock after IDN-P-02 failures
	OTPPerPhoneHour  int           // IDN-P-03
	OTPPerDeviceHour int           // IDN-P-03
	FamilyLifetime   time.Duration // IDN-P-04
	IncidentGrace    time.Duration // IDN-P-05, sizes the deny-list TTL
	MaxRiderDevices  int           // IDN-P-06
	AccessTTL        time.Duration
	ResendAfter      time.Duration
}

// DefaultParams are the TSD defaults.
func DefaultParams() Params {
	return Params{OTPValidity: 5 * time.Minute, OTPAttempts: 5, OTPLock: 15 * time.Minute, OTPPerPhoneHour: 5,
		OTPPerDeviceHour: 10, FamilyLifetime: 60 * 24 * time.Hour, IncidentGrace: 2 * time.Hour, MaxRiderDevices: 3,
		AccessTTL: 15 * time.Minute, ResendAfter: 30 * time.Second}
}

// DenyTTL is how long a revocation must be remembered: longer than any token accepted
// after it, including under incident grace (identity TSD §3).
func (p Params) DenyTTL() time.Duration { return p.AccessTTL + p.IncidentGrace + 5*time.Minute }

// NormalizePhone returns the E.164 form of a Malaysian mobile number. At launch only
// +60 1x mobile numbers may sign in (identity TSD §5.1): landlines, premium and toll-free
// ranges and foreign numbers are refused.
func NormalizePhone(raw string) (string, error) {
	var d strings.Builder
	for i, r := range strings.TrimSpace(raw) {
		switch {
		case r >= '0' && r <= '9':
			d.WriteRune(r)
		case r == '+' && i == 0, r == ' ', r == '-', r == '(', r == ')':
		default:
			return "", notAllowed()
		}
	}
	n := d.String()
	switch {
	case strings.HasPrefix(n, "60"):
	case strings.HasPrefix(n, "0"):
		n = "6" + n
	default:
		return "", notAllowed()
	}
	// 60 1X + 7 or 8 digits: 011 numbers have 8 after the prefix, the others 7.
	if !strings.HasPrefix(n, "601") || len(n) < 11 || len(n) > 12 || (len(n) == 12 && !strings.HasPrefix(n, "6011")) {
		return "", notAllowed()
	}
	return "+" + n, nil
}

func notAllowed() error {
	return apperr.New(apperr.Invalid, ReasonPhoneNotAllowed, "only Malaysian mobile numbers can sign in")
}

// Challenge is a pending OTP.
type Challenge struct {
	ID        string
	CodeMAC   []byte // HMAC(pepper, id ‖ code); the code itself is never stored
	PhoneBidx []byte
	PhoneEnc  []byte // sealed E.164, to create the user on first sign-in
	Role      string
	DeviceID  string
	// Attestation verdict sent with StartOtp.
	Attestation string
	Lang        string
	Attempts    int
	Channel     string
	SentAt      time.Time
	ExpiresAt   time.Time
}

// OTPOutcome is the result of one answer.
type OTPOutcome int

const (
	OTPAccepted     OTPOutcome = iota
	OTPWrong                   // count the attempt
	OTPWrongAndLock            // count it and lock the phone (IDN-P-02 reached)
	OTPExpired
)

// Answer judges one OTP answer; match is the constant-time comparison of the MACs.
func (c Challenge) Answer(match bool, deviceID string, p Params, now time.Time) OTPOutcome {
	switch {
	case !now.Before(c.ExpiresAt):
		return OTPExpired
	case match && deviceID == c.DeviceID:
		return OTPAccepted
	case c.Attempts+1 >= p.OTPAttempts:
		return OTPWrongAndLock
	}
	return OTPWrong
}

// Family is one signed-in device session; its refresh tokens rotate within it.
type Family struct {
	ID, UserID, DeviceID string
	CreatedAt, ExpiresAt time.Time
	RevokedAt            time.Time
}

// Refresh is one refresh token, known by its hash.
type Refresh struct {
	Hash      []byte
	FamilyID  string
	IssuedAt  time.Time
	UsedAt    time.Time
	ExpiresAt time.Time
}

// RefreshDecision is what to do with a presented refresh token.
type RefreshDecision int

const (
	Rotate      RefreshDecision = iota // mark used, issue the next one
	ReplayRetry                        // the same request again: answer from the retry cache
	Reuse                              // a used token from elsewhere: revoke the family (REFRESH_REUSED)
	Revoked                            // SESSION_REVOKED
	Expired                            // REFRESH_EXPIRED
)

// DecideRefresh applies identity TSD §5.3. cached says the retry cache holds an answer
// for this family and request_id from the same device. A device mismatch is treated as
// reuse: a stolen token presented from another device.
func DecideRefresh(t Refresh, f Family, deviceID string, cached bool, now time.Time) RefreshDecision {
	switch {
	case !f.RevokedAt.IsZero():
		return Revoked
	case deviceID != f.DeviceID:
		return Reuse
	case !t.UsedAt.IsZero() && cached:
		return ReplayRetry
	case !t.UsedAt.IsZero():
		return Reuse
	case !now.Before(t.ExpiresAt) || !now.Before(f.ExpiresAt):
		return Expired
	}
	return Rotate
}
