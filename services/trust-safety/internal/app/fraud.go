package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/h2a26/go/internal/outbox"
	"github.com/h2a26/go/services/trust-safety/internal/domain"
	"github.com/h2a26/go/services/trust-safety/internal/store"
)

// Fraud signals from payments and identity (slice T5b, TSD §13.12).

// checkRider counts a rider's card-setup or refund call and answers from the counts.
func (s *Service) checkRider(ctx context.Context, riderID, deviceID, riskContext string) (string, []string, error) {
	if !isUUID(riderID) {
		return "ALLOW", nil, nil
	}
	now, r := s.now(), s.RiskRules()
	decision := "ALLOW"
	var c store.Case
	created := false
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		keys := [][2]string{{domain.SubjectRider, riderID}}
		if riskContext == domain.RiskAddCard && deviceID != "" {
			keys = append(keys, [2]string{domain.SubjectDevice, deviceID})
		}
		window := r.CardWindow
		if riskContext == domain.RiskRefund {
			window = r.RefundWindow
		}
		top := 0
		for _, k := range keys {
			if err := store.AddAttempt(ctx, tx, riskContext, k[0], k[1], now); err != nil {
				return err
			}
			n, err := store.Attempts(ctx, tx, riskContext, k[0], k[1], now.Add(-window))
			if err != nil {
				return err
			}
			top = max(top, n)
		}
		switch {
		case riskContext == domain.RiskRefund && top >= r.RefundStepUp:
			decision = "STEP_UP"
		case riskContext == domain.RiskAddCard && top >= r.CardDeny:
			decision = "DENY"
			var err error
			c, created, err = s.fraudCase(ctx, tx, domain.KindFraud, domain.SignalCards, "", riderID,
				"many card-setup attempts (SAF-BR-06)", 4, now)
			if err != nil {
				return err
			}
		case riskContext == domain.RiskAddCard && top >= r.CardStepUp:
			decision = "STEP_UP"
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	if created {
		s.opened(ctx, c, domain.SignalCards)
	}
	switch {
	case decision == "ALLOW":
		return decision, nil, nil
	case riskContext == domain.RiskRefund:
		return decision, []string{domain.ReasonRefunds}, nil
	default:
		return decision, []string{domain.ReasonCards}, nil
	}
}

func hashed(v string) string {
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:8])
}

// AccountCreated counts a new rider account by device and number range (SAF-BR-05): over
// either limit, the rider's promos are blocked under one open P4 case per device or range.
func (s *Service) AccountCreated(ctx context.Context, userID, role, deviceID, phoneRange string, at time.Time) error {
	if role != domain.SubjectRider || !isUUID(userID) || (deviceID == "" && phoneRange == "") {
		return nil
	}
	now, r := s.now(), s.RiskRules()
	var opened []store.Case
	err := s.Store.InTx(ctx, func(tx pgx.Tx) error {
		opened = nil
		added, err := store.AddSignup(ctx, tx, userID, deviceID, phoneRange, at)
		if err != nil || !added {
			return err
		}
		type limit struct {
			column, value, signal string
			n                     int
			window                time.Duration
		}
		var over []limit
		for _, l := range []limit{{"device_id", deviceID, domain.SignalDeviceAccounts, r.DeviceAccounts, r.DeviceWindow},
			{"phone_range", phoneRange, domain.SignalRangeAccounts, r.RangeAccounts, r.RangeWindow}} {
			if l.value == "" {
				continue
			}
			n, err := store.Signups(ctx, tx, l.column, l.value, at.Add(-l.window))
			if err != nil {
				return err
			}
			if n >= l.n {
				over = append(over, l)
			}
		}
		for i, l := range over {
			c, created, err := s.fraudCase(ctx, tx, domain.KindFraud, l.signal+hashed(l.value), "", "",
				"many new rider accounts (SAF-BR-05)", 4, now)
			if err != nil {
				return err
			}
			if created {
				opened = append(opened, c)
			}
			if i > 0 {
				continue // one promo block per rider, on the first case
			}
			f := store.Flag{ID: uuid.NewString(), SubjectType: domain.SubjectRider, SubjectID: userID, Flag: domain.FlagMultiAccount,
				Source: domain.KindFraud, CaseID: c.ID, Action: domain.ActionBlockPromo, Reason: domain.FlagMultiAccount,
				Actor: "trust-safety", Created: now}
			if err := store.InsertFlag(ctx, tx, f); err != nil {
				return err
			}
			if err := store.AppendEvent(ctx, tx, c.ID, store.Event{Type: "FLAG_RAISED", Actor: "trust-safety",
				Text: f.Action + " " + f.Flag, At: now}); err != nil {
				return err
			}
			if err := outbox.Write(ctx, tx, caseMsg(c.ID, flagged(f, false, "trust-safety", now))); err != nil {
				return err
			}
		}
		return nil
	})
	for _, c := range opened {
		s.opened(ctx, c, c.Signal)
	}
	return err
}
