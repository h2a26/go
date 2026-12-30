package router

import (
	"time"

	"google.golang.org/protobuf/proto"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
	tripv1 "github.com/h2a26/go/gen/rh/trip/v1"
)

// Policy is how one envelope type is kept and delivered (gateway TSD §4.1).
type Policy struct {
	// MustSee keeps the envelope in the inbox until acked or expired, even when the producer
	// did not ask for it.
	MustSee bool
	// TTL caps the envelope's expiry, counted from its server time.
	TTL time.Duration
	// Collapse names the collapse key when the producer left it empty ("" for none).
	Collapse func(payload []byte) string
	// Wake says whether an offline or unresponsive user gets a wake-up push for this envelope.
	Wake func(payload []byte) bool
	// High marks wake-ups that must use high-priority push (offers).
	High bool
}

func always([]byte) bool { return true }
func never([]byte) bool  { return false }

func offerKey(b []byte) string {
	// OfferCreated and OfferWithdrawn share the offer_id field number, so one decode serves both;
	// a withdrawal replaces its offer in the inbox.
	var o devicev1.OfferWithdrawn
	if proto.Unmarshal(b, &o) != nil || o.GetOfferId() == "" {
		return ""
	}
	return "offer:" + o.GetOfferId()
}

func tripUpdate(b []byte) *tripv1.TripUpdated {
	var t tripv1.TripUpdated
	if proto.Unmarshal(b, &t) != nil {
		return nil
	}
	return &t
}

// Policies by envelope type. Notice wakes by default; the per-notice switch arrives with the
// notification service.
var Policies = map[string]Policy{
	"OfferCreated":   {MustSee: true, TTL: 2 * time.Minute, Collapse: offerKey, Wake: always, High: true},
	"OfferWithdrawn": {MustSee: true, TTL: time.Minute, Collapse: offerKey, Wake: never},
	"TripUpdated": {MustSee: true, TTL: 10 * time.Minute, Collapse: func(b []byte) string {
		if t := tripUpdate(b); t != nil && t.GetTripId() != "" {
			return "trip:" + t.GetTripId()
		}
		return ""
	}, Wake: func(b []byte) bool {
		t := tripUpdate(b)
		if t == nil {
			return false
		}
		switch t.GetState() {
		case "DRIVER_ASSIGNED", "DRIVER_ARRIVED", "CANCELLED":
			return true
		}
		return false
	}},
	"DriverPosition": {TTL: 10 * time.Second, Wake: never},
	"ShiftEnded":     {MustSee: true, TTL: 10 * time.Minute, Collapse: func([]byte) string { return "shift" }, Wake: never},
	"Notice":         {MustSee: true, TTL: 24 * time.Hour, Wake: always},
	"ChatMessage":    {MustSee: true, TTL: time.Hour, Wake: always},
}

// unknown types are delivered as the producer asks, never wake anyone, and live at most a day.
var unknown = Policy{TTL: 24 * time.Hour, Wake: never}

// PolicyFor returns the policy of an envelope type.
func PolicyFor(typ string) Policy {
	if p, ok := Policies[typ]; ok {
		return p
	}
	return unknown
}
