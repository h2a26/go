# TSD — BFFs (`rider-bff`, `driver-bff`, `ops-bff`)

| | |
|---|---|
| Status | Built, run locally; what is missing is in §12. The console is an API only: no web app |
| FSD | [Rider](../03-fsd/05-rider.md), [Driver](../03-fsd/06-driver.md), [Ops console](../03-fsd/08-ops-console.md), plus the rules each endpoint calls into |
| ADRs | 0005, 0006, 0013 |
| Stores | None of their own. `valkey-edge` for idempotency records, rate limits and staff sessions; `ops.audit.v1` topic for staff actions |

## 1. Responsibilities
**Do:** shape APIs for each client; authenticate; enforce app version, rate limits and idempotency; set deadlines;
orchestrate calls to domain services; map errors to RFC 9457; compose read views (trip + driver card + payment).
**Do not:** own business data or rules. If a BFF handler needs an `if` about money, eligibility or state, that rule
belongs in a domain service.

## 2. API

Spec-first OpenAPI 3.1 in `/api/openapi/{rider,driver,ops}.yaml`; `oapi-codegen` strict server on Chi; mobile clients
generated from the same files (ADR-0006). All paths under `/v1`.

**Every endpoint, with the services it calls, is in the [list of endpoints](../02-hla/endpoints.md)**, made from the code.
What that list cannot say:

| Endpoint | To know |
|---|---|
| `POST /auth/*` | Stricter limits; the phone's attestation is passed on |
| rider `GET /nearby-vehicles?cell=&tier=` | Public, no user; an H3 cell instead of a position (§5.4) |
| `POST /places/search`, `/places/at`; driver `POST /trips/{id}/navigation` | Search text and positions only in bodies, never in a URL. They change nothing and take no `Idempotency-Key` |
| `GET /service-types` | Public, cached per city and catalog version; names in `lang` (en, ms, zh) |
| `POST /quotes` | One route for all offers; no line when the route is `degraded` |
| `POST /trips` | The `Idempotency-Key` is trip's `request_id`. A card that is not the rider's is refused before trip is called |
| `GET /trips/{id}`, `/trips/active` | Put together from three services (§5.3) |
| `POST /trips/{id}/cancel` | The fee is shown first and sent back (`shown_fee_minor`): a higher one is refused |
| `GET /trips/{id}/route` | Live line and arrival time; `{}` when there is none. `TripInProgress`. Not for a driver whose phone is not confirmed |
| rider `GET /trips/{id}/receipt` | Composed here: trip's fare lines, payments' state and refunds. Lines are codes the app names. `RECEIPT_NOT_READY` before the end |
| driver `POST /trips/{id}/complete` | Waits up to 5 s for the final fare |
| driver `POST /offers/{id}/accept` | 1.5 s; idempotent |
| `PUT /bank-account` | The step-up token is its bearer token (payments TSD §5.14) |
| SOS, share link, ride-check answer | Safety routes (§3) |
| rider `GET /s/{token}` | The page for people who follow a trip: a browser sends no app headers, so no version gate, but its own limit |
| ops, every write | Audited before the call (§5.5); each route lists the roles that may use it |

## 3. Shared middleware (`internal/bffkit`)

Order of the Chi middleware chain:

| # | Middleware | Behaviour |
|---|---|---|
| 1 | Recover, request ID, OpenTelemetry | `traceparent` accepted from apps |
| 2 | App version gate | `X-App-Version` + `X-Platform` below the minimum (environment today, AWS AppConfig later) → `426` with upgrade link. Safety routes skip it. Routes marked `TripInProgress` skip only the minimum, so a trip under way can be finished: both apps `POST /auth/refresh`, `/auth/logout`, `GET /trips/active`, `POST /trips/{id}/cancel`; driver `POST /trips/{id}/arrived`, `/start`, `/complete`, `POST /offline`; rider `GET /trips/{id}`, `/cancel-preview`, `/payment`, `/receipt` |
| 3 | AuthN | `internal/authn`: JWT via JWKS, incident grace rules (identity TSD §5.8); ops-bff uses staff session (§5.5) |
| 4 | Endpoint policy | Per-route: roles, `acr=step_up` needed, sensitive (no incident grace), allowed with `dev_ok=false` |
| 5 | Rate limit | Token buckets in `valkey-edge` per user, device and IP (§5.6) |
| 6 | Idempotency | Required on every mutating route except safety routes (§5.2) |
| 7 | Deadline | From the route's budget; propagated as gRPC deadline |
| 8 | Handler | Generated strict interface; errors mapped by `internal/bffkit/problem` |

**Safety routes are exempt** from steps 2, 4 (incident-grace restrictions), 5 and 6: SOS, share links and
ride-check answers must work from an outdated app, during an identity incident and on retries. SOS is idempotent on
the trip in trust-safety itself. A token expired by up to 24 h is still accepted for SOS (signature, deny-list and device still
checked).

Error mapping: gRPC `ErrorInfo.reason` → `https://errors.<domain>/{reason}` as the Problem `type`; `UNAVAILABLE` and
`DEADLINE_EXCEEDED` → `503` with `Retry-After`; validation → `422` with field errors. The apps switch on `type`, never on
message text.

## 4. Data
No database. `valkey-edge` keys:

| Key | Content / TTL |
|---|---|
| `idem:{bff}:{principal}:{key}` | request hash, status, response bytes · 60 s while `IN_PROGRESS`, 24 h once done. `principal` = user ID, or device ID before sign-in |
| `rl:{bff}:{dim}:{value}:{route_class}` | token bucket · window |
| `staff:login:{hash}` | sign-in under way · 10 min, taken once |
| `staff:sess:{hash}` | staff session (subject, roles) · 8 h, idle 30 min |

## 5. Key algorithms

### 5.1 Composition rules
- Fan-out calls run in parallel with `errgroup` under the route deadline; optional parts (payment status on a trip
  view) degrade to absent fields, required parts fail the request.
- No BFF-to-BFF calls; no domain writes from read endpoints.

### 5.2 Idempotency (ADR-0006, refined)
1. `SET NX idem:…` with status `IN_PROGRESS`, the request hash and a 60 s TTL (longer than any route deadline), so a
   BFF pod that dies mid-request does not block retries for long.
2. Existing record: same hash and done → replay stored response; same hash in progress → `409` with `Retry-After: 1`;
   different hash → `422`.
3. On completion the record becomes `DONE` with the response and a 24 h TTL. Retryable failures (`503`, deadline) are
   not stored — the record is deleted so the client's retry runs again, and the domain `request_id` makes that safe.
4. The key is also passed down as the domain `request_id`, and money and booking RPCs (trip, payments, driver-supply)
   store their result in their own `idempotency_keys` table (conventions §4).

**Refinement of ADR-0006:** ADR-0006 planned a Postgres idempotency store in the BFF for payment endpoints. Instead,
the BFF's Valkey record covers fast replays, and durability comes from the domain service's own table. If Valkey
loses the record, the domain still returns the original result. BFFs stay stateless.

### 5.3 Trip view (rider)
`trip.GetTrip` (required) ‖ `driver-supply.GetDriverCard` (pod cache) ‖ `payments.GetTripPayment` (optional) →
one JSON shaped for the screen. Live updates come over the device connection (`TripUpdated`, `DriverPosition`);
the REST view is for first load and recovery.

### 5.4 Nearby vehicles at the edge
Built: the cell, the shaking and the 1 s cache in rider-bff, which sends `Cache-Control: public, max-age=3`. Everything about
CloudFront is for AWS.

- The client sends the H3 res-8 cell and tier, never coordinates; the response is anonymous and jittered
  (location TSD §5.6), so it is served without user authentication.
- **Own CloudFront distribution, no WAF** ([cost model](../05-cross-cutting/cost-model.md) §2): this path is ~90% of
  edge requests and both CloudFront and WAF charge per request. Cache policy: key = path + `cell` + `tier`; TTL 3 s;
  `Authorization` not forwarded; Origin Shield on, so each cell is fetched from the origin about once per 3 s.
- **Edge validation:** a CloudFront Function checks `tier` against the tier list and `cell` against the set of
  served res-8 cells held in CloudFront KeyValueStore (a few tens of thousands across all cities, refreshed when
  maps publishes zones). Anything else gets `404` at the edge, so origin load is bounded by served cells × tiers.
- **Origin:** the ALB rule for this path accepts only this distribution's secret header; rider-bff keeps a 1 s
  in-process cache per cell and tier in front of `location.GetViewport`.
- **Abuse:** there is no per-IP scraping rule; the response is anonymous, jittered and cached, so scraping it reveals
  little (threat model TM-08). A request-rate alarm on the distribution attaches a pre-built WAF web ACL with
  per-IP rate rules within minutes (runbook, also automated) if someone floods it to run up our bill.
- **App behaviour (RID-FR-07):** refresh every 5 s for the first 60 s the map is in front, then every 15 s; no
  refresh in the background or while the booking sheet is open; car movement animated between snapshots.

### 5.5 Staff authentication and audit (ops-bff)
- OIDC authorisation-code flow with PKCE against the company IdP; phishing-resistant MFA enforced by the IdP.
  Session in `valkey-edge`; cookie `HttpOnly`, `Secure`, `SameSite=Strict`; CSRF token on every write.
- Domain calls carry staff identity in gRPC metadata (`x-staff-id`, `x-staff-roles`, `x-reason`, `x-case-id`);
  domain services trust it only from ops-bff's SPIFFE ID and enforce their own role checks.
- **Audit before action (OPS-BR-04):** every write first produces an `AuditRecorded` event to `ops.audit.v1`
  (acks=all). If that fails, the action is not sent. The result (before/after from the domain response) is produced
  as a second event. The sink (Iceberg on S3 with Object Lock) and a viewer are not built:
  the records are in the topic.
- Roles: `cs_l1`, `cs_l2`, `onboarding_reviewer`, `safety_agent`, `safety_lead`, `finance`, `city_ops`, `admin`, from the
  IdP's `roles` claim. `admin` is for configuration, not for every action. Locally `tools/devidp` (`:8400`) is the IdP, with
  a user per role.
- Not built: signing in again for strong actions (`acr`), OPS-BR-05 (nobody acts on people they know), OPS-BR-06 (bulk actions).

### 5.6 Rate limits

| Route class | Per user | Per device | Per IP |
|---|---|---|---|
| OTP start | 5 / h per phone number | 10 / h | 30 / h |
| Quotes | 60 / min | 60 / min | 600 / min |
| Book trip | 10 / min | 10 / min | 100 / min |
| Everything else | 120 / min | 120 / min | 1,200 / min |
| Share page | – | – | 120 / min |
| Console | 300 / min | – | 3,000 / min; sign-in 30 / min |
| SOS | no limit | no limit | no limit |

`X-Forwarded-For` is believed only from `<PREFIX>_TRUSTED_PROXIES`. The address used here is passed to identity, which limits
codes per network.

## 6. Failure modes

| Failure | Behaviour |
|---|---|
| A domain service on a fan-out is down | Optional parts omitted; required → `503` with `Retry-After`; never a partial write |
| `valkey-edge` down | Idempotency falls through to the domain `request_id` (still exactly-once for money and booking); rate limits fail open with a stricter WAF rule switched on by alarm; staff sessions are lost, so staff sign in again through the IdP |
| identity down | Incident grace (identity TSD §5.8); sign-in endpoints return `503` |
| Nearby vehicles fail | Apps keep the last snapshot; the map is decorative |
| Audit topic unavailable | ops-bff writes are refused (reads still work) — no unaudited staff actions |
| Overload (CPU or downstream saturation) | Not built: shed by route class, lowest first: nearby cars, autocomplete, history; then quotes above 10/min per user. Never shed: trip actions, offer accept/decline, SOS, provider webhooks ([DR doc](../05-cross-cutting/dr-resilience.md) §6) |

## 7. SLOs, capacity and scaling
- Booking path routes inherit NFR §2 budgets: quotes p99 300 ms, book p99 250 ms, accept offer p99 500 ms.
- Origin load at Y3 peak: nearby vehicles ~2k req/s after CloudFront (> 95% hit ratio), quotes ~500/s, trips and
  trip actions ~500/s, everything else ~1k/s.
- rider-bff 6 pods min / HPA 40; driver-bff 4 / 20; ops-bff 2 / 6. CPU-bound on JSON; `GOMEMLIMIT` per conventions.

## 8. Configuration
Minimum app versions, deadlines and limits are environment variables today and move to AWS AppConfig, so they change without
a release. BFFs own no FSD parameters. Budgets: default 2 s, quotes 800 ms, book 3 s, accept and decline 1.5 s, trip
complete 6 s, liveness 10 s.

## 9. Observability
`rh_bff_request_duration_seconds` per route and status, `rh_bff_problem_total{type}`, `rh_bff_idempotent_replays_total`,
`rh_bff_rate_limited_total{class}`, `rh_bff_forced_upgrade_total{platform,version}`. Every answer carries `traceresponse`,
so a report from a phone leads to its trace. Alerts to set: the booking routes' SLO; a jump in `QUOTE_EXPIRED` or
`UNPAID_BALANCE`.

## 10. Security and privacy
- WAF managed rules + bot control on auth routes; payload size limits; strict JSON decoding (unknown fields rejected
  on writes, ignored on reads for forward compatibility).
- No PII in logs or URLs; coordinates only in bodies; `cell` instead of position for public endpoints.
- ops-bff is reachable only through an IdP-aware proxy (AWS Verified Access, or self-hosted Pomerium if Verified
  Access is not in ap-southeast-5) in front of an internal ALB — no VPN ([threat model](../05-cross-cutting/threat-model.md)
  §6).

## 11. Testing
- Contract: OpenAPI lint and breaking-change diff in CI; generated code must be current.
- Retry drill (ADR-0006): 1,000 replays of booking requests → exactly one trip each, also with `valkey-edge` flushed.
- Old-app drill: min-version − 1 gets `426` on every route except the safety routes, where SOS still works, and the
  `TripInProgress` routes (§3). Done on 2026-12-20 on the local stack: an app outdated right after accepting an offer
  drove the trip, completed it and saw the payment; going online, quoting, booking and accepting then answered `426`.
- Crash drill: kill a BFF pod mid-booking; the client's retry succeeds within 60 s with exactly one trip.
- ops-bff: audit-before-action test (topic down → no domain call); OPS-BR-05 self-action test.

## 12. Built and not built
`rider-bff` (`:8100`), `driver-bff` (`:8200`) and `ops-bff` (`:8300`), each `<bff> serve`, admin one port higher. Shared:
`internal/bffkit` (middleware, problems, tokens) and `internal/bffkit/appserver` (configuration, gRPC clients, shutdown).
Servers are generated from the contracts (`make openapi`).

How it is done:
- **Every route has a policy**: one without is refused at start, and a test compares policies and contracts both ways.
- **Validation** against the contract (64 KiB at most): `422 VALIDATION_FAILED` with one entry per field (`body:/pickup/lat`).
- **Errors:** a domain's reason keeps its domain (`https://errors.trip.rh/TRIP_NOT_FOUND`); others get the BFF's own, so there
  is always a `type`.
- **Idempotency:** answers up to 256 KiB; a replay carries `Idempotent-Replayed: true`; `409 REQUEST_IN_PROGRESS`, `422
  IDEMPOTENCY_KEY_REUSED`.
- **Who owns what** is checked here and again in every domain service (conventions §5.1), as are staff roles, which services
  believe only from ops-bff's certificate (ADR-0017).
- **Parameters** (ADR-0018): `/params/{service}` with versions, proposals, approve, reject. A proposal is a JSON merge
  patch; the owning service checks it and refuses the proposer's own approval where two people are needed.
- **SOS** that trust-safety does not take after three tries goes to `safety.sos.fallback.v1` and answers `202`.

| Not built | |
|---|---|
| The check of the phone (Play Integrity, App Attest) | A stand-in: `<PREFIX>_DEV_ATTESTATION=true` turns `dev-passed` into `PASSED`. The BFFs refuse any `ENV` but `local` because of it |
| For riders | Pickup points, consents, deleting the account, rating, another destination, chat and calls, push tokens, e-invoices, names of refund reasons in `lang` |
| For drivers | Earnings per trip, refund recoveries with appeal, "rider didn't pay", ratings and acceptance rate, chat and calls, push tokens |
| For the console | **The web app**; search, personal data with a reason, riders' accounts, zones and promo campaigns, supply and demand on the map (surge only today), messages to drivers, reports, the audit viewer, OPS-BR-05, OPS-BR-06 |
| On the platform | Audit sink, AppConfig, CloudFront and WAF, load shedding |

## 13. Open questions
1. ~~Corporate access path for the ops console~~ — decided in the threat model §6: IdP-aware proxy, no VPN.
2. Ticketing tool integration (OPS open question 1).
3. Web booking (desktop) — would be a fourth client; not planned for MVP.
