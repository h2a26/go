# TSD — Identity (`identity`)

| | |
|---|---|
| Status | Draft — needs security review and pen test before launch (ADR-0013) |
| FSD | [Rider](../03-fsd/05-rider.md) (sign-in, consent, deletion), [Driver](../03-fsd/06-driver.md) (device rules, step-up), [Ops console](../03-fsd/08-ops-console.md) (staff access) |
| ADRs | 0001, 0006, 0013 |
| Stores | Aurora `accounts`, schema `identity`; `valkey-edge` (OTP, rate limits, deny-list); S3 + CloudFront (JWKS mirror) |

## 1. Responsibilities
**Does:** phone OTP sign-in for riders and drivers (WhatsApp and SMS), access and refresh tokens, device binding and
one-active-device rules, step-up, signing keys and JWKS, consents, rider profile basics, account deletion, session
revocation, OTP abuse controls.
**Does not:** staff sign-in (ops-bff is an OIDC client of the company IdP, ADR-0013), driver eligibility and liveness
checks (driver-supply), authorisation decisions inside services (claims + Istio policies).

Identity is called **only** at sign-in, refresh and step-up (context map rule 3). Every other service verifies tokens
locally with `internal/authn`.

## 2. API (`rh.identity.v1.IdentityService`, gRPC; exposed to apps through rider-bff and driver-bff)

| RPC | Caller | Notes |
|---|---|---|
| `StartOtp(phone, role, device_id, attestation, channel_pref, lang)` | BFFs | Risk check → challenge; WhatsApp first, SMS fallback (§5.1) |
| `ResendOtp(challenge_id, channel)` | BFFs | After 30 s; switches channel |
| `VerifyOtp(challenge_id, code, device_id, device_info)` | BFFs | Creates user on first sign-in; returns tokens (§5.2). `device_id` must match the one `StartOtp` was called with |
| `Refresh(refresh_token, device_id, request_id, attestation?)` | BFFs | Rotation with reuse detection (§5.3); a fresh attestation updates `devices.attested_at` and the `att_at` claim (driver apps send one at least every 20 h) |
| `Logout(session_id)` | BFFs | Revokes the token family; with the user's access token forwarded, only that token's own `sid` |
| `StartStepUp(user_id, purpose)` / `CompleteStepUp(challenge_id, code)` | BFFs | OTP to the account's phone; short-lived token with `acr=step_up` (§5.5) |
| `ConfirmDevice(driver_id, device_id)` | driver-supply | After liveness passes on a new driver device (§5.4) |
| `RevokeSessions(user_id, reason, lock?)` | ops-bff, trust-safety | Revokes all families, adds `sub` to deny-list; `lock=true` sets `LOCKED` (no new sign-in) and emits `AccountLocked` |
| `RecordConsent(user_id, doc, version)` / `ListConsents` | BFFs | RID-FR-03 |
| `RequestDeletion(user_id)` / `CancelDeletion` | rider-bff, driver-bff | RID-FR-05 (§5.7) |
| `GetProfile` / `UpdateProfile(name)` | rider-bff | The caller's own name (§5.9). Email, language and emergency contacts (RID-FR-02) come later |
| `GetRiderName(rider_id)` | driver-bff | The name of the rider on the driver's trip (§5.9) |
| `GetContactPoints(user_id, purpose)` | notification | Decrypted phone (and email) for one send; emergency contacts only for `purpose=SOS`; every call logged with purpose |

HTTP: `GET /.well-known/jwks.json` — served from an S3 object behind CloudFront that identity rewrites on key
rotation, so verification never depends on identity being up (§5.6).

`ErrorInfo.reason`: `OTP_RATE_LIMITED`, `OTP_INVALID`, `OTP_EXPIRED`, `OTP_LOCKED`, `PHONE_NOT_ALLOWED`,
`ATTESTATION_FAILED`, `REFRESH_REUSED`, `REFRESH_EXPIRED`, `SESSION_REVOKED`, `DEVICE_NOT_CONFIRMED`, `STEP_UP_REQUIRED`,
`ACCOUNT_LOCKED` (sign-in to a `LOCKED` account), `DEVICE_NOT_FOUND` (`ConfirmDevice` for a device the driver never
signed in on). `internal/authn` refuses access tokens with `TOKEN_INVALID`, `TOKEN_EXPIRED` or `SESSION_REVOKED`.

Apps **must** tell two refresh failures apart: `UNAUTHENTICATED` (reasons above) signs the user out; `UNAVAILABLE`
or `DEADLINE_EXCEEDED` keeps the current session and retries with backoff (§5.8).

### Access token (JWT, ES256, 15 min)
```json
{ "iss": "https://auth.<domain>", "sub": "<user uuid>", "role": "rider|driver", "sid": "<token family id>",
  "device_id": "<id>", "city": "KUL", "acr": "otp|step_up", "dev_ok": true,
  "att": "PASSED|FAILED|UNKNOWN", "att_at": 0,
  "iat": 0, "exp": 0, "jti": "<uuid>", "kid": "<header>", "tv": 1 }
```
`att` and `att_at` copy the device's latest attestation verdict and time, so driver-supply can check attestation
freshness at go-online without calling identity.
`dev_ok=false` marks a driver on an unconfirmed device: driver-bff allows only the liveness and profile endpoints.

## 3. Data model

```sql
CREATE TABLE users (
  id uuid PRIMARY KEY, role text NOT NULL,                     -- RIDER | DRIVER (one phone may hold one of each)
  phone_enc bytea NOT NULL, phone_bidx bytea NOT NULL,         -- P1: KMS field encryption + HMAC blind index
  status text NOT NULL,                                        -- ACTIVE | LOCKED | PENDING_DELETION | DELETED
  lang text NOT NULL DEFAULT 'ms', created_at timestamptz NOT NULL, deleted_at timestamptz
);
CREATE UNIQUE INDEX users_phone_role ON users (phone_bidx, role) WHERE status <> 'DELETED';

CREATE TABLE profiles (user_id uuid PRIMARY KEY REFERENCES users, name_enc bytea, email_enc bytea,  -- P1
  emergency_contacts_enc bytea, updated_at timestamptz NOT NULL);

CREATE TABLE devices (
  id text NOT NULL, user_id uuid NOT NULL REFERENCES users, platform text NOT NULL, model text,
  app_version text, attestation text NOT NULL,                 -- PASSED | FAILED | UNKNOWN
  attested_at timestamptz, confirmed boolean NOT NULL,         -- drivers: liveness confirmed (§5.4)
  first_seen timestamptz NOT NULL, last_seen timestamptz NOT NULL, PRIMARY KEY (user_id, id)
);

CREATE TABLE token_families (                                  -- one per signed-in device session
  id uuid PRIMARY KEY, user_id uuid NOT NULL, device_id text NOT NULL,
  created_at timestamptz NOT NULL, expires_at timestamptz NOT NULL,
  revoked_at timestamptz, revoke_reason text
);
CREATE INDEX token_families_user ON token_families (user_id) WHERE revoked_at IS NULL;

CREATE TABLE refresh_tokens (
  hash bytea PRIMARY KEY,                                      -- SHA-256 of the opaque 256-bit token
  family_id uuid NOT NULL REFERENCES token_families, parent_hash bytea,
  issued_at timestamptz NOT NULL, used_at timestamptz, expires_at timestamptz NOT NULL
);
CREATE INDEX refresh_tokens_family ON refresh_tokens (family_id);

CREATE TABLE signing_keys (kid text PRIMARY KEY, alg text NOT NULL, public_jwk jsonb NOT NULL,
  private_enc bytea NOT NULL, state text NOT NULL,             -- PUBLISHED | ACTIVE | RETIRING | RETIRED
  publish_at timestamptz NOT NULL, activate_at timestamptz NOT NULL, retire_at timestamptz);

CREATE TABLE consents (user_id uuid NOT NULL, doc text NOT NULL, version text NOT NULL,
  accepted_at timestamptz NOT NULL, withdrawn_at timestamptz, PRIMARY KEY (user_id, doc, version));
-- plus outbox (conventions §4). Used refresh tokens are pruned 7 days after family expiry.
```

### Valkey keys (`valkey-edge`)

| Key | Content / TTL |
|---|---|
| `otp:{challenge_id}` | `code_hmac, phone_bidx, role, device_id, attempts, channel, sent_at` · `IDN-P-01` |
| `otpl:{phone_bidx}` | lock after `IDN-P-02` failed attempts · 15 min |
| `rl:otp:{dim}:{value}` | sliding-window counters for phone, device, IP /24, number prefix (`IDN-P-03`) |
| `otpspend:{hour}` | estimated OTP spend (alarm source) · 48 h |
| `rfr:{family_id}:{request_id}` | encrypted response of a successful refresh, for client retries from the same device · 30 s |
| `deny:sub:{user_id}` / `deny:sid:{family_id}` | revocation time; verifiers reject tokens with `iat` ≤ it, so a later sign-in still works · 15 min + `IDN-P-05` + 5 min (outlives tokens accepted under incident grace) |

## 4. Events

| Produces | Topic | Consumers |
|---|---|---|
| `AccountCreated`, `AccountDeletionRequested`, `AccountDeleted`, `AccountLocked` | `identity.account.lifecycle.v1` | driver-supply, trip, payments, maps, notification, trust-safety, lake (deletion fan-out) |
| `SessionRevoked{user_id, sid?, reason}` | `identity.session.revoked.v1` | device-gateway (close live streams), push-router (drop inbox) |
| `ConsentChanged` | `identity.account.lifecycle.v1` | notification (marketing opt-in) |

| Consumes | Effect |
|---|---|
| `supply.driver.status.v1` `DriverSuspended` (deactivation) | Revoke driver sessions when ops deactivates (not for document expiry) |

## 5. Key algorithms

### 5.1 OTP start (anti-abuse first)
1. Normalise to E.164; launch allowlist `+60` mobile ranges only; block premium and non-mobile ranges → `PHONE_NOT_ALLOWED`.
2. Rate limits (`IDN-P-03`): per phone, device, IP /24 and 4-digit number prefix; prefix velocity catches SMS pumping
   on number blocks.
3. Risk score from attestation verdict (Play Integrity / App Attest), device age, IP reputation, recent failures.
   High risk → WhatsApp only (pumping attacks target SMS) or reject; no CAPTCHA (ADR-0013).
4. Code: 6 digits from `crypto/rand`; store `HMAC-SHA256(pepper, challenge_id ‖ code)`; the pepper is in
   Secrets Manager.
5. Send via notification's OTP lane (dedicated high-priority queue): WhatsApp auth template first when preferred,
   SMS provider A, failover to provider B on error or 10 s without a delivery receipt.
6. Spend alarm: if `otpspend` for the hour exceeds `IDN-P-08`, new SMS sends are restricted to WhatsApp and
   known devices until on-call acknowledges.

- **Probe numbers** (production synthetic monitoring, [observability](../05-cross-cutting/observability.md) §8): a
  short configured list of numbers that send no OTP and accept a fixed code from Secrets Manager; they sign in only to
  accounts flagged as probes, and each use is logged.

### 5.2 Verify and sign-in
Constant-time compare; `attempts+1`; on `IDN-P-02` failures lock the phone. On success, in one transaction:
create the user (first sign-in) → upsert the device → new `token_families` row → first refresh token → outbox
`AccountCreated` if new. Then sign the access token.
- Rider: at most `IDN-P-06` active families; the oldest is revoked when exceeded.
- Driver on a **known, confirmed** device: full token. On a **new** device: token with `dev_ok=false` (§5.4).

### 5.3 Refresh rotation with reuse detection
```sql
BEGIN;
SELECT t.*, f.revoked_at, f.device_id FROM refresh_tokens t JOIN token_families f ON f.id = t.family_id
 WHERE t.hash = $hash FOR UPDATE OF t;
-- missing or expired → REFRESH_EXPIRED; family revoked → SESSION_REVOKED; device_id mismatch → treat as reuse
-- used_at IS NOT NULL → REUSE: revoke family, deny:sid, outbox SessionRevoked → REFRESH_REUSED
UPDATE refresh_tokens SET used_at = now() WHERE hash = $hash;
INSERT INTO refresh_tokens (hash, family_id, parent_hash, issued_at, expires_at) VALUES ($new, ...);
COMMIT;
```
- **Client retry is not reuse:** the client sends a `request_id` with each refresh. A repeat within 30 s with the
  same `request_id` and device returns the cached response from `rfr:{family_id}:{request_id}` instead of tripping reuse
  detection (lost responses on mobile networks are common).
- Refresh tokens expire `IDN-P-04` after issue of the family (absolute), not sliding.

### 5.4 Driver device binding (DRV-BR-04)
New-device sign-in → `dev_ok=false` token → driver-bff only allows the liveness flow → driver-supply runs the
selfie liveness and face match → `identity.ConfirmDevice(driver, device)` → in one transaction mark the device
confirmed and **revoke every other driver family** (one active device), outbox `SessionRevoked` for the old device
(the gateway drops its stream) → next refresh returns `dev_ok=true`.
- Any new-device sign-in (rider or driver) sends a notice by push to the previous device and by SMS to the account
  phone: device model, time and a "Not you?" link that locks the account through support (threat model TM-01).

### 5.5 Step-up
`StartStepUp(purpose)` sends an OTP to the account phone (not one supplied by the client). Success issues a 10-min
access token (`IDN-P-07`) with `acr=step_up` and `purpose`. Built with payments slice E3a for the purpose
`BANK_ACCOUNT` (payments TSD §5.14): the BFFs call it with the user's token forwarded, the session must still be
open, and a step-up challenge cannot sign in (nor a sign-in challenge step up). Required for: bank account change (PAY-BR-08), phone
number change, account deletion, adding a payment method after a recent new-device sign-in.

### 5.6 Signing keys and JWKS
- ES256 keys generated in the service, private key encrypted with KMS, monthly rotation:
  `PUBLISHED` (in JWKS ≥ 24 h before use) → `ACTIVE` → `RETIRING` (kept in JWKS for 24 h) → `RETIRED`.
- On every state change identity writes `jwks.json` to S3 (versioned bucket); CloudFront serves it.
- `internal/authn` caches the JWKS in memory, refreshes every 10 min, and on an unknown `kid` (at most once per minute).
  The last good JWKS is also baked into each service's config at deploy, so a cold start during an identity and S3
  outage still verifies tokens.

### 5.7 Account deletion (RID-FR-05, REG-03)
`RequestDeletion` (step-up) → `PENDING_DELETION`, sessions revoked, `AccountDeletionRequested` → after `RID-P-01`
without cancellation → `AccountDeleted`. Each owner service deletes or anonymises its own data and keeps what law
requires (trips and ledger under retention, pseudonymised). Identity drops phone ciphertext and blind index, keeps
a tombstone row for audit.

### 5.8 Identity outage policy (resolves HLA gap F14)

**Problem:** access tokens live 15 min. If identity cannot refresh tokens, every active rider and driver is signed out
within 15 min — including drivers in the middle of trips.

**Decision — three layers:**

| Layer | Mechanism |
|---|---|
| 1. Keep identity up | Availability target **99.95%** (same as the booking path, because refresh is on it every 15 min). Refresh depends only on Aurora `accounts` and `valkey-edge`, never on SMS/WhatsApp or other services; refresh and sign-in run in **separate deployments** so an OTP storm cannot starve refresh. `valkey-edge` loss degrades refresh only to "no retry cache". |
| 2. Clients ride out short failures | On `UNAVAILABLE` the app keeps its session and retries refresh with backoff (§2). Verifiers already accept tokens up to 60 s past `exp` (clock skew). |
| 3. Incident grace at verifiers | When the **`authn.expiry_grace`** flag is on, `internal/authn` accepts tokens expired by up to `IDN-P-05` (default 2 h, max 6 h) for **non-sensitive** operations. |

Rules for incident grace:
- **Flag source is independent of identity:** AWS AppConfig feature flag, polled by `internal/authn` every 30 s. Turned on
  automatically by a CloudWatch alarm on the **BFFs' client-side** refresh error rate (> 20% for 2 min — identity's own
  metrics vanish when it is down) through an AppConfig deployment, and
  manually by on-call; turned off manually after recovery. Every change is audited and pages Security.
- **Covered:** trip actions, offers, location, device connection (`Sync()`, reconnect), quotes and booking, trip
  history. **Never covered (fresh token required):** adding payment methods, bank or payout changes, phone change,
  account deletion, anything needing `acr=step_up`, and all ops-bff calls (staff use the IdP, not identity).
- Still enforced during grace: signature, issuer, deny-list (`deny:sub`, `deny:sid`) when `valkey-edge` is
  reachable, and `device_id` claim equal to the device header.
- Sign-in for new users is down during the incident; this is accepted.
- Grace requests are counted (`rh_authn_grace_accepted_total`) and listed in the incident report.

This keeps NFR §6 ("short-lived JWTs ≤ 15 min") as the normal rule; grace is a declared-incident exception.

### 5.9 The name a driver calls (RID-FR-02)
A driver calls out a name at the kerb, so the app asks for exactly that: **"What should your driver call you?"** It is
one field, and the driver sees what the rider typed. It is not a legal name, and we do not work out a first name from a
full one: "Tan Mei Ling" and "Muhammad Hafiz bin Osman" do not start with the name that people use.

- **Rules:** 1 to 40 characters after trimming, with runs of spaces made one. Letters and marks of any script, spaces and
  `' ’ - . @ /` ("Aisyah @ Ecah", "Kumar a/l Raju"), and at least one letter. No digits, so it can hold no phone number.
  Otherwise `NAME_INVALID`.
- **Kept** in `profiles.name_enc` (P1, field encryption with the user's ID in the AAD). Never in a log, a trace, an event
  or a token. Account deletion removes it (§5.7).
- **Own name:** `GetProfile` and `UpdateProfile` take the user from the access token and refuse a closed session, as
  `StartStepUp` does.
- **The driver's side:** `GetRiderName` is for driver-bff only, which asks with the `rider_id` of the trip that the trip
  service says is this driver's active one. So a driver gets the name after accepting and loses it when the trip ends; an
  offer never has it. The name is in one database only, and a correction shows at once.
- **Without an answer** in 300 ms, or without a name, the trip goes to the driver without it, and the app shows the
  trip's code as before.

## 6. Failure modes

| Failure | Behaviour |
|---|---|
| Identity pods down | §5.8: clients keep sessions, alarm enables grace within ~3 min; booking and trips continue |
| Aurora `accounts` writer failover | Refresh `UNAVAILABLE` < 60 s; clients retry; no sign-outs |
| `valkey-edge` down | OTP start/verify fail (OTP state is there); refresh works without retry cache; deny-list not checkable → revocations rely on 15-min expiry (logged) |
| SMS provider A down | Failover to B; WhatsApp unaffected |
| WhatsApp and both SMS providers down | New sign-ins fail; existing sessions unaffected |
| SMS pumping attack | Prefix velocity limits + spend alarm (§5.1); WhatsApp-only mode |
| Key compromise | Emergency rotation: publish new key, mark old `RETIRED` immediately, revoke all families signed in the exposure window; all users re-sign in |

## 7. SLOs, capacity and scaling
- `Refresh` p99 < 50 ms; `VerifyOtp` p99 < 100 ms; OTP delivered p99 < 3 s (ADR-0013 validation).
- Load: ~200k concurrently active users refresh every ~13 min → ~250 refresh/s; 2× with app-update or commute
  bursts → plan 1k/s. OTP starts: ~20/s normal, 200/s on app-update day.
- Deployments: `identity-session` (refresh, logout, revoke, JWKS publisher) 3 pods min; `identity-signin` (OTP,
  step-up) 3 pods min, separate HPA.

## 8. Configuration (parameters owned)

| ID | Name | Default | Scope |
|---|---|---|---|
| IDN-P-01 | OTP validity | 5 min | global |
| IDN-P-02 | OTP attempts before lock | 5 | global |
| IDN-P-03 | OTP rate limits (phone / device / IP /24 / prefix) | 5 per h / 10 per h / 30 per h / velocity alarm | global |
| IDN-P-04 | Refresh family lifetime | 60 days | per role |
| IDN-P-05 | Incident grace past token expiry | 2 h (max 6 h) | global |
| IDN-P-06 | Max active rider devices | 3 | global |
| IDN-P-07 | Step-up token lifetime | 5 min (ADR-0021 D8, 2026-12-17) | global |
| IDN-P-08 | OTP spend alarm per hour | to set with Finance | global |

These are `internal/params` sets (conventions §7) with four-eyes for IDN-P-05 and IDN-P-03.

## 9. Observability
`rh_identity_otp_sent_total{channel,provider,result}`, `rh_identity_otp_conversion_ratio`, `rh_identity_otp_spend_minor`,
`rh_identity_refresh_total{result}`, `rh_identity_reuse_detected_total`, `rh_identity_active_families`,
`rh_authn_verify_total{result}` (in `internal/authn`, every service), `rh_authn_grace_accepted_total`.
Alerts: refresh error rate > 5% for 2 min (page); reuse detections spike; OTP conversion < 60% for 15 min (delivery
problem or attack); spend alarm.

## 10. Security and privacy
- Phone numbers and emails field-encrypted with KMS; lookups via HMAC blind index (pepper in Secrets Manager).
- Logs never contain phones, OTPs or tokens; `sub` and `sid` only.
- Only BFFs, driver-supply (`ConfirmDevice`), ops-bff, trust-safety (`RevokeSessions`) and notification
  (`GetContactPoints`) may call identity (Istio authorization by SPIFFE ID).
- Threat model, ASVS L2 review and external pen test before launch (Phase 5).

## 11. Testing
- Refresh reuse: replaying a used token revokes the family in the same request (ADR-0013 validation); concurrent
  refresh with the same `request_id` returns one rotation.
- Property test on the token family state machine (issue, rotate, reuse, revoke, expire).
- OTP pumping simulation against staging limits; spend alarm fires within one hour bucket.
- Game day: stop identity for 45 min at peak in staging; verify grace turns on automatically, no driver is signed out
  mid-trip, and sensitive endpoints reject expired tokens.

## 12. Implementation status
Built in `services/identity` (local only, `ENV=local`): `StartOtp`, `VerifyOtp`, `Refresh` (reuse detection and the
30 s retry cache), `Logout`, `ConfirmDevice`, `RevokeSessions`, the ES256 signing key and `GET /.well-known/jwks.json`
(served by identity itself, port 9202 locally), the deny-list, `AccountCreated` / `AccountLocked` / `SessionRevoked`
through the outbox, and `internal/authn` for every service. The tests of §11 run against PostgreSQL and Valkey
(`make test-integration`), except the pumping simulation and the game day.

Local stand-ins: `adapters/localcrypto` (on `internal/fieldcrypt`) derives the phone encryption key, the blind-index and OTP peppers and the
signing-key wrap from one local secret (`IDENTITY_LOCAL_SECRET`) where production uses KMS and Secrets Manager;
`adapters/devotp` sends nothing and can use a fixed code (`IDENTITY_DEV_OTP`). Rate limits are per phone and per device
only, approximating the sliding window from two fixed windows.

Built in hardening round 1 (`docs/06-delivery/hardening.md`): the BFFs forward the client IP as `x-client-ip` (trusted only from
rider-bff and driver-bff), and `StartOtp` limits it per IPv4 /24 or IPv6 /48 (30 an hour); the number-prefix count
(first 6 E.164 digits, 100 an hour) is an alarm only (`OTP prefix velocity exceeded`), since one busy range must not
lock out a whole operator (IDN-P-03).

The IDN-P values in use (01–06, plus the access-token lifetime and resend delay) are the `identity` set in
`internal/params`, four-eyes for the whole set (stricter than §8, which asks it for IDN-P-03 and 05 only), changed
through ops-bff. Validation keeps revocation sound across changes: the access-token lifetime is at most 1 h and the
incident grace at least 1 h, so a deny entry written after the lifetime is shortened still outlives every token
issued under the longer one; a resend must come before the code expires. Each `StartOtp` and `VerifyOtp` reads one
version for the whole step.

`AccountCreated` carries `device_id` and `phone_range` (`NumberPrefix`, kept on the challenge) for trust-safety's
sign-up counts (SAF-BR-05, trust-safety TSD §13.12).

Not built yet: `ResendOtp`, risk scoring, the OTP spend alarm, step-up for purposes other than `BANK_ACCOUNT` (built with payments E3a, §5.5), consents, the rest of the profile (email, language, emergency contacts), deletion, `GetContactPoints`, the `DriverSuspended` consumer, key
rotation and the S3/CloudFront JWKS publisher, incident grace switching (§5.8), the §9 metrics other than
`rh_authn_*`, pruning of used refresh tokens, and the split into `identity-session` and `identity-signin` deployments.

## 13. Open questions
1. WhatsApp vs SMS as default channel — cost and delivery rates per provider in Malaysia.
2. Age verification approach for RID-BR-05 (Legal).
3. Whether riders may hold many devices or also follow a single-device rule.
