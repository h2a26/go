// Package payouts is slice E3 (payments-ledger TSD §5.14): payout bank accounts of drivers
// and riders (E3a), the daily payout batch, sending and outcomes, and holds (E3b).
package payouts

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	paymentsv1 "github.com/h2a26/go/gen/rh/payments/v1"
	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/internal/pgdb"
	"github.com/h2a26/go/services/payments/internal/domain"
	"github.com/h2a26/go/services/payments/internal/rails"
	"github.com/h2a26/go/services/payments/internal/store"
)

// Topic carries payouts and bank-account changes (context map, ADR-0003).
const Topic = "payment.payout.lifecycle.v1"

// Owner types.
const (
	OwnerDriver = "DRIVER"
	OwnerRider  = "RIDER"
)

// Account states.
const (
	AccountActive   = "ACTIVE"
	AccountReplaced = "REPLACED"
	AccountInvalid  = "INVALID"
)

// PurposeBankAccount is the step-up purpose a bank-account change needs (identity §5.5).
const PurposeBankAccount = "BANK_ACCOUNT"

// Reasons (TSD §2).
const (
	ReasonStepUpRequired   = "STEP_UP_REQUIRED"
	ReasonNameMismatch     = "NAME_MISMATCH"
	ReasonLegalNameMissing = "LEGAL_NAME_MISSING"
	ReasonUnknownBank      = "UNKNOWN_BANK"
)

// Banks are the Malaysian banks a payout account may be at, by code.
var Banks = map[string]string{
	"MBB": "Maybank", "CIMB": "CIMB Bank", "PBB": "Public Bank", "RHB": "RHB Bank", "HLB": "Hong Leong Bank",
	"AMB": "AmBank", "BIMB": "Bank Islam", "BSN": "Bank Simpanan Nasional", "UOB": "UOB Malaysia",
	"OCBC": "OCBC Bank", "HSBC": "HSBC Bank", "SCB": "Standard Chartered", "AFFIN": "Affin Bank",
	"ALLIANCE": "Alliance Bank", "MUAMALAT": "Bank Muamalat", "AGRO": "Agrobank", "RAKYAT": "Bank Rakyat",
}

var accountNumber = regexp.MustCompile(`^[0-9]{6,20}$`)

// Crypto is field encryption and blind indexes (internal/fieldcrypt).
type Crypto interface {
	Seal(plain []byte, aad string) ([]byte, error)
	Open(sealed []byte, aad string) ([]byte, error)
	Index(purpose string, parts ...string) []byte
}

// Names is driver-supply's legal-name check (PAY-BR-27).
type Names interface {
	CheckLegalName(ctx context.Context, driverID, holder string) (bool, error)
}

// Service is payouts.
type Service struct {
	Pool   *pgxpool.Pool
	Crypto Crypto
	Rail   rails.PayoutRail
	Names  Names
	Params func() domain.Params
	Now    func() time.Time
	// Ledger is the closed days' balances (E3b).
	Ledger Ledger
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) params() domain.PayoutParams {
	if s.Params == nil {
		return domain.DefaultPayoutParams()
	}
	return s.Params().Payouts.Effective()
}

// Account is a payout account, decrypted for its owner's view.
type Account struct {
	ID, OwnerType, OwnerID, BankCode, Last4, Holder, State string
	CoolOffUntil, AddedAt                                  time.Time
	// Number is the full account number; only the payout batch reads it.
	Number string
}

// owner is the caller from the forwarded token: a rider or a driver.
func owner(ctx context.Context) (string, string, error) {
	c := authn.FromContext(ctx)
	if c == nil || c.Subject == "" {
		return "", "", apperr.New(apperr.Unauthenticated, "", "a signed-in user token is required")
	}
	switch strings.ToUpper(c.Role) {
	case OwnerDriver:
		return OwnerDriver, c.Subject, nil
	case OwnerRider:
		return OwnerRider, c.Subject, nil
	}
	return "", "", apperr.New(apperr.PermissionDenied, "", "only riders and drivers have payout accounts")
}

// Current is the owner's current account (ACTIVE or INVALID); ok false when none.
func (s *Service) Current(ctx context.Context, q store.Q, ownerType, ownerID string) (Account, bool, error) {
	var a Account
	var numEnc, holderEnc []byte
	err := q.QueryRow(ctx, `SELECT id::text, owner_type, owner_id::text, bank_code, last4, state, cool_off_until, added_at,
			account_enc, holder_enc
		FROM bank_accounts WHERE owner_type = $1 AND owner_id = $2 AND state IN ('ACTIVE','INVALID')`, ownerType, ownerID).
		Scan(&a.ID, &a.OwnerType, &a.OwnerID, &a.BankCode, &a.Last4, &a.State, &a.CoolOffUntil, &a.AddedAt, &numEnc, &holderEnc)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, false, nil
	}
	if err != nil {
		return a, false, err
	}
	num, err := s.Crypto.Open(numEnc, "bank_account/"+a.ID)
	if err != nil {
		return a, false, err
	}
	holder, err := s.Crypto.Open(holderEnc, "bank_holder/"+a.ID)
	if err != nil {
		return a, false, err
	}
	a.Number, a.Holder = string(num), string(holder)
	return a, true, nil
}

// GetBankAccount is the caller's own account.
func (s *Service) GetBankAccount(ctx context.Context) (Account, bool, error) {
	ot, id, err := owner(ctx)
	if err != nil {
		return Account{}, false, err
	}
	return s.Current(ctx, s.Pool, ot, id)
}

// SetBankAccount adds or replaces the caller's account (PAY-BR-08, 27): it needs a step-up
// token, the rail must know the account and, for a driver, hold it in their legal name.
// The same account again changes nothing (changed false).
func (s *Service) SetBankAccount(ctx context.Context, bankCode, number string) (Account, bool, error) {
	ot, ownerID, err := owner(ctx)
	if err != nil {
		return Account{}, false, err
	}
	if c := authn.FromContext(ctx); c.ACR != "step_up" || c.Purpose != PurposeBankAccount {
		return Account{}, false, apperr.New(apperr.PermissionDenied, ReasonStepUpRequired, "verify again to change your bank account")
	}
	bankCode = strings.ToUpper(strings.TrimSpace(bankCode))
	if Banks[bankCode] == "" {
		return Account{}, false, apperr.New(apperr.Invalid, ReasonUnknownBank, "not a bank we pay to")
	}
	if !accountNumber.MatchString(number) {
		return Account{}, false, apperr.New(apperr.Invalid, "", "an account number is 6 to 20 digits")
	}
	bidx := s.Crypto.Index("bank_account", bankCode, number)
	if cur, ok, err := s.Current(ctx, s.Pool, ot, ownerID); err != nil {
		return Account{}, false, err
	} else if ok && cur.State == AccountActive && cur.BankCode == bankCode && cur.Number == number {
		return cur, false, nil
	}
	holder, err := s.Rail.CheckName(ctx, bankCode, number)
	if err != nil {
		return Account{}, false, err
	}
	if ot == OwnerDriver {
		match, err := s.Names.CheckLegalName(ctx, ownerID, holder)
		if err != nil {
			return Account{}, false, err
		}
		if !match {
			return Account{}, false, apperr.New(apperr.Invalid, ReasonNameMismatch,
				"the bank holds this account in another name; use an account in your own name")
		}
	}
	now := s.now()
	a := Account{ID: uuid.NewString(), OwnerType: ot, OwnerID: ownerID, BankCode: bankCode, Last4: number[len(number)-4:],
		Holder: holder, State: AccountActive, CoolOffUntil: now.Add(s.params().CoolOff), AddedAt: now, Number: number}
	numEnc, err := s.Crypto.Seal([]byte(number), "bank_account/"+a.ID)
	if err != nil {
		return Account{}, false, err
	}
	holderEnc, err := s.Crypto.Seal([]byte(holder), "bank_holder/"+a.ID)
	if err != nil {
		return Account{}, false, err
	}
	err = pgdb.InTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE bank_accounts SET state = 'REPLACED', ended_at = $3
			WHERE owner_type = $1 AND owner_id = $2 AND state IN ('ACTIVE','INVALID')`, ot, ownerID, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO bank_accounts (id, owner_type, owner_id, bank_code, account_enc, account_bidx,
				last4, holder_enc, state, cool_off_until, added_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'ACTIVE', $9, $10)`, a.ID, ot, ownerID, bankCode, numEnc, bidx, a.Last4,
			holderEnc, a.CoolOffUntil, now); err != nil {
			return err
		}
		return outbox.Write(ctx, tx, outbox.Message{Topic: Topic, Key: ownerID, Payload: &paymentsv1.BankAccountChanged{
			OwnerType: ot, OwnerId: ownerID, BankCode: bankCode, Last4: a.Last4,
			CoolOffUntilMs: a.CoolOffUntil.UnixMilli(), AtMs: now.UnixMilli()}})
	})
	if err != nil {
		return Account{}, false, err
	}
	slog.InfoContext(ctx, "bank account changed", "owner_type", ot, "owner_id", ownerID, "bank", bankCode)
	return a, true, nil
}
