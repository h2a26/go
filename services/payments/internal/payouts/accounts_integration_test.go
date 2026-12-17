package payouts_test

import (
	"context"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/fieldcrypt"
	"github.com/h2a26/go/internal/pgdb/pgtest"
	"github.com/h2a26/go/services/payments/internal/payouts"
	"github.com/h2a26/go/services/payments/internal/rails"
	"github.com/h2a26/go/services/payments/internal/rails/sim"
	"github.com/h2a26/go/services/payments/migrations"
)

// names is driver-supply's check: the driver's legal name is "Aminah binti Ali".
type names map[string]string

func (n names) CheckLegalName(_ context.Context, driverID, holder string) (bool, error) {
	legal, ok := n[driverID]
	if !ok {
		return false, apperr.New(apperr.FailedPrecondition, payouts.ReasonLegalNameMissing, "no legal name")
	}
	return legal == holder || (legal == "Aminah binti Ali" && holder == "AMINAH BINTI ALI"), nil
}

type fixture struct {
	pool  *pgxpool.Pool
	rails *sim.Store
	svc   *payouts.Service
	names names
	now   time.Time
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{names: names{}, now: time.Date(2026, 12, 18, 10, 0, 0, 0, rails.MYT)}
	f.pool = pgtest.ServicePool(t, migrations.FS)
	ctx := context.Background()
	if err := sim.Migrate(ctx, f.pool); err != nil {
		t.Fatal(err)
	}
	crypto, err := fieldcrypt.NewLocal("payments", []byte("integration-test-secret-0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return f.now }
	f.rails = &sim.Store{Pool: f.pool, Now: clock}
	f.svc = &payouts.Service{Pool: f.pool, Crypto: crypto, Rail: sim.PayoutRail{Store: f.rails, Name: "simrail"},
		Names: f.names, Now: clock}
	return f
}

// as is a call from a user's token; stepUp makes it a BANK_ACCOUNT step-up token.
func as(role, id string, stepUp bool) context.Context {
	c := &authn.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: id}, Role: role, ACR: "otp"}
	if stepUp {
		c.ACR, c.Purpose = "step_up", payouts.PurposeBankAccount
	}
	return authn.WithClaims(context.Background(), c)
}

func (f *fixture) payee(t *testing.T, account, holder string) {
	t.Helper()
	if err := f.rails.AddPayee(context.Background(), "MBB", account, holder); err != nil {
		t.Fatal(err)
	}
}

// TestBankAccounts is PAY-BR-08 and PAY-BR-27: a step-up token, an account the rail knows,
// a driver's in their legal name; a new account replaces the old and cools off; the same
// one again changes nothing; riders see the holder name and need no legal name.
func TestBankAccounts(t *testing.T) {
	f := setup(t)
	driver, rider := uuid.NewString(), uuid.NewString()
	f.names[driver] = "Aminah binti Ali"
	f.payee(t, "1122334455", "AMINAH BINTI ALI")
	f.payee(t, "5544332211", "TAN WEI MING")
	f.payee(t, "9988776655", "AMINAH BINTI ALI")

	if _, ok, err := f.svc.GetBankAccount(as("driver", driver, false)); err != nil || ok {
		t.Fatalf("no account yet: %v %v", ok, err)
	}
	for name, c := range map[string]struct {
		ctx           context.Context
		bank, account string
		kind          apperr.Kind
		reason        string
	}{
		"no step-up":      {as("driver", driver, false), "MBB", "1122334455", apperr.PermissionDenied, payouts.ReasonStepUpRequired},
		"unknown bank":    {as("driver", driver, true), "XYZ", "1122334455", apperr.Invalid, payouts.ReasonUnknownBank},
		"bad number":      {as("driver", driver, true), "MBB", "12ab", apperr.Invalid, ""},
		"unknown account": {as("driver", driver, true), "MBB", "1000000000", apperr.NotFound, rails.ReasonAccountNotFound},
		"another's name":  {as("driver", driver, true), "MBB", "5544332211", apperr.Invalid, payouts.ReasonNameMismatch},
		"a staff token":   {as("staff", driver, true), "MBB", "1122334455", apperr.PermissionDenied, ""},
	} {
		if _, _, err := f.svc.SetBankAccount(c.ctx, c.bank, c.account); apperr.KindOf(err) != c.kind || apperr.ReasonOf(err) != c.reason {
			t.Errorf("%s: %v, want %v %s", name, err, c.kind, c.reason)
		}
	}

	a, changed, err := f.svc.SetBankAccount(as("driver", driver, true), "mbb", "1122334455")
	if err != nil || !changed || a.State != payouts.AccountActive || a.Last4 != "4455" ||
		!a.CoolOffUntil.Equal(f.now.Add(24*time.Hour)) {
		t.Fatalf("set: %+v %v %v", a, changed, err)
	}
	again, changed, err := f.svc.SetBankAccount(as("driver", driver, true), "MBB", "1122334455")
	if err != nil || changed || again.ID != a.ID {
		t.Fatalf("the same account again: %+v %v %v", again, changed, err)
	}
	f.now = f.now.Add(48 * time.Hour)
	b, changed, err := f.svc.SetBankAccount(as("driver", driver, true), "MBB", "9988776655")
	if err != nil || !changed || b.ID == a.ID || !b.CoolOffUntil.Equal(f.now.Add(24*time.Hour)) {
		t.Fatalf("replace: %+v %v %v", b, changed, err)
	}
	cur, ok, err := f.svc.GetBankAccount(as("driver", driver, false))
	if err != nil || !ok || cur.ID != b.ID || cur.Number != "9988776655" {
		t.Fatalf("current: %+v %v %v", cur, ok, err)
	}
	var states []string
	rows, _ := f.pool.Query(context.Background(), `SELECT state FROM bank_accounts WHERE owner_id = $1 ORDER BY added_at`, driver)
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		states = append(states, s)
	}
	if len(states) != 2 || states[0] != payouts.AccountReplaced || states[1] != payouts.AccountActive {
		t.Fatalf("states %v", states)
	}
	// Nothing in the database reads as the account number or the name.
	var leaks int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM bank_accounts
		WHERE position('9988776655' in encode(account_enc, 'escape')) > 0 OR position('AMINAH' in encode(holder_enc, 'escape')) > 0`).
		Scan(&leaks); err != nil || leaks != 0 {
		t.Fatalf("plain text stored: %d %v", leaks, err)
	}
	var events int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM outbox WHERE ce_type = 'rh.payments.v1.BankAccountChanged'`).
		Scan(&events); err != nil || events != 2 {
		t.Fatalf("BankAccountChanged events %d %v", events, err)
	}

	// A rider's account in any name the bank holds; the name is shown back.
	r, _, err := f.svc.SetBankAccount(as("rider", rider, true), "MBB", "5544332211")
	if err != nil || r.Holder != "TAN WEI MING" || r.OwnerType != payouts.OwnerRider {
		t.Fatalf("rider: %+v %v", r, err)
	}
	// A driver without a legal name yet cannot add one.
	if _, _, err := f.svc.SetBankAccount(as("driver", uuid.NewString(), true), "MBB", "1122334455"); apperr.ReasonOf(err) != payouts.ReasonLegalNameMissing {
		t.Fatalf("no legal name: %v", err)
	}
}
