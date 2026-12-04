// Package hub holds the device streams of one gateway pod (gateway TSD §3.5): at most one
// live stream per user, identified by its epoch from the connection registry. Delivery is
// non-blocking: a stream that cannot take a frame is closed, and the app catches up from the
// inbox and Sync() when it reconnects.
package hub

import (
	"math/rand/v2"
	"sync"
	"time"

	devicev1 "github.com/h2a26/go/gen/rh/device/v1"
)

// Buffer is how many frames a stream may have queued before it counts as stuck.
const Buffer = 64

// Close reasons.
const (
	ReasonReplaced = "replaced"     // a newer stream of the user took over
	ReasonSlow     = "slow"         // frames piled up: the app is not reading
	ReasonDrain    = "drain"        // the pod is shutting down
	ReasonRevoked  = "revoked"      // identity revoked the session
	ReasonLifetime = "lifetime"     // maximum stream lifetime reached
	ReasonExpired  = "token_expiry" // the access token ran out
)

// Closed tells a stream why it must end, with a reconnect hint for drains.
type Closed struct {
	Reason         string
	ReconnectAfter time.Duration
}

// Stream is one user's subscription on this pod.
type Stream struct {
	User   string
	Epoch  uint64
	SID    string // the token's session, for revocations
	Frames chan *devicev1.DeviceEnvelope
	Done   chan Closed // receives once, then the stream ends

	once sync.Once
}

func (s *Stream) close(c Closed) {
	s.once.Do(func() { s.Done <- c })
}

// Hub is the pod's streams.
type Hub struct {
	mu       sync.Mutex
	streams  map[string]*Stream
	draining bool
}

// New is an empty hub.
func New() *Hub { return &Hub{streams: map[string]*Stream{}} }

// Add registers a stream, closing an older one of the same user on this pod. It returns
// false when the pod is draining or already holds a newer stream of the user.
func (h *Hub) Add(user, sid string, epoch uint64) (*Stream, bool) {
	s := &Stream{User: user, Epoch: epoch, SID: sid, Frames: make(chan *devicev1.DeviceEnvelope, Buffer), Done: make(chan Closed, 1)}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.draining {
		return nil, false
	}
	if old := h.streams[user]; old != nil {
		if old.Epoch > epoch {
			return nil, false
		}
		old.close(Closed{Reason: ReasonReplaced})
	}
	h.streams[user] = s
	return s, true
}

// Remove forgets a stream that ended.
func (h *Hub) Remove(s *Stream) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.streams[s.User] == s {
		delete(h.streams, s.User)
	}
}

// Deliver queues a frame on the user's stream if it is the given epoch (0: any).
func (h *Hub) Deliver(user string, epoch uint64, e *devicev1.DeviceEnvelope) bool {
	h.mu.Lock()
	s := h.streams[user]
	h.mu.Unlock()
	if s == nil || (epoch != 0 && s.Epoch != epoch) {
		return false
	}
	select {
	case s.Frames <- e:
		return true
	default:
		s.close(Closed{Reason: ReasonSlow})
		return false
	}
}

// Disconnect closes the user's stream if it is older than epoch.
func (h *Hub) Disconnect(user string, epoch uint64, reason string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.streams[user]; s != nil && s.Epoch < epoch {
		s.close(Closed{Reason: reason})
		return true
	}
	return false
}

// Revoke closes the user's streams of session sid, or all of the user's when sid is "".
func (h *Hub) Revoke(user, sid string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.streams[user]; s != nil && (sid == "" || s.SID == sid) {
		s.close(Closed{Reason: ReasonRevoked})
		return true
	}
	return false
}

// Drain refuses new streams and closes every stream with a reconnect hint spread uniformly
// over [0, spread), so the apps do not all reconnect at once (gateway TSD §3.8).
func (h *Hub) Drain(spread time.Duration) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.draining = true
	for _, s := range h.streams {
		var hint time.Duration
		if spread > 0 {
			hint = time.Duration(rand.Int64N(int64(spread)))
		}
		s.close(Closed{Reason: ReasonDrain, ReconnectAfter: hint})
	}
	return len(h.streams)
}

// Len is the number of live streams.
func (h *Hub) Len() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.streams)
}
