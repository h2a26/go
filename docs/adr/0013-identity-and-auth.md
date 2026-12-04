# ADR-0013: Identity — phone OTP for riders and drivers, SSO for staff, token model

| | |
|---|---|
| Status | **Proposed** |
| Date | 2026-12-02 |
| Deciders | Principal Architect, Security lead, Mobile lead |
| Related | ADR-0001 (device auth), ADR-0006 (BFF auth), ADR-0007 (`accounts` cluster), NFR §6, REG-02, REG-03 |

## Context and problem statement

Riders and drivers sign in with Malaysian phone numbers. Drivers are a high-value fraud target (account renting/
sharing, impersonation, GPS spoofing). Staff use the ops console with access to PII and refunds.
Rider count may reach millions of monthly actives, so per-MAU priced identity platforms become expensive.

## Decision drivers
1. Low-friction sign-in for riders; strong assurance for drivers and staff.
2. Cost at millions of MAU.
3. Fraud controls: OTP abuse (SMS pumping), account takeover, account sharing.
4. Token verification without a network call on every request (latency).

## Considered options

| Option | Verdict |
|---|---|
| **Own lightweight Identity service (Go) for riders/drivers + corporate IdP for staff** | **Chosen** |
| Amazon Cognito | Custom auth flows possible, but WhatsApp OTP and fraud hooks need workarounds; limited control over token/session model |
| Auth0 / Okta CIAM | Strong features, but per-MAU cost at our rider scale and data-residency review needed |
| Keycloak self-hosted | Powerful, but heavy to operate and customise for phone-first flows |

## Decision

### Riders and drivers — phone OTP
- Channels: **SMS** via two providers (failover), **WhatsApp** authentication templates as preferred or fallback channel.
- OTP: 6 digits, 5-min TTL, stored **hashed** in Valkey, max 5 attempts, then cooldown.
- **Anti-abuse:** rate limits per phone, device, IP and prefix; launch allowlist of `+60` only; block premium-rate
  ranges; CAPTCHA-free risk scoring using device attestation (below); spend alarms on OTP cost per hour.

### Tokens
- **Access token:** JWT, ES256, **15 min** TTL, claims `sub`, `role` (rider/driver/ops), `device_id`, `city`.
  Verified locally by BFFs and the connection plane via **JWKS**; signing keys rotated monthly (private keys encrypted with KMS).
- **Refresh token:** opaque, 60 days, **bound to `device_id`**, stored hashed; **rotation on every use with reuse
  detection** (reuse revokes the whole token family).
- Connection plane (ADR-0001) authenticates with the access token; ACLs from claims; reconnect requires a valid token.
- Revocation: short access TTL + refresh-family revocation + a small deny-list (Valkey) for urgent cases (stolen device, banned driver).

### Driver assurance (beyond OTP)
- **Device attestation**: Play Integrity (Android) / App Attest (iOS) on login and periodically; mock-location detection.
- **Selfie liveness check** matched against onboarding photo before going online (frequency configurable), to deter
  account renting. Vendor selection and biometric data handling require REG-03 review.
- One active driver device at a time; new device login requires step-up.

### Staff (ops console)
- SSO via the company IdP (OIDC) with **phishing-resistant MFA**; RBAC roles (CS agent, ops lead, finance, admin);
  just-in-time elevation for refunds above thresholds and for viewing P0 PII; every action audited (NFR §6).

### Data
- Identity data in the `accounts` cluster (ADR-0007); phone numbers encrypted at rest with a blind index for lookup.
- Account deletion flow meets REG-03 (with legally required retention exceptions for trips/ledger).

## Consequences
**Positive** — no per-MAU fees; fraud controls integrated where they matter; fast local token verification.
**Negative / risks** — we own a security-critical service (requires security review, pen test before launch);
SMS/WhatsApp provider reliability and cost need monitoring.

## Validation
- Pen test of OTP and token flows before launch; OTP-pumping simulation stays within spend alarms.
- Refresh-token reuse test revokes the family within one request.
- Load: 2× peak login burst (morning commute + app update day) with p99 OTP send < 3 s.
