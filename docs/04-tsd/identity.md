# TSD — Identity (`identity`)

| | |
|---|---|
| Status | Built, runs locally; what is missing is in §12. Needs a security review and a pen test before launch (ADR-0013) |
| FSD | [Rider](../03-fsd/05-rider.md) (sign-in, consent, deletion), [Driver](../03-fsd/06-driver.md) (device rules, step-up), [Ops console](../03-fsd/08-ops-console.md) (staff access) |
| ADRs | 0001, 0006, 0013 |
| Stores | Aurora `accounts`, schema `identity`; `valkey-edge` (OTP, rate limits, deny-list) |

## 1. Responsibilities
**Does:** phone OTP sign-in for riders and drivers (WhatsApp and SMS), access and refresh tokens, device binding and
one-active-device rules, step-up, signing keys and JWKS, the rider's name, session revocation, OTP abuse controls. Consents
and account deletion will be here too (not built). **Does not:** staff sign-in (ops-bff is an OIDC client of the company
IdP, ADR-0013), driver eligibility and liveness checks (driver-supply), authorisation decisions inside services (token
claims and `internal/rpcpolicy`).

Identity is called **only** at sign-in, refresh and step-up (context map rule 3). Every other service verifies tokens
locally with `internal/authn`.

## 2. API (`rh.identity.v1.IdentityService`, gRPC; exposed to apps through rider-bff and driver-bff)

| RPC | Caller | Notes |
|---|---|---|
| `StartOtp(phone, role, device_id, attestation, channel_pref, lang)` | BFFs | Limits → challenge (§5.1). Asking again is the same call, after 30 s |
| `VerifyOtp(challenge_id, code, device_id, device_info)` | BFFs | Creates user on first sign-in; returns tokens (§5.2). `device_id` must match the one `StartOtp` was called with |
| `Refresh(refresh_token, device_id, request_id, attestation?)` | BFFs | Rotation with reuse detection (§5.3); a fresh attestation updates `devices.attested_at` and the `att_at` claim (driver apps send one at least every 20 h) |
| `Logout(session_id)` | BFFs | Revokes the token family; with the user's access token forwarded, only that token's own `sid` |
| `StartStepUp(user_id, purpose)` / `CompleteStepUp(challenge_id, code)` | BFFs | OTP to the account's phone; short-lived token with `acr=step_up` (§5.5) |
| `ConfirmDevice(driver_id, device_id)` | driver-supply | After liveness passes on a new driver device (§5.4) |
| `RevokeSessions(user_id, reason, lock?)` | nobody yet; ops-bff when its screen exists | Revokes all families, adds `sub` to deny-list; `lock=true` sets `LOCKED` (no new sign-in) and emits `AccountLocked` |
| `GetProfile` / `UpdateProfile(name)` | rider-bff | The caller's own name (§5.9). Email, language and emergency contacts (RID-FR-02) come later |
| `GetRiderName(rider_id)` | driver-bff | The name of the rider on the driver's trip (§5.9) |

HTTP: `GET /.well-known/jwks.json`, served by identity itself (port 9202 locally). In AWS: an S3 object behind CloudFront,
so that verification never depends on identity being up (§5.6).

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
`dev_ok=false` marks a driver on an unconfirmed device: going online answers `LIVENESS_REQUIRED` until the selfie check passes
(§5.4).

## 3. Data model

The tables are in `services/identity/migrations`.

| Table | Holds | Rules |
|---|---|---|
| `users` | Role, status, language, sealed phone number | The number is sealed (P1) and found by a blind index; one account per number **and role** |
| `profiles` | The rider's name, sealed | Columns for email exist, unused |
| `devices` | Platform, model, app version, last attestation and its time, confirmed or not | Per user and device |
| `token_families` | One signed-in device session: end, revoked when and why | – |
| `refresh_tokens` | Hash of each token, its family and parent, used when | Never the token itself |
| `signing_keys` | ES256 keys, the private part sealed, and their state | – |
| `consents` | Document, version, time | Empty: not built |

### Valkey keys (`valkey-edge`)

| Key | Content / TTL |
|---|---|
| `otp:{challenge_id}` | `code_hmac, phone_bidx, role, device_id, attempts, channel, sent_at` · `IDN-P-01` |
| `otpl:{phone_bidx}` | lock after `IDN-P-02` failed attempts · 15 min |
| `rl:otp:{dim}:{value}` | sliding-window counters for phone, device, IP /24, number prefix (`IDN-P-03`) |
| `rfr:{family_id}:{request_id}` | encrypted response of a successful refresh, for client retries from the same device · 30 s |
| `deny:sub:{user_id}` / `deny:sid:{family_id}` | revocation time; verifiers reject tokens with `iat` ≤ it, so a later sign-in still works · 15 min + `IDN-P-05` + 5 min (outlives tokens accepted under incident grace) |

## 4. Events

`AccountCreated` (with device and number range, for trust-safety's count of sign-ups, SAF-BR-05) and `AccountLocked` in
`identity.account.lifecycle.v1`, `SessionRevoked` in `identity.session.revoked.v1`, on which the gateway closes the live
stream. All through the outbox. Identity reads no events. Readers: [system map](../02-hla/system-map.md#2-events).

## 5. Key algorithms

### 5.1 OTP start (anti-abuse first)
1. Normalise to E.164; launch allowlist `+60` mobile ranges only; block premium and non-mobile ranges → `PHONE_NOT_ALLOWED`.
2. Rate limits (`IDN-P-03`): per phone, device, IP /24 and 4-digit number prefix; prefix velocity catches SMS pumping
   on number blocks.
3. Code: 6 digits from `crypto/rand`; stored as `HMAC-SHA256(pepper, challenge_id ‖ code)`. No CAPTCHA (ADR-0013).
4. Sending is a stand-in (`adapters/devotp`): nothing is sent, and `IDENTITY_DEV_OTP` can fix the code.

Limits: 5 an hour per phone, 10 per device, 30 per address range (IPv4 /24, IPv6 /48, from the `x-client-ip` that only the
BFFs may set). A count per number range (100 an hour) only raises an alarm: one busy range must not lock out a whole
operator.

With real messages (not built): WhatsApp first and SMS by a second provider after 10 s without a receipt; a risk score that
sends high risk to WhatsApp only; an alarm on the money spent per hour (`IDN-P-08`); a few **probe numbers** for production
checks that get no message and accept a fixed code ([observability](../05-cross-cutting/observability.md) §8).

### 5.2 Verify and sign-in
The try is **counted first, in one step in Valkey, and compared after** (constant time), so guesses sent at the same moment
cannot pass the limit together. `IDN-P-02` failures lock the phone for 15 min. Step-up codes go the same way. On success, in
one transaction: create the user (first sign-in) → upsert the device → new `token_families` row → first refresh token →
outbox `AccountCreated` if new. Then sign the access token.
- Rider: at most `IDN-P-06` active families; the oldest is revoked when exceeded.
- Driver on a **known, confirmed** device: full token. On a **new** device: token with `dev_ok=false` (§5.4).

### 5.3 Refresh rotation with reuse detection
One transaction locks the token **and its family**, so a refresh and a revocation cannot cross:
- missing or expired → `REFRESH_EXPIRED`; family revoked → `SESSION_REVOKED`; a `LOCKED` user is refused;
- used before, or another device → **reuse**: the family is revoked, its access tokens go on the deny-list, `REFRESH_REUSED`;
- else the token is marked used and a new one is written.

The deny-list entry carries the time **after** the commit, so it also covers a token handed out a moment earlier.
- **Client retry is not reuse:** the client sends a `request_id` with each refresh. A repeat within 30 s with the
  same `request_id` and device returns the cached response from `rfr:{family_id}:{request_id}` instead of tripping reuse
  detection (lost responses on mobile networks are common).
- Refresh tokens expire `IDN-P-04` after issue of the family (absolute), not sliding.

### 5.4 Driver device binding (DRV-BR-04)
New-device sign-in → `dev_ok=false` token → driver-bff only allows the liveness flow → driver-supply runs the
selfie liveness and face match → `identity.ConfirmDevice(driver, device)` → in one transaction mark the device
confirmed and **revoke every other driver family** (one active device), outbox `SessionRevoked` for the old device
(the gateway drops its stream) → next refresh returns `dev_ok=true`.
- Not built (needs notification): a notice of a new-device sign-in to the previous device and the account's phone, with a
  way to lock the account (threat model TM-01).

### 5.5 Step-up
`StartStepUp(purpose)` sends an OTP to the account phone (not one supplied by the client). Success issues a 10-min access
token (`IDN-P-07`) with `acr=step_up` and `purpose`. Built with payments slice E3a for the purpose `BANK_ACCOUNT` (payments
TSD §5.14): the BFFs call it with the user's token forwarded, the session must still be open, and a step-up challenge cannot
sign in (nor a sign-in challenge step up). Later also for a new phone number, account deletion, and adding a card soon after
a sign-in on a new device.

### 5.6 Signing keys and JWKS
- ES256 keys made in the service, the private part sealed. `internal/authn` keeps the key set in memory and renews it in the
  background every 10 min, so no request waits for it; an unknown `kid` asks at once, at most once a minute.
- **Rotation is not built**: the first key stays active. The design: `PUBLISHED` (24 h in the key set before use) → `ACTIVE`
  → `RETIRING` (24 h) → `RETIRED`, monthly, with the set written to S3 and a copy in each service's configuration.

### 5.7 Account deletion (RID-FR-05, REG-03): not built
Waits for Legal (what must be kept, and how long). The design: step-up → `PENDING_DELETION`, sessions revoked → after
`RID-P-01` without a change of mind, `AccountDeleted`, and each owner deletes or anonymises its own data. Identity drops the
number and keeps a tombstone.

### 5.8 Identity outage policy (resolves HLA gap F14)

**Problem:** access tokens live 15 min. If identity cannot refresh tokens, every active rider and driver is signed out
within 15 min — including drivers in the middle of trips.

**Decision — three layers:**

| Layer | Mechanism |
|---|---|
| 1. Keep identity up | Availability target **99.95%** (same as the booking path, because refresh is on it every 15 min). Refresh depends only on Aurora `accounts` and `valkey-edge`, never on SMS/WhatsApp or other services; refresh and sign-in run in **separate deployments** so an OTP storm cannot starve refresh. `valkey-edge` loss degrades refresh only to "no retry cache". |
| 2. Clients ride out short failures | On `UNAVAILABLE` the app keeps its session and retries refresh with backoff (§2). Verifiers already accept tokens up to 60 s past `exp` (clock skew). |
| 3. Incident grace at verifiers | When the **`authn.expiry_grace`** flag is on, `internal/authn` accepts tokens expired by up to `IDN-P-05` (default 2 h, max 6 h) for **non-sensitive** operations. |

**Layer 3 cannot be switched on today.** `internal/authn` can accept grace, but no service sets it. The switch comes with AWS.

Rules for incident grace:
- **The switch must not depend on identity:** an AWS AppConfig flag, read every 30 s. On by an alarm on the BFFs' refresh
  errors (> 20 % for 2 min; identity's own metrics vanish when it is down) or by on-call; off by hand. Every change is
  audited and pages Security.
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
| Identity down | §5.8: apps keep their sessions and retry. **Without the grace switch, everyone is signed out of the services after about 15 min** |
| Aurora `accounts` writer failover | Refresh `UNAVAILABLE` < 60 s; clients retry; no sign-outs |
| `valkey-edge` down | OTP start/verify fail (OTP state is there); refresh works without retry cache; deny-list not checkable → revocations rely on 15-min expiry (logged) |
| No message can be sent | New sign-ins fail; existing sessions unaffected |
| A signing key is stolen | New key, old one `RETIRED` at once, all sessions of that time revoked (by hand until rotation is built) |

## 7. SLOs, capacity and scaling
- `Refresh` p99 < 50 ms; `VerifyOtp` p99 < 100 ms; OTP delivered p99 < 3 s (ADR-0013 validation).
- Load: ~200k concurrently active users refresh every ~13 min → ~250 refresh/s; 2× with app-update or commute
  bursts → plan 1k/s. OTP starts: ~20/s normal, 200/s on app-update day.
- In AWS two deployments, so that a storm of sign-ins cannot starve refresh: session (refresh, logout, revoke) and sign-in
  (OTP, step-up), 3 pods each at least. Today one program.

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

IDN-P-01 to 06, the life of an access token and the wait before a new code are the set `identity` in `internal/params`,
changed by two people. Checks keep revocation sound: an access token lives at most 1 h and the grace is at least 1 h, so a
deny entry outlives every token it must stop.

## 9. Observability
`rh_authn_verify_total{result}` and `rh_authn_grace_accepted_total`, in every service. Identity has no metrics of its own
yet beyond the kit's; worth adding first: codes sent and turned into sign-ins, refreshes by result, reuse found.

## 10. Security and privacy
- Phone numbers and names are sealed (`internal/fieldcrypt`); numbers are found by a blind index. Locally every key comes
  from one secret (`IDENTITY_LOCAL_SECRET`); in AWS from KMS and Secrets Manager.
- Logs never contain phones, OTPs or tokens; `sub` and `sid` only.
- Only the BFFs and driver-supply (`ConfirmDevice`) may call identity (SPIFFE ID, `internal/rpcpolicy`).
- Threat model, ASVS L2 review and external pen test before launch (Phase 5).

## 11. Testing
Built: reuse revokes the family in the same request; the same `request_id` twice gives one rotation; many guesses at once
stay within the limit; a refresh racing a revocation; the family state machine as a property test. To do: a pumping
simulation, and a game day with identity stopped for 45 min.

## 12. Built and not built
Built: everything above that is not marked. `identity serve | migrate`, `make run-identity`.

| Not built | Needs |
|---|---|
| Sending codes (WhatsApp, SMS), risk score, spend alarm, notice of a new device, probe numbers | notification and its providers |
| Consents (RID-FR-03), account deletion (RID-FR-05) | The legal texts and periods |
| Email, language, emergency contacts (RID-FR-02) | Receipts by email; who is told at an SOS |
| Key rotation, the public copy of the key set, the grace switch (§5.8) | AWS phase |
| Ending the sessions of a deactivated driver; a staff screen for `RevokeSessions` | Ops web app. A deactivated driver cannot go online meanwhile |
| Deleting used refresh tokens and ended families | A retention period [REG-03] |

## 13. Open questions
1. WhatsApp vs SMS as default channel — cost and delivery rates per provider in Malaysia.
2. Age verification approach for RID-BR-05 (Legal).
3. Whether riders may hold many devices or also follow a single-device rule.
