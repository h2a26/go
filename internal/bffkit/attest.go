package bffkit

import "context"

// Attestor turns the app's platform attestation (a Play Integrity token or an App Attest
// assertion) into the verdict identity records: PASSED, FAILED or UNKNOWN. Identity copies
// it into the access token, and driver-supply needs PASSED to put a driver online.
type Attestor interface {
	Verdict(ctx context.Context, platform, token string) string
}

// NoAttestor verifies nothing: every verdict is UNKNOWN. The vendor verifiers are not built
// yet, so this is the default outside local runs.
type NoAttestor struct{}

// Verdict implements Attestor.
func (NoAttestor) Verdict(context.Context, string, string) string { return "UNKNOWN" }

// DevAttestor stands in for the vendors on a laptop: the token "dev-passed" passes and
// "dev-failed" fails. It must never be configured outside local runs.
type DevAttestor struct{}

// Verdict implements Attestor.
func (DevAttestor) Verdict(_ context.Context, _, token string) string {
	switch token {
	case "dev-passed":
		return "PASSED"
	case "dev-failed":
		return "FAILED"
	}
	return "UNKNOWN"
}
