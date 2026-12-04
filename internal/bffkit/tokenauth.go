package bffkit

import (
	"net/http"
	"strings"

	"github.com/h2a26/go/internal/apperr"
	"github.com/h2a26/go/internal/authn"
)

// IdentityDomain is the error domain of token problems: the apps treat them like identity's.
const IdentityDomain = "identity.rh"

// TokenAuth authenticates app users by their identity access token (BFF TSD §3, steps 3–4).
type TokenAuth struct {
	Verifier *authn.Verifier
	Role     string // the only role this BFF serves: rider or driver
}

// Authenticate checks the bearer token, the device binding and the route's policy.
func (a TokenAuth) Authenticate(r *http.Request, pol Policy) (*Principal, error) {
	h := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || tok == "" {
		return nil, NewProblem(IdentityDomain, http.StatusUnauthorized, "TOKEN_MISSING", "sign in first")
	}
	c, err := a.Verifier.Verify(r.Context(), tok, pol.Sensitive || pol.StepUp)
	if err != nil {
		p := NewProblem(IdentityDomain, http.StatusUnauthorized, apperr.ReasonOf(err), "sign in again")
		if apperr.KindOf(err) != apperr.Unauthenticated {
			return nil, err
		}
		return nil, p
	}
	if c.Role != a.Role {
		return nil, NewProblem(IdentityDomain, http.StatusForbidden, "WRONG_APP", "this account cannot use this app")
	}
	if dev := r.Header.Get("X-Device-Id"); dev != "" && dev != c.DeviceID {
		return nil, NewProblem(IdentityDomain, http.StatusUnauthorized, "DEVICE_MISMATCH", "the token belongs to another device")
	}
	if !c.DevOK && !pol.AllowUnconfirmedDevice {
		return nil, NewProblem(IdentityDomain, http.StatusForbidden, "DEVICE_NOT_CONFIRMED", "confirm this device first")
	}
	if pol.StepUp && c.ACR != "step_up" {
		return nil, NewProblem(IdentityDomain, http.StatusForbidden, "STEP_UP_REQUIRED", "verify again to continue")
	}
	return &Principal{UserID: c.Subject, Role: c.Role, SID: c.SID, DeviceID: c.DeviceID, City: c.City,
		DevOK: c.DevOK, ACR: c.ACR, Token: tok}, nil
}
