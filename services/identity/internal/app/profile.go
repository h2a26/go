package app

import (
	"context"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/services/identity/internal/domain"
)

func nameAAD(userID string) string { return "name/" + userID }

// Name is the caller's own name (identity TSD §5.9); empty until they give one.
func (s *Service) Name(ctx context.Context) (string, error) {
	cl, err := caller(ctx)
	if err != nil {
		return "", err
	}
	var enc []byte
	if err = s.Store.Tx(ctx, func(tx Tx) error {
		if err := openSession(ctx, tx, cl); err != nil {
			return err
		}
		var err error
		enc, err = tx.Name(ctx, cl.Subject)
		return err
	}); err != nil {
		return "", err
	}
	return s.openName(cl.Subject, enc)
}

// SetName keeps the caller's name and returns it as kept.
func (s *Service) SetName(ctx context.Context, typed string) (string, error) {
	cl, err := caller(ctx)
	if err != nil {
		return "", err
	}
	name, err := domain.Name(typed)
	if err != nil {
		return "", err
	}
	enc, err := s.Crypto.Seal([]byte(name), nameAAD(cl.Subject))
	if err != nil {
		return "", err
	}
	return name, s.Store.Tx(ctx, func(tx Tx) error {
		if err := openSession(ctx, tx, cl); err != nil {
			return err
		}
		return tx.SetName(ctx, cl.Subject, enc, s.Clock.Now())
	})
}

// RiderName is what a driver calls the rider of their trip; empty when the rider has not said. Which
// rider a driver may ask for is the caller's to know: only driver-bff may call this.
func (s *Service) RiderName(ctx context.Context, riderID string) (string, error) {
	var enc []byte
	if err := s.Store.Tx(ctx, func(tx Tx) error {
		u, err := tx.User(ctx, riderID)
		if err != nil {
			return err
		}
		if u.Role != domain.Rider {
			return apperr.New(apperr.NotFound, "", "user not found")
		}
		enc, err = tx.Name(ctx, riderID)
		return err
	}); err != nil {
		return "", err
	}
	return s.openName(riderID, enc)
}

func (s *Service) openName(userID string, enc []byte) (string, error) {
	if len(enc) == 0 {
		return "", nil
	}
	b, err := s.Crypto.Open(enc, nameAAD(userID))
	return string(b), err
}
