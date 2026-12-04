package domain

import "time"

// Offer states (dispatch TSD §4).
const (
	OfferOffered   = "OFFERED"
	OfferAccepting = "ACCEPTING"
	OfferAccepted  = "ACCEPTED"
	OfferDeclined  = "DECLINED"
	OfferExpired   = "EXPIRED"
	OfferWithdrawn = "WITHDRAWN"
)

// Open reports whether an offer in state s still holds its driver.
func Open(s string) bool { return s == OfferOffered || s == OfferAccepting }

// Withdrawal reasons.
const (
	WithdrawJobCancelled    = "JOB_CANCELLED"
	WithdrawNotSearching    = "TRIP_NO_LONGER_SEARCHING"
	WithdrawDriverOffline   = "DRIVER_OFFLINE"
	WithdrawNewSearchRound  = "NEW_SEARCH_ROUND"
	WithdrawExpired         = "EXPIRED" // to the device: the offer it shows is over
	WithdrawAcceptAbandoned = "ACCEPT_NOT_CONFIRMED"
)

// Error reasons (dispatch TSD §3).
const (
	ReasonOfferExpired       = "OFFER_EXPIRED"
	ReasonOfferNotOpen       = "OFFER_NOT_OPEN"
	ReasonNotOfferRecipient  = "NOT_OFFER_RECIPIENT"
	ReasonNotSearching       = "TRIP_NO_LONGER_SEARCHING"
	ReasonOfferNotFound      = "OFFER_NOT_FOUND"
	ReasonJobNotFound        = "JOB_NOT_FOUND"
	ReasonDriverNotAvailable = "DRIVER_NOT_AVAILABLE"
)

// Times of a new offer: it expires at the hard cap until the device acks it (DSP-BR-03).
func (p Params) NewOfferTimes(now time.Time) (hardCap, expires time.Time) {
	hardCap = now.Add(p.HardCap)
	return hardCap, hardCap
}

// ExpiresAfterDelivery is the expiry once delivered: countdown from delivery, never past
// the hard cap. FSD §7: delivered 6 s after creation → 14 s left.
func (p Params) ExpiresAfterDelivery(delivered, hardCap time.Time) time.Time {
	if e := delivered.Add(p.Countdown); e.Before(hardCap) {
		return e
	}
	return hardCap
}

// Closes is when an offer that expires at expires stops accepting: expiry plus grace.
func (p Params) Closes(expires time.Time) time.Time { return expires.Add(p.Grace) }

// AcceptableAt reports whether an accept arriving at now is honoured (DSP-BR-03).
func (p Params) AcceptableAt(expires, now time.Time) bool { return !now.After(p.Closes(expires)) }

// Remaining is the countdown an app shows at now.
func Remaining(expires, now time.Time) time.Duration { return max(expires.Sub(now), 0) }

// Offer is one offer of a job to a driver.
type Offer struct {
	ID            string
	JobID         string
	Round         int32
	RegionID      int32
	DriverID      string
	State         string
	Attempt       int32 // 1 for the round's first offer
	CreatedAt     time.Time
	DeliveredAt   time.Time // zero until the device acks
	HardCapAt     time.Time
	ExpiresAt     time.Time
	AcceptingAt   time.Time
	ClosedAt      time.Time
	Reason        string
	PickupETAS    int
	Score         float64
	ParamsVersion int32
	// LockVer is the driver's state_ver after the offered CAS, for releasing the lock.
	LockVer int64
	// Payload is the OfferCreated the driver was sent, for GetActiveOffer.
	Payload []byte
}
