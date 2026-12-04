// Package devvendor holds local stand-ins for driver-supply's external checks: the
// selfie-liveness vendor and trust-safety's CheckRisk. main refuses them outside ENV=local.
package devvendor

import (
	"context"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/h2a26/go/services/driver-supply/internal/app"
)

// Liveness modes.
const (
	Pass     = "pass"
	Mismatch = "mismatch"
	Down     = "down"
)

// Liveness answers with a fixed outcome per mode, settable while running (tests flip it).
type Liveness struct {
	mu   sync.Mutex
	mode string
}

var _ app.LivenessVendor = (*Liveness)(nil)

// NewLiveness returns a vendor in mode (pass when empty).
func NewLiveness(mode string) *Liveness {
	l := &Liveness{}
	l.Set(mode)
	return l
}

// Set changes the mode.
func (l *Liveness) Set(mode string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if mode == "" {
		mode = Pass
	}
	l.mode = mode
}

func (l *Liveness) get() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.mode
}

// Start implements app.LivenessVendor; the reference records the mode at start.
func (l *Liveness) Start(_ context.Context, _, _ string) (string, string, error) {
	m := l.get()
	if m == Down {
		return "", "", app.ErrVendorDown
	}
	return m + ":" + uuid.NewString(), "dev-sdk-token", nil
}

// Result implements app.LivenessVendor.
func (l *Liveness) Result(_ context.Context, ref string) (bool, bool, float64, error) {
	if l.get() == Down {
		return false, false, 0, app.ErrVendorDown
	}
	if strings.HasPrefix(ref, Mismatch+":") {
		return false, true, 0.12, nil
	}
	return true, false, 0.98, nil
}

// Up implements app.LivenessVendor.
func (l *Liveness) Up(context.Context) bool { return l.get() != Down }

// AllowRisk allows everyone; the real CheckRisk client comes with trust-safety.
type AllowRisk struct{}

var _ app.Risk = AllowRisk{}

// CheckGoOnline implements app.Risk.
func (AllowRisk) CheckGoOnline(context.Context, string, string) (bool, error) { return true, nil }
