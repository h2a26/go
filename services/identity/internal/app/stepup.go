package app

import (
	"context"
	"crypto/hmac"
	"encoding/base64"
	"log/slog"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/services/identity/internal/domain"
)

// StepUpToken is CompleteStepUp's answer: a short-lived access token for one purpose.
type StepUpToken struct {
	Access    string
	ExpiresAt time.Time
	Purpose   string
}

// caller is the signed-in user the BFF forwarded; step-up is never anonymous.
func caller(ctx context.Context) (*authn.Claims, error) {
	c := authn.FromContext(ctx)
	if c == nil || c.Subject == "" || c.SID == "" {
		return nil, apperr.New(apperr.Unauthenticated, "", "a signed-in user token is required")
	}
	return c, nil
}

// StartStepUp sends a fresh code to the account's own phone (identity TSD §5.5), with the
// sign-in limits per phone and the same lock.
func (s *Service) StartStepUp(ctx context.Context, purpose, lang string) (Challenge, error) {
	p := s.params()
	cl, err := caller(ctx)
	if err != nil {
		return Challenge{}, err
	}
	if !domain.StepUpPurposes[purpose] {
		return Challenge{}, apperr.New(apperr.Invalid, "", "unknown step-up purpose")
	}
	var u User
	var enc, bidx []byte
	err = s.Store.Tx(ctx, func(tx Tx) error {
		if err := openSession(ctx, tx, cl); err != nil {
			return err
		}
		var err error
		if u, err = tx.User(ctx, cl.Subject); err != nil {
			return err
		}
		enc, bidx, err = tx.UserPhone(ctx, cl.Subject)
		return err
	})
	if err != nil {
		return Challenge{}, err
	}
	if u.Status != domain.StatusActive {
		return Challenge{}, apperr.New(apperr.PermissionDenied, domain.ReasonAccountLocked, "account is locked; contact support")
	}
	if locked, err := s.Edge.Locked(ctx, bidx); err != nil || locked {
		return Challenge{}, lockedOr(err)
	}
	if ok, err := s.Edge.Allow(ctx, "rl:otp:phone:"+base64.RawURLEncoding.EncodeToString(bidx), p.OTPPerPhoneHour, time.Hour); err != nil {
		return Challenge{}, err
	} else if !ok {
		return Challenge{}, apperr.New(apperr.FailedPrecondition, domain.ReasonOTPRateLimited, "too many codes requested; try later")
	}
	phone, err := s.Crypto.Open(enc, "phone")
	if err != nil {
		return Challenge{}, err
	}
	code, err := s.Codes.New()
	if err != nil {
		return Challenge{}, err
	}
	if lang == "" {
		lang = u.Lang
	}
	now := s.Clock.Now()
	id := uuid.NewString()
	c := domain.Challenge{ID: id, CodeMAC: s.Crypto.OTPMAC(id, code), PhoneBidx: bidx, Role: u.Role, DeviceID: cl.DeviceID,
		Lang: lang, Channel: "SMS", SentAt: now, ExpiresAt: now.Add(p.OTPValidity),
		Purpose: purpose, UserID: cl.Subject, SID: cl.SID}
	if err := s.Edge.SaveChallenge(ctx, c, p.OTPValidity); err != nil {
		return Challenge{}, err
	}
	if err := s.Sender.SendOTP(ctx, string(phone), code, c.Channel, lang); err != nil {
		return Challenge{}, apperr.Wrap(apperr.Unavailable, "", err)
	}
	slog.InfoContext(ctx, "step-up code sent", "user_id", cl.Subject, "purpose", purpose)
	return Challenge{ID: id, Channel: c.Channel, ExpiresAt: c.ExpiresAt, ResendAfter: now.Add(p.ResendAfter)}, nil
}

// CompleteStepUp checks the code and signs a token like the session's, with acr=step_up,
// the purpose and the IDN-P-07 lifetime.
func (s *Service) CompleteStepUp(ctx context.Context, challengeID, code string) (StepUpToken, error) {
	p := s.params()
	cl, err := caller(ctx)
	if err != nil {
		return StepUpToken{}, err
	}
	c, ok, err := s.Edge.Challenge(ctx, challengeID)
	if err != nil {
		return StepUpToken{}, err
	}
	// A sign-in challenge, or another user's or session's, is as good as unknown.
	if !ok || c.Purpose == "" || c.UserID != cl.Subject || c.SID != cl.SID {
		return StepUpToken{}, apperr.New(apperr.FailedPrecondition, domain.ReasonOTPExpired, "code expired; request a new one")
	}
	if locked, err := s.Edge.Locked(ctx, c.PhoneBidx); err != nil || locked {
		return StepUpToken{}, lockedOr(err)
	}
	now := s.Clock.Now()
	switch c.Answer(hmac.Equal(s.Crypto.OTPMAC(c.ID, code), c.CodeMAC), cl.DeviceID, p, now) {
	case domain.OTPExpired:
		return StepUpToken{}, apperr.New(apperr.FailedPrecondition, domain.ReasonOTPExpired, "code expired; request a new one")
	case domain.OTPWrongAndLock:
		_, _ = s.Edge.ConsumeChallenge(ctx, c.ID)
		if err := s.Edge.Lock(ctx, c.PhoneBidx, p.OTPLock); err != nil {
			return StepUpToken{}, err
		}
		return StepUpToken{}, apperr.New(apperr.FailedPrecondition, domain.ReasonOTPLocked, "too many wrong codes; try again later")
	case domain.OTPWrong:
		if err := s.Edge.CountAttempt(ctx, c.ID); err != nil {
			return StepUpToken{}, err
		}
		return StepUpToken{}, apperr.New(apperr.Invalid, domain.ReasonOTPInvalid, "wrong code")
	}
	if first, err := s.Edge.ConsumeChallenge(ctx, c.ID); err != nil || !first {
		if err == nil {
			err = apperr.New(apperr.FailedPrecondition, domain.ReasonOTPExpired, "code already used")
		}
		return StepUpToken{}, err
	}
	var u User
	var d Device
	err = s.Store.Tx(ctx, func(tx Tx) error {
		if err := openSession(ctx, tx, cl); err != nil {
			return err
		}
		var err error
		if u, err = tx.User(ctx, cl.Subject); err != nil {
			return err
		}
		d, _, err = tx.Device(ctx, cl.Subject, cl.DeviceID)
		return err
	})
	if err != nil {
		return StepUpToken{}, err
	}
	if u.Status != domain.StatusActive {
		return StepUpToken{}, apperr.New(apperr.PermissionDenied, domain.ReasonAccountLocked, "account is locked; contact support")
	}
	exp := now.Add(p.StepUp())
	attAt := int64(0)
	if !d.AttestedAt.IsZero() {
		attAt = d.AttestedAt.Unix()
	}
	tok, err := s.Signer.Sign(ctx, authn.Claims{
		RegisteredClaims: jwt.RegisteredClaims{Issuer: s.Issuer, Subject: u.ID, ID: uuid.NewString(),
			IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(exp)},
		Role: strings.ToLower(u.Role), SID: cl.SID, DeviceID: cl.DeviceID, City: cl.City, ACR: "step_up", Purpose: c.Purpose,
		DevOK: d.Confirmed, Att: d.Attestation, AttAt: attAt, TV: 1,
	})
	if err != nil {
		return StepUpToken{}, err
	}
	slog.InfoContext(ctx, "stepped up", "user_id", u.ID, "purpose", c.Purpose)
	return StepUpToken{Access: tok, ExpiresAt: exp, Purpose: c.Purpose}, nil
}

// openSession refuses a token whose session has since been revoked or has expired.
func openSession(ctx context.Context, tx Tx, cl *authn.Claims) error {
	f, ok, err := tx.Family(ctx, cl.SID)
	if err != nil {
		return err
	}
	if !ok || f.UserID != cl.Subject || !f.RevokedAt.IsZero() {
		return apperr.New(apperr.Unauthenticated, domain.ReasonSessionRevoked, "session ended; sign in again")
	}
	return nil
}
