package sim

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/payments/internal/rails"
)

// DefaultPayoutFee is the stand-in payout rail's charge per transfer, in sen.
const DefaultPayoutFee = 20

// Test account numbers: one ending in 0002 is closed (the transfer fails); one ending in
// 0003 is paid and then returned by the payee's bank one business day later.
const (
	FailingSuffix   = "0002"
	ReturningSuffix = "0003"
)

func (s *Store) payoutFee() int64 {
	if s.PayoutFee == 0 {
		return DefaultPayoutFee
	}
	return s.PayoutFee
}

// AddPayee registers an account the name check knows, as a bank's directory would.
func (s *Store) AddPayee(ctx context.Context, bankCode, account, holder string) error {
	if bankCode == "" || account == "" || strings.TrimSpace(holder) == "" || len(holder) > 140 {
		return apperr.New(apperr.Invalid, "", "a payee needs a bank code, an account number and a holder name")
	}
	_, err := s.Pool.Exec(ctx, `INSERT INTO sim_payees (bank_code, account, holder) VALUES ($1, $2, $3)
		ON CONFLICT (bank_code, account) DO UPDATE SET holder = EXCLUDED.holder`, bankCode, account, strings.TrimSpace(holder))
	return err
}

// ProcessPayouts moves accepted transfers on, as the rail would within a minute: a closed
// account fails, others are paid out of the operating account (and the fee with them), and
// a returning account's transfer comes back one business day after it was paid.
func (s *Store) ProcessPayouts(ctx context.Context) error {
	now := s.now()
	today := rails.Day(now)
	return pgxTx(ctx, s, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('devrail:process'))`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT p.ref, p.account, p.amount_minor, p.state, coalesce(p.value_date::text, ''),
				(SELECT count(*) FROM sim_payees y WHERE y.bank_code = p.bank_code AND y.account = p.account)
			FROM sim_payouts p WHERE p.state IN ('ACCEPTED','PAID') ORDER BY p.submitted_at, p.ref FOR UPDATE`)
		if err != nil {
			return err
		}
		type open struct {
			ref, account, state, valueDate string
			amount, known                  int64
		}
		var items []open
		for rows.Next() {
			var o open
			if err := rows.Scan(&o.ref, &o.account, &o.amount, &o.state, &o.valueDate, &o.known); err != nil {
				return err
			}
			items = append(items, o)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		event := func(ref, state string, fee int64, reason, day string) error {
			_, err := tx.Exec(ctx, `INSERT INTO sim_payout_events (ref, state, fee_minor, reason, value_date, at)
				VALUES ($1, $2, $3, $4, $5, $6)`, ref, state, fee, reason, day, now)
			return err
		}
		bank := func(amount int64, reference string) error {
			_, err := tx.Exec(ctx, `INSERT INTO sim_bank_lines (account, bank_ref, value_date, amount_minor, reference, created_at)
				VALUES ($1, $2, $3, $4, $5, $6)`, Operating, "SB"+random(6), today, amount, reference, now)
			return err
		}
		for _, o := range items {
			switch {
			case o.state == "ACCEPTED" && (o.known == 0 || strings.HasSuffix(o.account, FailingSuffix)):
				reason := "ACCOUNT_CLOSED"
				if o.known == 0 {
					reason = rails.ReasonAccountNotFound
				}
				if _, err := tx.Exec(ctx, `UPDATE sim_payouts SET state = 'FAILED' WHERE ref = $1`, o.ref); err != nil {
					return err
				}
				if err := event(o.ref, rails.PayoutFailed, 0, reason, today); err != nil {
					return err
				}
			case o.state == "ACCEPTED":
				fee := s.payoutFee()
				if _, err := tx.Exec(ctx, `UPDATE sim_payouts SET state = 'PAID', fee_minor = $2, value_date = $3 WHERE ref = $1`,
					o.ref, fee, today); err != nil {
					return err
				}
				if err := bank(-o.amount, o.ref); err != nil {
					return err
				}
				if err := bank(-fee, o.ref+":fee"); err != nil {
					return err
				}
				if err := event(o.ref, rails.PayoutPaid, fee, "", today); err != nil {
					return err
				}
			case strings.HasSuffix(o.account, ReturningSuffix) && rails.AddBusinessDays(o.valueDate, 1, nil) <= today:
				if _, err := tx.Exec(ctx, `UPDATE sim_payouts SET state = 'RETURNED' WHERE ref = $1`, o.ref); err != nil {
					return err
				}
				if err := bank(o.amount, "return:"+o.ref); err != nil {
					return err
				}
				if err := event(o.ref, rails.PayoutReturned, 0, "ACCOUNT_REJECTED", today); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func pgxTx(ctx context.Context, s *Store, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.Pool, fn)
}

// PayoutRail is the stand-in payout rail (rails.PayoutRail), DuitNow-like: it pays within a
// minute of submission, any day.
type PayoutRail struct {
	Store *Store
	Name  string
}

var _ rails.PayoutRail = PayoutRail{}

// Rail is the adapter's name.
func (a PayoutRail) Rail() string { return a.Name }

// CheckName returns the holder name of a registered payee.
func (a PayoutRail) CheckName(ctx context.Context, bankCode, account string) (string, error) {
	var holder string
	err := a.Store.Pool.QueryRow(ctx, `SELECT holder FROM sim_payees WHERE bank_code = $1 AND account = $2`,
		bankCode, account).Scan(&holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", apperr.New(apperr.NotFound, rails.ReasonAccountNotFound, "the bank does not know this account")
	}
	return holder, err
}

// Submit accepts a transfer; the same Ref returns the first answer.
func (a PayoutRail) Submit(ctx context.Context, it rails.PayoutItem) (string, error) {
	if it.Ref == "" || it.Amount <= 0 || it.BankCode == "" || it.Account == "" {
		return "", apperr.New(apperr.Invalid, "", "a transfer needs a reference, a positive amount and an account")
	}
	provider := "DN" + random(8)
	var got string
	var amount int64
	err := a.Store.Pool.QueryRow(ctx, `WITH ins AS (
			INSERT INTO sim_payouts (ref, provider_ref, bank_code, account, holder, amount_minor, state, submitted_at)
			VALUES ($1, $2, $3, $4, $5, $6, 'ACCEPTED', $7) ON CONFLICT (ref) DO NOTHING
			RETURNING provider_ref, amount_minor)
		SELECT provider_ref, amount_minor FROM ins
		UNION ALL SELECT provider_ref, amount_minor FROM sim_payouts WHERE ref = $1 LIMIT 1`,
		it.Ref, provider, it.BankCode, it.Account, it.Holder, it.Amount, a.Store.now()).Scan(&got, &amount)
	if err != nil {
		return "", err
	}
	if amount != it.Amount {
		return "", apperr.New(apperr.Invalid, "", "this reference was submitted with another amount")
	}
	return got, nil
}

// Events lists the changes after seq.
func (a PayoutRail) Events(ctx context.Context, after int64) ([]rails.PayoutEvent, error) {
	rows, err := a.Store.Pool.Query(ctx, `SELECT e.seq, e.ref, e.state, e.fee_minor, e.reason, e.value_date, p.provider_ref
		FROM sim_payout_events e JOIN sim_payouts p ON p.ref = e.ref WHERE e.seq > $1 ORDER BY e.seq LIMIT 500`, after)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[rails.PayoutEvent])
}

// payeeSandbox handles POST /sandbox/payees {"bank_code", "account_number", "holder_name"}.
func (s *Store) payeeSandbox(w http.ResponseWriter, r *http.Request) {
	var in struct {
		BankCode string `json:"bank_code"`
		Account  string `json:"account_number"`
		Holder   string `json:"holder_name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	reply(w, map[string]string{"bank_code": in.BankCode}, s.AddPayee(r.Context(), in.BankCode, in.Account, in.Holder))
}
