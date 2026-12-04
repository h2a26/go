// Package devotp is the local stand-in for the notification service's OTP lane: codes are
// random, or one fixed code for local development, and sending is a no-op. The code is
// never logged. main refuses a fixed code outside ENV=local.
package devotp

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"math/big"

	"github.com/h2a26/go/services/identity/internal/app"
)

// Codes makes six-digit codes; Fixed, when set, is used instead.
type Codes struct{ Fixed string }

var _ app.Codes = Codes{}

// New implements app.Codes.
func (c Codes) New() (string, error) {
	if c.Fixed != "" {
		return c.Fixed, nil
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

// Sender records that a code would have been sent.
type Sender struct{}

var _ app.Sender = Sender{}

// SendOTP implements app.Sender.
func (Sender) SendOTP(ctx context.Context, _, _, channel, _ string) error {
	slog.DebugContext(ctx, "otp delivery skipped (local sender)", "channel", channel)
	return nil
}
