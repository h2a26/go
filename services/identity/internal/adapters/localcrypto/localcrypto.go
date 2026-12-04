// Package localcrypto adapts internal/fieldcrypt's local keys to identity's Crypto port.
// Production uses KMS envelope encryption for Seal/Open and KMS-held peppers for the MACs;
// this adapter exists for local development and tests.
package localcrypto

import (
	"github.com/h2a26/go/internal/fieldcrypt"
	"github.com/h2a26/go/services/identity/internal/app"
)

// Crypto is the app.Crypto on local keys.
type Crypto struct{ *fieldcrypt.Local }

var _ app.Crypto = Crypto{}

// New derives identity's keys from secret (at least 32 bytes).
func New(secret []byte) (Crypto, error) {
	l, err := fieldcrypt.NewLocal("identity", secret)
	return Crypto{l}, err
}

// PhoneIndex implements app.Crypto: the blind index of an E.164 number.
func (c Crypto) PhoneIndex(e164 string) []byte { return c.Index("phone-bidx", e164) }

// OTPMAC implements app.Crypto.
func (c Crypto) OTPMAC(challengeID, code string) []byte { return c.Index("otp", challengeID, code) }
