package domain

import (
	"slices"
	"time"
)

// Campaign is a promo campaign (TSD §3, PRC-BR-11).
type Campaign struct {
	ID, Code      string
	Kind          string
	Value         int64
	CapMinor      int64
	Cities, Tiers []string // empty: any
	UsesPerRider  int
	BudgetMinor   int64
	SpentMinor    int64
	State         string // CampaignActive, ...
	StartsAt      time.Time
	EndsAt        time.Time
}

// CampaignActive is the only state a promo applies in.
const CampaignActive = "ACTIVE"

// Promo reasons (TSD §2).
const (
	ReasonPromoInvalid         = "PROMO_INVALID"
	ReasonPromoNoLongerValid   = "PROMO_NO_LONGER_VALID"
	ReasonPromoBudgetExhausted = "PROMO_BUDGET_EXHAUSTED"
	ReasonPromoNotEligible     = "PROMO_NOT_ELIGIBLE" // trust-safety's BLOCK_PROMO (SAF-BR-05)
)

// Terms are the campaign's discount terms.
func (c Campaign) Terms() Promo {
	return Promo{CampaignID: c.ID, Kind: c.Kind, Value: c.Value, CapMinor: c.CapMinor}
}

// Check says whether a rider who has used the campaign uses times may apply it in city at
// at; "" means yes, otherwise the reason. The budget check here is advisory: ClaimQuote
// reserves under the campaign's row lock.
func (c Campaign) Check(city string, uses int, at time.Time) string {
	switch {
	case c.State != CampaignActive || at.Before(c.StartsAt) || !at.Before(c.EndsAt):
		return ReasonPromoInvalid
	case len(c.Cities) > 0 && !slices.Contains(c.Cities, city):
		return ReasonPromoInvalid
	case uses >= c.UsesPerRider:
		return ReasonPromoNoLongerValid
	case c.SpentMinor >= c.BudgetMinor:
		return ReasonPromoBudgetExhausted
	}
	return ""
}

// AppliesTo says whether the campaign covers a tier.
func (c Campaign) AppliesTo(tier string) bool {
	return len(c.Tiers) == 0 || slices.Contains(c.Tiers, tier)
}
