package chart

import "errors"

// Settings is the ledger's own parameter set "ledger" (PAY-P-16, PAY-P-19).
type Settings struct {
	Ref string `json:"-"`
	// CloseMarginMinutes is how long after midnight (MYT) a day waits before it closes, so
	// events still in flight land on it (PAY-BR-22).
	CloseMarginMinutes int `json:"close_margin_minutes"`
	// ReconToleranceMinor is how much open reconciliation breaks, in total, may remain when
	// a month is proposed for close (PAY-P-19, PAY-BR-26).
	ReconToleranceMinor int64 `json:"recon_tolerance_minor"`
}

// DefaultSettings is version 1.
func DefaultSettings() Settings { return Settings{CloseMarginMinutes: 30} }

// Validate keeps the margin between 5 minutes and 12 hours and the tolerance between RM 0
// and RM 100,000.
func (s Settings) Validate() error {
	if s.CloseMarginMinutes < 5 || s.CloseMarginMinutes > 720 {
		return errors.New("close_margin_minutes is 5 to 720")
	}
	if s.ReconToleranceMinor < 0 || s.ReconToleranceMinor > 10_000_000 {
		return errors.New("recon_tolerance_minor is 0 to 10000000 sen")
	}
	return nil
}
