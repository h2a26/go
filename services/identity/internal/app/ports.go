// Package app holds identity's use cases: OTP sign-in, refresh rotation with reuse
// detection, logout, device confirmation and revocation (identity TSD §5). Durable state
// is in PostgreSQL (Store); OTP state, rate limits, the retry cache and the deny-list are
// in valkey-edge (Edge).
package app

import (
	"context"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/services/identity/internal/domain"
)

// User is an account.
type User struct {
	ID, Role, Status, Lang string
}

// Device is a user's device.
type Device struct {
	UserID, ID, Platform, Model, AppVersion string
	Attestation                             string // PASSED | FAILED | UNKNOWN
	AttestedAt                              time.Time
	Confirmed                               bool
}

// Store opens transactions on the accounts database.
type Store interface {
	Tx(ctx context.Context, fn func(Tx) error) error
}

// Tx is the work one use case does atomically.
type Tx interface {
	UserByPhone(ctx context.Context, bidx []byte, role string) (User, bool, error)
	User(ctx context.Context, id string) (User, error)
	// UserPhone is the user's sealed phone number and its blind index.
	UserPhone(ctx context.Context, id string) (enc, bidx []byte, _ error)
	// CreateUser inserts u, or returns the user a concurrent sign-in created (created false).
	CreateUser(ctx context.Context, u User, phoneEnc, bidx []byte, now time.Time) (_ User, created bool, _ error)
	LockUser(ctx context.Context, id string) error
	// Name is the user's sealed name; nil when they have not given one.
	Name(ctx context.Context, userID string) ([]byte, error)
	SetName(ctx context.Context, userID string, enc []byte, now time.Time) error

	Device(ctx context.Context, userID, deviceID string) (Device, bool, error)
	UpsertDevice(ctx context.Context, d Device, now time.Time) error
	ConfirmDevice(ctx context.Context, userID, deviceID string) (bool, error)

	CreateFamily(ctx context.Context, f domain.Family) error
	Family(ctx context.Context, id string) (domain.Family, bool, error)
	// ActiveFamilies lists the user's unrevoked families, oldest first, locked.
	ActiveFamilies(ctx context.Context, userID string) ([]domain.Family, error)
	RevokeFamily(ctx context.Context, id, reason string, now time.Time) error

	InsertRefresh(ctx context.Context, r domain.Refresh, parent []byte) error
	// LockRefresh reads a token and its family, locking the token row.
	LockRefresh(ctx context.Context, hash []byte) (domain.Refresh, domain.Family, bool, error)
	MarkUsed(ctx context.Context, hash []byte, now time.Time) error

	Publish(ctx context.Context, events ...Event) error
}

// Event is one outbox message.
type Event struct {
	Topic, Key string
	Payload    proto.Message
}

// Edge is valkey-edge.
type Edge interface {
	SaveChallenge(ctx context.Context, c domain.Challenge, ttl time.Duration) error
	Challenge(ctx context.Context, id string) (domain.Challenge, bool, error)
	// CountAttempt counts one try at a challenge and returns how many there have been; 0
	// when the challenge is gone.
	CountAttempt(ctx context.Context, id string) (int, error)
	// ConsumeChallenge deletes the challenge; false when another request consumed it first.
	ConsumeChallenge(ctx context.Context, id string) (bool, error)
	Locked(ctx context.Context, bidx []byte) (bool, error)
	Lock(ctx context.Context, bidx []byte, ttl time.Duration) error
	// Allow counts one event against limit per window for key.
	Allow(ctx context.Context, key string, limit int, window time.Duration) (bool, error)
	RetryGet(ctx context.Context, familyID, requestID string) ([]byte, bool, error)
	RetryPut(ctx context.Context, familyID, requestID string, sealed []byte, ttl time.Duration) error
	// Deny records a revocation for a user (sid empty) or one session.
	Deny(ctx context.Context, userID, sid string, at time.Time, ttl time.Duration) error
}

// Crypto is field encryption (KMS in production) and the peppered MACs.
type Crypto interface {
	PhoneIndex(e164 string) []byte
	OTPMAC(challengeID, code string) []byte
	Seal(plain []byte, aad string) ([]byte, error)
	Open(sealed []byte, aad string) ([]byte, error)
}

// Signer signs access tokens with the active key.
type Signer interface {
	Sign(ctx context.Context, c authn.Claims) (string, error)
}

// Sender delivers an OTP (notification's OTP lane in production).
type Sender interface {
	SendOTP(ctx context.Context, phoneE164, code, channel, lang string) error
}

// Codes makes OTP codes.
type Codes interface{ New() (string, error) }
