package app

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	identityv1 "github.com/h2a26/go/gen/rh/identity/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/clock"
	"github.com/h2a26/go/internal/obs"
	"github.com/h2a26/go/internal/params"
	"github.com/h2a26/go/services/identity/internal/domain"
)

// Topics (identity TSD §4).
const (
	TopicAccounts = "identity.account.lifecycle.v1"
	TopicSessions = "identity.session.revoked.v1"
)

// Deps are the service's collaborators.
type Deps struct {
	Store  Store
	Edge   Edge
	Crypto Crypto
	Signer Signer
	Sender Sender
	Codes  Codes
	Clock  clock.Clock
	// Params are used when ParamSet is nil (tests); ParamSet holds the active version.
	Params   domain.Params
	ParamSet *params.Set[domain.Params]
	// Issuer is the iss claim.
	Issuer string
}

// Service implements the identity use cases.
type Service struct{ Deps }

// New returns the service.
func New(d Deps) *Service {
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	return &Service{d}
}

// params is the active parameter version (ADR-0018).
func (s *Service) params() domain.Params {
	if s.ParamSet != nil {
		return s.ParamSet.Value()
	}
	return s.Params
}

// Session is what a successful sign-in or refresh returns.
type Session struct {
	UserID, SessionID string
	Access            string
	AccessExpires     time.Time
	Refresh           string
	RefreshExpires    time.Time
	NewUser           bool
	DeviceConfirmed   bool
}

// StartOtp is the StartOtp request.
type StartOtp struct {
	Phone, Role, DeviceID, Attestation, ChannelPref, Lang string
	// ClientIP is the app's address as the BFF saw it; empty when unknown.
	ClientIP string
}

// Challenge is StartOtp's answer.
type Challenge struct {
	ID, Channel            string
	ExpiresAt, ResendAfter time.Time
}

// StartOtp runs the abuse checks and sends a code (identity TSD §5.1): per phone, device,
// client network and number prefix (IDN-P-03). Risk scoring is not built yet.
func (s *Service) StartOtp(ctx context.Context, r StartOtp) (Challenge, error) {
	p := s.params() // one version for the whole decision
	if r.Role != domain.Rider && r.Role != domain.Driver {
		return Challenge{}, apperr.New(apperr.Invalid, "", "role must be RIDER or DRIVER")
	}
	if r.DeviceID == "" {
		return Challenge{}, apperr.New(apperr.Invalid, "", "device_id is required")
	}
	phone, err := domain.NormalizePhone(r.Phone)
	if err != nil {
		return Challenge{}, err
	}
	bidx := s.Crypto.PhoneIndex(phone)
	if locked, err := s.Edge.Locked(ctx, bidx); err != nil || locked {
		return Challenge{}, lockedOr(err)
	}
	b64 := base64.RawURLEncoding
	type limit struct {
		dim, key string
		limit    int
	}
	limits := []limit{{"phone", "rl:otp:phone:" + b64.EncodeToString(bidx), p.OTPPerPhoneHour},
		{"device", "rl:otp:device:" + r.DeviceID, p.OTPPerDeviceHour},
		{"prefix", "rl:otp:prefix:" + domain.NumberPrefix(phone), p.OTPPerPrefixHour}}
	if n := domain.IPNetwork(r.ClientIP); n != "" {
		limits = append(limits, limit{"ip", "rl:otp:ip:" + n, p.OTPPerIPHour})
	}
	for _, l := range limits {
		ok, err := s.Edge.Allow(ctx, l.key, l.limit, time.Hour)
		if err != nil {
			return Challenge{}, err
		}
		if !ok && l.dim == "prefix" {
			// A number range asking for codes fast is the SMS-pumping signature (threat
			// model TM-02). IDN-P-03 makes it an alarm, not a refusal: a busy carrier
			// range is legitimate, and risk scoring decides.
			slog.WarnContext(ctx, "OTP prefix velocity exceeded", "prefix_limit", l.limit)
			continue
		}
		if !ok {
			return Challenge{}, apperr.New(apperr.FailedPrecondition, domain.ReasonOTPRateLimited, "too many codes requested; try later")
		}
	}
	channel := "SMS"
	if strings.EqualFold(r.ChannelPref, "WHATSAPP") || r.Attestation == "FAILED" { // pumping targets SMS
		channel = "WHATSAPP"
	}
	code, err := s.Codes.New()
	if err != nil {
		return Challenge{}, err
	}
	now := s.Clock.Now()
	id := uuid.NewString()
	enc, err := s.Crypto.Seal([]byte(phone), "phone")
	if err != nil {
		return Challenge{}, err
	}
	c := domain.Challenge{ID: id, CodeMAC: s.Crypto.OTPMAC(id, code), PhoneBidx: bidx, PhoneEnc: enc,
		PhoneRange: domain.NumberPrefix(phone), Role: r.Role,
		DeviceID: r.DeviceID, Attestation: verdict(r.Attestation), Lang: r.Lang, Channel: channel, SentAt: now,
		ExpiresAt: now.Add(p.OTPValidity)}
	if err := s.Edge.SaveChallenge(ctx, c, p.OTPValidity); err != nil {
		return Challenge{}, err
	}
	if err := s.Sender.SendOTP(ctx, phone, code, channel, r.Lang); err != nil {
		return Challenge{}, apperr.Wrap(apperr.Unavailable, "", err)
	}
	slog.InfoContext(ctx, "otp sent", "channel", channel, "role", r.Role)
	return Challenge{ID: id, Channel: channel, ExpiresAt: c.ExpiresAt, ResendAfter: now.Add(p.ResendAfter)}, nil
}

func lockedOr(err error) error {
	if err != nil {
		return err
	}
	return apperr.New(apperr.FailedPrecondition, domain.ReasonOTPLocked, "too many wrong codes; try again later")
}

func verdict(v string) string {
	switch v {
	case "PASSED", "FAILED":
		return v
	}
	return "UNKNOWN"
}

// VerifyOtp is the VerifyOtp request.
type VerifyOtp struct {
	ChallengeID, Code, DeviceID string
	Device                      Device
}

// VerifyOtp signs in (identity TSD §5.2): creates the user on first sign-in, records the
// device and opens a token family. A driver on a device that liveness has not confirmed
// gets a token with dev_ok=false (§5.4).
func (s *Service) VerifyOtp(ctx context.Context, r VerifyOtp) (Session, error) {
	p := s.params() // one version for the whole decision
	c, ok, err := s.Edge.Challenge(ctx, r.ChallengeID)
	if err != nil {
		return Session{}, err
	}
	if !ok || c.Purpose != "" { // a step-up code never signs in
		return Session{}, apperr.New(apperr.FailedPrecondition, domain.ReasonOTPExpired, "code expired; request a new one")
	}
	if locked, err := s.Edge.Locked(ctx, c.PhoneBidx); err != nil || locked {
		return Session{}, lockedOr(err)
	}
	now := s.Clock.Now()
	if err := s.answer(ctx, c, r.Code, r.DeviceID, p, now); err != nil {
		return Session{}, err
	}

	var sess Session
	var revoked []string
	err = s.Store.Tx(ctx, func(tx Tx) error {
		revoked = nil
		u, found, err := tx.UserByPhone(ctx, c.PhoneBidx, c.Role)
		if err != nil {
			return err
		}
		created := false
		if !found {
			u, created, err = tx.CreateUser(ctx, User{ID: uuid.NewString(), Role: c.Role, Status: domain.StatusActive, Lang: c.Lang},
				c.PhoneEnc, c.PhoneBidx, now)
			if err != nil {
				return err
			}
		}
		if created {
			if err := tx.Publish(ctx, Event{TopicAccounts, u.ID, &identityv1.AccountCreated{UserId: u.ID, Role: u.Role, AtMs: now.UnixMilli(),
				DeviceId: c.DeviceID, PhoneRange: c.PhoneRange}}); err != nil {
				return err
			}
		} else if u.Status != domain.StatusActive {
			return apperr.New(apperr.PermissionDenied, domain.ReasonAccountLocked, "account is locked; contact support")
		}
		d, known, err := tx.Device(ctx, u.ID, c.DeviceID)
		if err != nil {
			return err
		}
		d.UserID, d.ID = u.ID, c.DeviceID
		d.Platform, d.Model, d.AppVersion = r.Device.Platform, r.Device.Model, r.Device.AppVersion
		d.Attestation, d.AttestedAt = c.Attestation, now
		d.Confirmed = u.Role == domain.Rider || known && d.Confirmed
		if err := tx.UpsertDevice(ctx, d, now); err != nil {
			return err
		}
		// One family per device; riders keep at most IDN-P-06 devices, oldest out.
		active, err := tx.ActiveFamilies(ctx, u.ID)
		if err != nil {
			return err
		}
		keep := active[:0]
		for _, f := range active {
			if f.DeviceID == d.ID {
				revoked = append(revoked, f.ID)
				continue
			}
			keep = append(keep, f)
		}
		if u.Role == domain.Rider {
			for len(keep) >= p.MaxRiderDevices {
				revoked, keep = append(revoked, keep[0].ID), keep[1:]
			}
		}
		for _, id := range revoked {
			if err := s.revoke(ctx, tx, u.ID, id, "NEW_SIGN_IN", now); err != nil {
				return err
			}
		}
		f := domain.Family{ID: uuid.NewString(), UserID: u.ID, DeviceID: d.ID, CreatedAt: now, ExpiresAt: now.Add(p.FamilyLifetime)}
		if err := tx.CreateFamily(ctx, f); err != nil {
			return err
		}
		sess, err = s.issue(ctx, tx, u, d, f, nil, now)
		sess.NewUser = created
		return err
	})
	if err != nil {
		return Session{}, err
	}
	s.deny(ctx, sess.UserID, revoked)
	slog.InfoContext(ctx, "signed in", "user_id", sess.UserID, "sid", sess.SessionID, "new_user", sess.NewUser,
		"device_confirmed", sess.DeviceConfirmed)
	return sess, nil
}

// issue writes the family's next refresh token and signs an access token.
func (s *Service) issue(ctx context.Context, tx Tx, u User, d Device, f domain.Family, parent []byte, now time.Time) (Session, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Session{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	h := sha256.Sum256([]byte(token))
	if err := tx.InsertRefresh(ctx, domain.Refresh{Hash: h[:], FamilyID: f.ID, IssuedAt: now, ExpiresAt: f.ExpiresAt}, parent); err != nil {
		return Session{}, err
	}
	exp := now.Add(s.params().AccessTTL)
	attAt := int64(0)
	if !d.AttestedAt.IsZero() {
		attAt = d.AttestedAt.Unix()
	}
	access, err := s.Signer.Sign(ctx, authn.Claims{
		RegisteredClaims: jwt.RegisteredClaims{Issuer: s.Issuer, Subject: u.ID, ID: uuid.NewString(),
			IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(exp)},
		Role: strings.ToLower(u.Role), SID: f.ID, DeviceID: d.ID, ACR: "otp", DevOK: d.Confirmed,
		Att: d.Attestation, AttAt: attAt, TV: 1,
	})
	if err != nil {
		return Session{}, err
	}
	return Session{UserID: u.ID, SessionID: f.ID, Access: access, AccessExpires: exp, Refresh: token,
		RefreshExpires: f.ExpiresAt, DeviceConfirmed: d.Confirmed}, nil
}

// revoke ends one family and tells the gateway to close its streams; the deny-list entry
// is written after commit by deny.
func (s *Service) revoke(ctx context.Context, tx Tx, userID, familyID, reason string, now time.Time) error {
	if err := tx.RevokeFamily(ctx, familyID, reason, now); err != nil {
		return err
	}
	return tx.Publish(ctx, Event{TopicSessions, userID, &identityv1.SessionRevoked{UserId: userID, SessionId: familyID, Reason: reason, AtMs: now.UnixMilli()}})
}

// deny writes revocations to the deny-list. If valkey-edge is down, revoked access
// tokens stay valid until they expire (identity TSD §6); that is logged, not fatal.
func (s *Service) deny(ctx context.Context, userID string, families []string) {
	now := s.Clock.Now() // after the commit: no token of the session is younger
	for _, sid := range families {
		if err := s.Edge.Deny(ctx, userID, sid, now, s.params().DenyTTL()); err != nil {
			slog.WarnContext(ctx, "deny-list write failed; revocation relies on token expiry", "sid", sid, obs.Err(err))
		}
	}
}

// Refresh is the Refresh request.
type Refresh struct {
	Token, DeviceID, RequestID, Attestation string
}

// Refresh rotates a refresh token (identity TSD §5.3). Replaying a used token revokes its
// family, unless it is the same device retrying the same request within 30 s.
func (s *Service) Refresh(ctx context.Context, r Refresh) (Session, error) {
	h := sha256.Sum256([]byte(r.Token))
	now := s.Clock.Now()
	var sess Session
	var reused domain.Family
	err := s.Store.Tx(ctx, func(tx Tx) error {
		t, f, ok, err := tx.LockRefresh(ctx, h[:])
		if err != nil {
			return err
		}
		if !ok {
			return apperr.New(apperr.Unauthenticated, domain.ReasonRefreshExpired, "sign in again")
		}
		var cached []byte
		if r.RequestID != "" && !t.UsedAt.IsZero() {
			if cached, _, err = s.Edge.RetryGet(ctx, f.ID, r.RequestID); err != nil {
				slog.WarnContext(ctx, "retry cache unavailable", obs.Err(err))
			}
		}
		switch domain.DecideRefresh(t, f, r.DeviceID, cached != nil, now) {
		case domain.Expired:
			return apperr.New(apperr.Unauthenticated, domain.ReasonRefreshExpired, "sign in again")
		case domain.Revoked:
			return apperr.New(apperr.Unauthenticated, domain.ReasonSessionRevoked, "session ended")
		case domain.ReplayRetry:
			plain, err := s.Crypto.Open(cached, f.ID+"/"+r.RequestID)
			if err != nil {
				return err
			}
			return json.Unmarshal(plain, &sess)
		case domain.Reuse:
			reused = f
			return s.revoke(ctx, tx, f.UserID, f.ID, domain.ReasonRefreshReused, now)
		}
		u, err := tx.User(ctx, f.UserID)
		if err != nil {
			return err
		}
		if u.Status != domain.StatusActive {
			// Signed in at the moment the account was locked.
			return apperr.New(apperr.PermissionDenied, domain.ReasonAccountLocked, "account is locked; contact support")
		}
		d, _, err := tx.Device(ctx, f.UserID, f.DeviceID)
		if err != nil {
			return err
		}
		if r.Attestation != "" {
			d.Attestation, d.AttestedAt = verdict(r.Attestation), now
			if err := tx.UpsertDevice(ctx, d, now); err != nil {
				return err
			}
		}
		if err := tx.MarkUsed(ctx, h[:], now); err != nil {
			return err
		}
		if sess, err = s.issue(ctx, tx, u, d, f, h[:], now); err != nil {
			return err
		}
		if r.RequestID != "" {
			// Written before commit, so a concurrent retry that waited on the row lock finds it.
			plain, _ := json.Marshal(sess)
			sealed, err := s.Crypto.Seal(plain, f.ID+"/"+r.RequestID)
			if err != nil {
				return err
			}
			if err := s.Edge.RetryPut(ctx, f.ID, r.RequestID, sealed, 30*time.Second); err != nil {
				slog.WarnContext(ctx, "retry cache write failed", obs.Err(err))
			}
		}
		return nil
	})
	if err != nil {
		return Session{}, err
	}
	if reused.ID != "" {
		s.deny(ctx, reused.UserID, []string{reused.ID})
		slog.WarnContext(ctx, "refresh token reuse; session revoked", "user_id", reused.UserID, "sid", reused.ID)
		return Session{}, apperr.New(apperr.Unauthenticated, domain.ReasonRefreshReused, "session ended")
	}
	return sess, nil
}

// answer judges a code and, when it is right, uses the challenge up: once, whoever gets
// there first. The try is counted before the code is looked at, so guesses sent at the
// same moment each spend one of the phone's IDN-P-02 tries.
func (s *Service) answer(ctx context.Context, c domain.Challenge, code, deviceID string, p domain.Params, now time.Time) error {
	expired := apperr.New(apperr.FailedPrecondition, domain.ReasonOTPExpired, "code expired; request a new one")
	locked := apperr.New(apperr.FailedPrecondition, domain.ReasonOTPLocked, "too many wrong codes; try again later")
	n, err := s.Edge.CountAttempt(ctx, c.ID)
	switch {
	case err != nil:
		return err
	case n == 0:
		return expired // used or expired meanwhile
	case n > p.OTPAttempts:
		return locked // the try that reached the limit locks the phone
	}
	c.Attempts = n - 1
	switch c.Answer(hmac.Equal(s.Crypto.OTPMAC(c.ID, code), c.CodeMAC), deviceID, p, now) {
	case domain.OTPExpired:
		return expired
	case domain.OTPWrongAndLock:
		if err := s.Edge.Lock(ctx, c.PhoneBidx, p.OTPLock); err != nil {
			return err
		}
		_, _ = s.Edge.ConsumeChallenge(ctx, c.ID)
		return locked
	case domain.OTPWrong:
		return apperr.New(apperr.Invalid, domain.ReasonOTPInvalid, "wrong code")
	}
	first, err := s.Edge.ConsumeChallenge(ctx, c.ID)
	if err == nil && !first {
		err = apperr.New(apperr.FailedPrecondition, domain.ReasonOTPExpired, "code already used")
	}
	return err
}

// Logout revokes the caller's session. With a user token, only its own session.
func (s *Service) Logout(ctx context.Context, sessionID string) error {
	if c := authn.FromContext(ctx); c != nil && c.SID != sessionID {
		return apperr.New(apperr.NotFound, "", "session not found")
	}
	now := s.Clock.Now()
	var userID string
	err := s.Store.Tx(ctx, func(tx Tx) error {
		f, ok, err := tx.Family(ctx, sessionID)
		if err != nil || !ok || !f.RevokedAt.IsZero() {
			return err
		}
		userID = f.UserID
		return s.revoke(ctx, tx, f.UserID, f.ID, "LOGOUT", now)
	})
	if err == nil && userID != "" {
		s.deny(ctx, userID, []string{sessionID})
	}
	return err
}

// ConfirmDevice marks a driver's device confirmed after liveness and revokes the driver's
// sessions on every other device: one active device (identity TSD §5.4, DRV-BR-04).
func (s *Service) ConfirmDevice(ctx context.Context, driverID, deviceID string) error {
	now := s.Clock.Now()
	var revoked []string
	err := s.Store.Tx(ctx, func(tx Tx) error {
		revoked = nil
		ok, err := tx.ConfirmDevice(ctx, driverID, deviceID)
		if err != nil {
			return err
		}
		if !ok {
			return apperr.New(apperr.NotFound, domain.ReasonDeviceNotFound, "device not found for driver")
		}
		active, err := tx.ActiveFamilies(ctx, driverID)
		if err != nil {
			return err
		}
		for _, f := range active {
			if f.DeviceID != deviceID {
				revoked = append(revoked, f.ID)
				if err := s.revoke(ctx, tx, driverID, f.ID, "OTHER_DEVICE_CONFIRMED", now); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil {
		s.deny(ctx, driverID, revoked)
	}
	return err
}

// RevokeSessions ends every session of a user; lock also blocks new sign-in.
func (s *Service) RevokeSessions(ctx context.Context, userID, reason string, lock bool) (int, error) {
	now := s.Clock.Now()
	n := 0
	err := s.Store.Tx(ctx, func(tx Tx) error {
		active, err := tx.ActiveFamilies(ctx, userID)
		if err != nil {
			return err
		}
		n = len(active)
		for _, f := range active {
			if err := tx.RevokeFamily(ctx, f.ID, reason, now); err != nil {
				return err
			}
		}
		ev := []Event{{TopicSessions, userID, &identityv1.SessionRevoked{UserId: userID, Reason: reason, AtMs: now.UnixMilli()}}}
		if lock {
			if err := tx.LockUser(ctx, userID); err != nil {
				return err
			}
			ev = append(ev, Event{TopicAccounts, userID, &identityv1.AccountLocked{UserId: userID, Reason: reason, AtMs: now.UnixMilli()}})
		}
		return tx.Publish(ctx, ev...)
	})
	if err != nil {
		return 0, err
	}
	if derr := s.Edge.Deny(ctx, userID, "", s.Clock.Now(), s.params().DenyTTL()); derr != nil {
		slog.WarnContext(ctx, "deny-list write failed; revocation relies on token expiry", "user_id", userID, obs.Err(derr))
	}
	return n, nil
}
