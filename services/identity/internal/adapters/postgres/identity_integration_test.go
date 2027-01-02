package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/internal/valkeyx/valkeytest"
	"github.com/h2a26/go/services/identity/internal/adapters/devotp"
	"github.com/h2a26/go/services/identity/internal/adapters/edge"
	"github.com/h2a26/go/services/identity/internal/adapters/grpcapi"
	"github.com/h2a26/go/services/identity/internal/adapters/localcrypto"
	"github.com/h2a26/go/services/identity/internal/adapters/postgres"
	"github.com/h2a26/go/services/identity/internal/app"
	"github.com/h2a26/go/services/identity/internal/domain"
	"github.com/h2a26/go/services/identity/migrations"
)

const (
	issuer = "https://auth.test"
	code   = "246810"
)

type env struct {
	svc      *app.Service
	pool     *pgxpool.Pool
	keys     *postgres.Keys
	verifier *authn.Verifier
}

func setup(t *testing.T) env {
	t.Helper()
	pool := pgtest.Pool(t, migrations.FS)
	vk := valkeytest.Client(t)
	crypto, err := localcrypto.New([]byte("integration-test-secret-0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	keys := &postgres.Keys{Pool: pool, Crypto: crypto}
	ctx := context.Background()
	if err := keys.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := keys.Ensure(ctx); err != nil { // idempotent
		t.Fatal(err)
	}
	doc, err := keys.JWKS(ctx)
	if err != nil {
		t.Fatal(err)
	}
	jwks, _ := json.Marshal(doc)
	svc := app.New(app.Deps{Store: postgres.Store{Pool: pool}, Edge: edge.Edge{Client: vk}, Crypto: crypto, Signer: keys,
		Sender: devotp.Sender{}, Codes: devotp.Codes{Fixed: code}, Params: domain.DefaultParams(), Issuer: issuer})
	return env{svc: svc, pool: pool, keys: keys,
		verifier: &authn.Verifier{Issuer: issuer, Keys: &authn.KeySet{Fallback: jwks}, Deny: authn.ValkeyDeny{Client: vk}}}
}

func phone() string { return fmt.Sprintf("+6012%07d", rand.IntN(10_000_000)) }

func (e env) signIn(t *testing.T, ph, role, device string) app.Session {
	t.Helper()
	ctx := context.Background()
	c, err := e.svc.StartOtp(ctx, app.StartOtp{Phone: ph, Role: role, DeviceID: device, Attestation: "PASSED"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := e.svc.VerifyOtp(ctx, app.VerifyOtp{ChallengeID: c.ID, Code: code, DeviceID: device,
		Device: app.Device{Platform: "ANDROID", Model: "test", AppVersion: "1.0.0"}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func reason(err error) string {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae.Reason
	}
	return fmt.Sprintf("not an apperr: %v", err)
}

func (e env) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSignInRefreshAndReuse(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	ph, dev := phone(), uuid.NewString()

	s1 := e.signIn(t, ph, domain.Rider, dev)
	if !s1.NewUser || !s1.DeviceConfirmed {
		t.Fatalf("first rider sign-in: new_user=%v device_confirmed=%v", s1.NewUser, s1.DeviceConfirmed)
	}
	c, err := e.verifier.Verify(ctx, s1.Access, true)
	if err != nil {
		t.Fatalf("identity's token does not verify: %v", err)
	}
	if c.Subject != s1.UserID || c.SID != s1.SessionID || c.Role != "rider" || c.DeviceID != dev || !c.DevOK || c.Att != "PASSED" {
		t.Fatalf("claims: %+v", c)
	}

	s2, err := e.svc.Refresh(ctx, app.Refresh{Token: s1.Refresh, DeviceID: dev})
	if err != nil {
		t.Fatal(err)
	}
	if s2.Refresh == s1.Refresh || s2.SessionID != s1.SessionID {
		t.Fatal("refresh did not rotate within the family")
	}
	if _, err := e.svc.Refresh(ctx, app.Refresh{Token: s1.Refresh, DeviceID: "other-device"}); reason(err) != domain.ReasonRefreshReused {
		t.Fatalf("token on another device: %v", err)
	}
	// The family is gone: the current token and the access token are refused too.
	if _, err := e.svc.Refresh(ctx, app.Refresh{Token: s2.Refresh, DeviceID: dev}); reason(err) != domain.ReasonSessionRevoked {
		t.Fatalf("refresh after reuse: %v", err)
	}
	if _, err := e.verifier.Verify(ctx, s2.Access, false); reason(err) != authn.ReasonSessionRevoked {
		t.Fatalf("access token after reuse: %v", err)
	}

	// Signing in again finds the same user.
	s3 := e.signIn(t, ph, domain.Rider, dev)
	if s3.NewUser || s3.UserID != s1.UserID {
		t.Fatalf("second sign-in: new_user=%v user=%s want %s", s3.NewUser, s3.UserID, s1.UserID)
	}
	if n := e.count(t, `SELECT count(*) FROM outbox WHERE ce_type = 'rh.identity.v1.AccountCreated'`); n != 1 {
		t.Fatalf("AccountCreated events = %d, want 1", n)
	}
	if n := e.count(t, `SELECT count(*) FROM outbox WHERE ce_type = 'rh.identity.v1.SessionRevoked'`); n != 1 {
		t.Fatalf("SessionRevoked events = %d, want 1", n)
	}
	// A phone number is stored only encrypted and as a blind index.
	if n := e.count(t, `SELECT count(*) FROM users WHERE position($1::bytea in phone_enc) > 0`, []byte(ph[1:])); n != 0 {
		t.Fatal("phone stored in clear")
	}
}

// Clients retry a refresh whose response was lost: the same request_id gets the same
// session, and only one rotation happens.
func TestRefreshRetryIsOneRotation(t *testing.T) {
	e := setup(t)
	dev := uuid.NewString()
	s := e.signIn(t, phone(), domain.Rider, dev)
	const n = 12
	got := make([]app.Session, n)
	errs := parallel(n, func(i int) (err error) {
		got[i], err = e.svc.Refresh(context.Background(), app.Refresh{Token: s.Refresh, DeviceID: dev, RequestID: "req-1"})
		return err
	})
	for i, err := range errs {
		if err != nil {
			t.Fatalf("retry %d: %v", i, err)
		}
		if got[i].Refresh != got[0].Refresh || got[i].Access != got[0].Access {
			t.Fatalf("retry %d got a different session", i)
		}
	}
	if c := e.count(t, `SELECT count(*) FROM refresh_tokens WHERE family_id = $1`, s.SessionID); c != 2 {
		t.Fatalf("refresh tokens = %d, want 2 (one rotation)", c)
	}
	// Without the request id, a replay is reuse.
	if _, err := e.svc.Refresh(context.Background(), app.Refresh{Token: s.Refresh, DeviceID: dev}); reason(err) != domain.ReasonRefreshReused {
		t.Fatalf("replay without request_id: %v", err)
	}
}

func TestWrongCodesLockThePhone(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	ph, dev := phone(), uuid.NewString()
	c, err := e.svc.StartOtp(ctx, app.StartOtp{Phone: ph, Role: domain.Rider, DeviceID: dev})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		_, err := e.svc.VerifyOtp(ctx, app.VerifyOtp{ChallengeID: c.ID, Code: "000000", DeviceID: dev, Device: app.Device{Platform: "IOS"}})
		want := domain.ReasonOTPInvalid
		if i == 5 {
			want = domain.ReasonOTPLocked
		}
		if reason(err) != want {
			t.Fatalf("attempt %d: %v, want %s", i, err, want)
		}
	}
	if _, err := e.svc.StartOtp(ctx, app.StartOtp{Phone: ph, Role: domain.Rider, DeviceID: dev}); reason(err) != domain.ReasonOTPLocked {
		t.Fatalf("start while locked: %v", err)
	}
}

// Guesses sent at the same moment share the five tries (IDN-P-02): none gets a try of its
// own, so the right code among them is not found by sending many at once.
func TestGuessesAtOnceShareTheTries(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	dev := uuid.NewString()
	c, err := e.svc.StartOtp(ctx, app.StartOtp{Phone: phone(), Role: domain.Rider, DeviceID: dev})
	if err != nil {
		t.Fatal(err)
	}
	wrong := 0
	for _, err := range parallel(40, func(int) error {
		_, err := e.svc.VerifyOtp(ctx, app.VerifyOtp{ChallengeID: c.ID, Code: "000000", DeviceID: dev, Device: app.Device{Platform: "IOS"}})
		return err
	}) {
		switch reason(err) {
		case domain.ReasonOTPInvalid:
			wrong++
		case domain.ReasonOTPLocked, domain.ReasonOTPExpired:
		default:
			t.Errorf("guess: %v", err)
		}
	}
	if wrong > 4 {
		t.Fatalf("%d guesses were judged; the fifth locks the phone", wrong+1)
	}
	if _, err := e.svc.VerifyOtp(ctx, app.VerifyOtp{ChallengeID: c.ID, Code: code, DeviceID: dev, Device: app.Device{Platform: "IOS"}}); err == nil {
		t.Fatal("the right code after the limit signed in")
	}
}

func TestOtpRateLimitPerPhone(t *testing.T) {
	e := setup(t)
	ph := phone()
	for i := 1; i <= 6; i++ {
		_, err := e.svc.StartOtp(context.Background(), app.StartOtp{Phone: ph, Role: domain.Driver, DeviceID: uuid.NewString()})
		if i <= 5 && err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if i == 6 && reason(err) != domain.ReasonOTPRateLimited {
			t.Fatalf("request 6: %v", err)
		}
	}
}

// IDN-P-03 per client network: many phones and devices from one /24 are refused after
// 30 an hour; another network is not.
func TestOtpRateLimitPerNetwork(t *testing.T) {
	e := setup(t)
	net := fmt.Sprintf("10.%d.%d", rand.IntN(250), rand.IntN(250))
	for i := 1; i <= 31; i++ {
		_, err := e.svc.StartOtp(context.Background(), app.StartOtp{Phone: phone(), Role: domain.Rider, DeviceID: uuid.NewString(),
			ClientIP: fmt.Sprintf("%s.%d", net, i)})
		if i <= 30 && err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if i == 31 && reason(err) != domain.ReasonOTPRateLimited {
			t.Fatalf("request 31: %v", err)
		}
	}
	if _, err := e.svc.StartOtp(context.Background(), app.StartOtp{Phone: phone(), Role: domain.Rider, DeviceID: uuid.NewString(),
		ClientIP: net + "1.1"}); err != nil {
		t.Fatalf("another network: %v", err)
	}
}

func TestRiderDeviceCap(t *testing.T) {
	e := setup(t)
	ph := phone()
	var first app.Session
	for i := range 4 {
		s := e.signIn(t, ph, domain.Rider, uuid.NewString())
		if i == 0 {
			first = s
		}
	}
	if n := e.count(t, `SELECT count(*) FROM token_families WHERE user_id = $1 AND revoked_at IS NULL`, first.UserID); n != 3 {
		t.Fatalf("active sessions = %d, want 3", n)
	}
	if _, err := e.svc.Refresh(context.Background(), app.Refresh{Token: first.Refresh, DeviceID: "x"}); reason(err) != domain.ReasonSessionRevoked {
		t.Fatalf("oldest device: %v", err)
	}
}

func TestDriverDeviceBinding(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	ph, a, b := phone(), uuid.NewString(), uuid.NewString()

	sa := e.signIn(t, ph, domain.Driver, a)
	if sa.DeviceConfirmed {
		t.Fatal("new driver device must start unconfirmed")
	}
	if c, _ := e.verifier.Verify(ctx, sa.Access, false); c == nil || c.DevOK || c.Role != "driver" {
		t.Fatalf("claims on unconfirmed device: %+v", c)
	}
	if err := e.svc.ConfirmDevice(ctx, sa.UserID, a); err != nil {
		t.Fatal(err)
	}
	sa2, err := e.svc.Refresh(ctx, app.Refresh{Token: sa.Refresh, DeviceID: a})
	if err != nil || !sa2.DeviceConfirmed {
		t.Fatalf("refresh after confirm: confirmed=%v err=%v", sa2.DeviceConfirmed, err)
	}

	sb := e.signIn(t, ph, domain.Driver, b)
	if sb.DeviceConfirmed {
		t.Fatal("second device must start unconfirmed")
	}
	if err := e.svc.ConfirmDevice(ctx, sb.UserID, b); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Refresh(ctx, app.Refresh{Token: sa2.Refresh, DeviceID: a}); reason(err) != domain.ReasonSessionRevoked {
		t.Fatalf("old device after confirming a new one: %v", err)
	}
	if err := e.svc.ConfirmDevice(ctx, sb.UserID, "unknown"); reason(err) != domain.ReasonDeviceNotFound {
		t.Fatalf("unknown device: %v", err)
	}
}

func TestRevokeSessionsAndLock(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	ph, dev := phone(), uuid.NewString()
	s := e.signIn(t, ph, domain.Rider, dev)

	n, err := e.svc.RevokeSessions(ctx, s.UserID, "FRAUD", true)
	if err != nil || n != 1 {
		t.Fatalf("revoke: n=%d err=%v", n, err)
	}
	if _, err := e.verifier.Verify(ctx, s.Access, false); reason(err) != authn.ReasonSessionRevoked {
		t.Fatalf("access token after revoke: %v", err)
	}
	if _, err := e.svc.Refresh(ctx, app.Refresh{Token: s.Refresh, DeviceID: dev}); reason(err) != domain.ReasonSessionRevoked {
		t.Fatalf("refresh after revoke: %v", err)
	}
	c, err := e.svc.StartOtp(ctx, app.StartOtp{Phone: ph, Role: domain.Rider, DeviceID: dev})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.VerifyOtp(ctx, app.VerifyOtp{ChallengeID: c.ID, Code: code, DeviceID: dev, Device: app.Device{Platform: "IOS"}}); reason(err) != domain.ReasonAccountLocked {
		t.Fatalf("sign-in while locked: %v", err)
	}
	if n := e.count(t, `SELECT count(*) FROM outbox WHERE ce_type = 'rh.identity.v1.AccountLocked'`); n != 1 {
		t.Fatalf("AccountLocked events = %d", n)
	}
}

// A refresh and the end of every session at the same moment: whichever comes first, no
// token works afterwards.
func TestRefreshWhileSessionsEnd(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	for range 10 {
		dev := uuid.NewString()
		s := e.signIn(t, phone(), domain.Rider, dev)
		var next app.Session
		parallel(2, func(i int) error {
			if i == 0 {
				_, err := e.svc.RevokeSessions(ctx, s.UserID, "TEST", true)
				return err
			}
			var err error
			next, err = e.svc.Refresh(ctx, app.Refresh{Token: s.Refresh, DeviceID: dev})
			return err
		})
		for _, x := range []app.Session{s, next} {
			if x.Access == "" {
				continue
			}
			if _, err := e.verifier.Verify(ctx, x.Access, false); reason(err) != authn.ReasonSessionRevoked {
				t.Fatalf("an access token works after every session ended: %v", err)
			}
			if _, err := e.svc.Refresh(ctx, app.Refresh{Token: x.Refresh, DeviceID: dev}); err == nil {
				t.Fatal("a refresh token works after every session ended")
			}
		}
	}
}

func TestLogoutOnlyOwnSession(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	ph := phone()
	s1 := e.signIn(t, ph, domain.Rider, uuid.NewString())
	s2 := e.signIn(t, ph, domain.Rider, uuid.NewString())
	c1, err := e.verifier.Verify(ctx, s1.Access, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Logout(authn.WithClaims(ctx, c1), s2.SessionID); !errors.Is(err, apperr.New(apperr.NotFound, "", "")) {
		t.Fatalf("logout of another session: %v", err)
	}
	if err := e.svc.Logout(authn.WithClaims(ctx, c1), s1.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.verifier.Verify(ctx, s1.Access, false); reason(err) != authn.ReasonSessionRevoked {
		t.Fatalf("after logout: %v", err)
	}
	if _, err := e.verifier.Verify(ctx, s2.Access, false); err != nil {
		t.Fatalf("other session after logout: %v", err)
	}
}

// Verifiers find identity's keys over HTTP, as they do in every service.
func TestJWKSEndpoint(t *testing.T) {
	e := setup(t)
	srv := httptest.NewServer(grpcapi.JWKS(e.keys.JWKS))
	defer srv.Close()
	v := &authn.Verifier{Issuer: issuer, Keys: &authn.KeySet{URL: srv.URL}}
	s := e.signIn(t, phone(), domain.Rider, uuid.NewString())
	if _, err := v.Verify(context.Background(), s.Access, false); err != nil {
		t.Fatalf("verify via JWKS endpoint: %v", err)
	}
}

func parallel(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	var start, wg sync.WaitGroup
	start.Add(1)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start.Wait()
			errs[i] = fn(i)
		}()
	}
	start.Done()
	wg.Wait()
	return errs
}

// TestStepUp is identity TSD §5.5: a fresh code to the account's own phone gives a
// 5-minute token with acr=step_up and the purpose; a step-up code cannot sign in, nor a
// sign-in code step up, and an ended session cannot step up.
func TestStepUp(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	ph, dev := phone(), uuid.NewString()
	s := e.signIn(t, ph, domain.Driver, dev)
	claims, err := e.verifier.Verify(ctx, s.Access, true)
	if err != nil {
		t.Fatal(err)
	}
	as := authn.WithClaims(ctx, claims)

	if _, err := e.svc.StartStepUp(ctx, domain.PurposeBankAccount, ""); apperr.KindOf(err) != apperr.Unauthenticated {
		t.Fatalf("no user token: %v", err)
	}
	if _, err := e.svc.StartStepUp(as, "PHONE_CHANGE", ""); apperr.KindOf(err) != apperr.Invalid {
		t.Fatalf("unknown purpose: %v", err)
	}
	c, err := e.svc.StartStepUp(as, domain.PurposeBankAccount, "")
	if err != nil {
		t.Fatal(err)
	}
	// The step-up code does not sign anyone in.
	if _, err := e.svc.VerifyOtp(ctx, app.VerifyOtp{ChallengeID: c.ID, Code: code, DeviceID: dev,
		Device: app.Device{Platform: "ANDROID"}}); reason(err) != domain.ReasonOTPExpired {
		t.Fatalf("a step-up code signed in: %v", err)
	}
	// Another session of the same user cannot answer it.
	other := *claims
	other.SID = uuid.NewString()
	if _, err := e.svc.CompleteStepUp(authn.WithClaims(ctx, &other), c.ID, code); reason(err) != domain.ReasonOTPExpired {
		t.Fatalf("another session answered: %v", err)
	}
	if _, err := e.svc.CompleteStepUp(as, c.ID, "000000"); reason(err) != domain.ReasonOTPInvalid {
		t.Fatalf("wrong code: %v", err)
	}
	tok, err := e.svc.CompleteStepUp(as, c.ID, code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CompleteStepUp(as, c.ID, code); reason(err) != domain.ReasonOTPExpired {
		t.Fatalf("a code used twice: %v", err)
	}
	up, err := e.verifier.Verify(ctx, tok.Access, true)
	if err != nil {
		t.Fatal(err)
	}
	if up.ACR != "step_up" || up.Purpose != domain.PurposeBankAccount || up.Subject != s.UserID || up.SID != s.SessionID ||
		up.DeviceID != dev || up.Role != "driver" || up.ExpiresAt.Sub(up.IssuedAt.Time) != domain.DefaultStepUpTTL {
		t.Fatalf("step-up claims: %+v", up)
	}

	// A sign-in code cannot step up.
	signIn, err := e.svc.StartOtp(ctx, app.StartOtp{Phone: ph, Role: domain.Driver, DeviceID: dev})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CompleteStepUp(as, signIn.ID, code); reason(err) != domain.ReasonOTPExpired {
		t.Fatalf("a sign-in code stepped up: %v", err)
	}
	// After sign-out the session cannot step up.
	if err := e.svc.Logout(as, s.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.StartStepUp(as, domain.PurposeBankAccount, ""); reason(err) != domain.ReasonSessionRevoked {
		t.Fatalf("an ended session stepped up: %v", err)
	}
}

// The name a driver calls (identity TSD §5.9): the rider's own to read and write, sealed in the
// database, and for the driver's side by the rider's ID.
func TestName(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	s := e.signIn(t, phone(), domain.Rider, uuid.NewString())
	claims, err := e.verifier.Verify(ctx, s.Access, true)
	if err != nil {
		t.Fatal(err)
	}
	as := authn.WithClaims(ctx, claims)

	if n, err := e.svc.Name(as); err != nil || n != "" {
		t.Fatalf("before one is given: %q %v", n, err)
	}
	if n, err := e.svc.RiderName(ctx, s.UserID); err != nil || n != "" {
		t.Fatalf("the driver's side before one is given: %q %v", n, err)
	}
	for _, typed := range []string{"  Mei  Ling ", "Mei Ling Tan"} { // the second corrects the first
		want, _ := domain.Name(typed)
		if n, err := e.svc.SetName(as, typed); err != nil || n != want {
			t.Fatalf("%q kept as %q, %v", typed, n, err)
		}
		if n, err := e.svc.Name(as); err != nil || n != want {
			t.Fatalf("own name %q, %v", n, err)
		}
		if n, err := e.svc.RiderName(ctx, s.UserID); err != nil || n != want {
			t.Fatalf("the driver's side %q, %v", n, err)
		}
	}
	if n := e.count(t, `SELECT count(*) FROM profiles WHERE user_id = $1 AND position('Mei'::bytea IN name_enc) = 0`, s.UserID); n != 1 {
		t.Fatal("the name is not sealed")
	}
	if _, err := e.svc.SetName(as, "0123456789"); reason(err) != domain.ReasonNameInvalid {
		t.Fatalf("a phone number as a name: %v", err)
	}
	if _, err := e.svc.Name(ctx); apperr.KindOf(err) != apperr.Unauthenticated {
		t.Fatalf("no user token: %v", err)
	}
	d := e.signIn(t, phone(), domain.Driver, uuid.NewString())
	if _, err := e.svc.RiderName(ctx, d.UserID); apperr.KindOf(err) != apperr.NotFound {
		t.Fatalf("a driver's ID: %v", err)
	}
	if err := e.svc.Logout(as, claims.SID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetName(as, "Mei"); reason(err) != domain.ReasonSessionRevoked {
		t.Fatalf("after signing out: %v", err)
	}
}
