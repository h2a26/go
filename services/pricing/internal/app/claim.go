package app

import (
	"context"
	"crypto/ed25519"
	"time"

	pricingv1 "github.com/h2a26/go/gen/rh/pricing/v1"
	"github.com/h2a26/go/internal/apperr"
)

// ClaimRequest is ClaimQuote's input.
type ClaimRequest struct {
	QuoteID, RequestID, RiderID string
	Signed                      []byte // the offer's signed quote, when the caller has it
}

// ClaimQuote verifies a quote for the rider who booked it and reserves its promo
// (TSD §5.3). The stored copy is preferred; when it is gone (expiry, failover) the
// caller's signed copy is verified instead. Single use is trip's job (trip_quotes).
func (s *Service) ClaimQuote(ctx context.Context, c ClaimRequest) (*pricingv1.Quote, []byte, error) {
	if c.QuoteID == "" || c.RequestID == "" || c.RiderID == "" {
		return nil, nil, apperr.New(apperr.Invalid, "", "quote_id, request_id and rider_id are required")
	}
	signed, ok, err := s.Quotes.Quote(ctx, c.QuoteID)
	if err != nil || !ok {
		signed = c.Signed
	}
	if len(signed) == 0 {
		s.m.claims.Add(ctx, 1, kv("outcome", "expired"))
		if err != nil {
			return nil, nil, apperr.Wrap(apperr.Unavailable, "", err)
		}
		return nil, nil, apperr.New(apperr.FailedPrecondition, ReasonQuoteExpired, "quote expired")
	}
	q, err := s.verify(ctx, signed)
	if err != nil {
		s.m.claims.Add(ctx, 1, kv("outcome", "invalid"))
		return nil, nil, err
	}
	switch {
	case q.GetQuoteId() != c.QuoteID:
		s.m.claims.Add(ctx, 1, kv("outcome", "invalid"))
		return nil, nil, errBadQuote
	case q.GetRiderId() != c.RiderID:
		s.m.claims.Add(ctx, 1, kv("outcome", "rider_mismatch"))
		return nil, nil, apperr.New(apperr.FailedPrecondition, ReasonQuoteRiderMismatch, "quote belongs to another rider")
	case !s.now().Before(time.UnixMilli(q.GetExpiresAtMs())):
		s.m.claims.Add(ctx, 1, kv("outcome", "expired"))
		return nil, nil, apperr.New(apperr.FailedPrecondition, ReasonQuoteExpired, "quote expired")
	}
	if q.GetPromoCampaignId() != "" {
		_, err := s.Promos.Reserve(ctx, Reservation{QuoteID: q.GetQuoteId(), RequestID: c.RequestID, CampaignID: q.GetPromoCampaignId(),
			RiderID: q.GetRiderId(), Discount: q.GetPromoDiscountMinor(), At: s.now()}, false)
		if err != nil {
			s.m.claims.Add(ctx, 1, kv("outcome", "promo_"+apperr.ReasonOf(err)))
			return nil, nil, err
		}
	}
	if v := q.GetVoucherId(); v != "" && s.Vouchers != nil {
		err := s.Vouchers.Reserve(ctx, v, q.GetQuoteId(), q.GetRiderId(), s.now())
		// Also after a refusal: the quote came from an old cache, and so would the next one.
		s.refreshVouchers(ctx, q.GetRiderId())
		if err != nil {
			s.m.claims.Add(ctx, 1, kv("outcome", "voucher_"+apperr.ReasonOf(err)))
			return nil, nil, err
		}
	}
	s.m.claims.Add(ctx, 1, kv("outcome", "ok"))
	return q, signed, nil
}

// QuoteKeys returns the public keys for booking (active, or retired within a day) or all.
func (s *Service) QuoteKeys(ctx context.Context, includeRetired bool) ([]QuoteKey, error) {
	ks, err := s.Keys.List(ctx, includeRetired, s.now())
	if err != nil {
		return nil, apperr.Wrap(apperr.Unavailable, "", err)
	}
	return ks, nil
}

func verifySig(pub ed25519.PublicKey, msg, sig []byte) bool {
	return len(pub) == ed25519.PublicKeySize && ed25519.Verify(pub, msg, sig)
}
