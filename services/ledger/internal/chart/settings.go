package chart

import "errors"

// Settings is the ledger's own parameter set "ledger" (PAY-P-16).
type Settings struct {
	Ref string `json:"-"`
	// CloseMarginMinutes is how long after midnight (MYT) a day waits before it closes, so
	// events still in flight land on it (PAY-BR-22).
	CloseMarginMinutes int `json:"close_margin_minutes"`
}

// DefaultSettings is version 1.
func DefaultSettings() Settings { return Settings{CloseMarginMinutes: 30} }

// Validate keeps the margin between 5 minutes and 12 hours.
func (s Settings) Validate() error {
	if s.CloseMarginMinutes < 5 || s.CloseMarginMinutes > 720 {
		return errors.New("close_margin_minutes is 5 to 720")
	}
	return nil
}
