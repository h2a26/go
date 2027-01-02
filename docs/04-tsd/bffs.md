# TSD — BFFs (`rider-bff`, `driver-bff`, `ops-bff`)

| | |
|---|---|
| Status | Draft |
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

### 2.1 rider-bff (main endpoints)

| Endpoint | Domain calls | Notes |
|---|---|---|
| `POST /auth/otp`, `/auth/verify`, `/auth/refresh`, `/auth/logout` | identity | Stricter rate limits; attestation token forwarded |
| `GET/PUT /me`, `/me/consents`, `DELETE /me` | identity | Deletion needs step-up |
| `GET /nearby-vehicles?cell={h3_res8}&tier=` | location `GetViewport` | Public, own CloudFront distribution without WAF, cached 3 s, no user ID in the cache key (§5.4) |
| `POST /places/search`, `POST /places/at` (the driver's API has this one too); `GET`/`POST /me/places`, `DELETE /me/places/{id}` | maps | Search text and points only in bodies. The two POSTs under `/places` change nothing and take no `Idempotency-Key`; rate class `places` |
| `GET /me`, `PUT /me` | identity `GetProfile`, `UpdateProfile` | The rider's own name ([identity TSD §5.9](identity.md)). `GET` has no `name` until the rider gives one. The name is never in a log |
| `GET /pickup-points?lat=&lng=` | maps `SuggestPickupPoints` | |
| `GET /service-types?city=` or `?lat=&lng=`, `&lang=` | pricing `GetCatalog` | Public (no personal data); edge-cached per city and catalog version; names in `lang` (en, ms, zh), picture keys and each type's `family` from the registry (ADR-0020 r2). Apps skip a type whose family or picture they cannot draw (SVC-BR-09). The trip's driver card also carries `colour_code` and `picture_key` |
| `POST /quotes` | pricing `CreateQuotes` | Deadline 280 ms (NFR quote p99 300 ms). `route_polyline` once for all offers, which share one route; absent when the route is `degraded`. Contracts `api/v1.3.0` |
| `POST /trips` | trip `CreateTrip(request_id = Idempotency-Key)` | §5.2 |
| `GET /trips/active`, `/trips/{id}` | trip, driver-supply `GetDriverCard`, payments `GetTripPayment` | Composite view §5.3 |
| `GET /trips?before=` | trip `ListRiderTrips` | The rider's rides, 20 at a time (trip TSD §5.11) |
| `GET /trips/{id}/route` | trip `GetLiveRoute` | The line and arrival time from the driver to the pickup or destination (trip TSD §5.6); `{}` when there is none. Marked `TripInProgress`. |
| `POST /trips/{id}/cancel`, `/destination-change`, `/destination-change/confirm`, `/payment-method`, `/rating` | trip | Fee shown before cancel (`GET /trips/{id}/cancel-preview`), and sent back with it (`shown_fee_minor`): a higher one answers `CANCEL_FEE_CHANGED` (trip TSD §5.4) |
| `GET /refund-reasons?lang=` | payments `ListRefundReasons(audience=rider)` | The active catalog `PAY-P-14`, names in `lang`; edge-cached per catalog version |
| `POST /trips/{id}/refund-requests` | payments `RequestRefund(request_id = Idempotency-Key)` | PAY-BR-14; one open request per trip (`REFUND_ALREADY_OPEN`), window `PAY-P-09` (`REFUND_WINDOW_CLOSED`) |
| `GET /refunds/{id}` | payments `GetRefund` | Own trips only; state, amount, destination, voucher when issued |
| `GET /me/vouchers` | pricing `ListVouchers` | Refund vouchers with amount left and expiry (PAY-BR-18); the quote already applies the right one |
| `GET /trips/{id}/receipt` | trip `GetTrip`, payments `GetTripPayment` | In-app receipt (PAY-FR-09): fare lines, promo, voucher, carried fees, payment state, refunds; composed by the BFF |
| `POST /trips/{id}/einvoice` | payments | Slice D (REG-08) |
| `POST /payment-methods/setup`, `GET/DELETE /payment-methods`, `PUT /payment-methods/{id}/default`, `GET /me/outstanding`, `POST /me/outstanding/checkout` | payments | PSP-hosted card entry |
| `POST /trips/{id}/sos`, `/share-links`, `/safety-reports`, `/ride-check-response`, `POST /drivers/{id}/block`, `/lost-items` | trust-safety | SOS bypasses rate limits |
| `POST /trips/{id}/chat`, `GET /trips/{id}/chat`, `POST /trips/{id}/call` | notification | Masked contact (RID-FR-19) |
| `POST /devices/push-token` | notification | |
| `GET /s/{token}` (web, no auth) | trust-safety, location, driver-supply | Share-trip page (SAF-FR-04): the page at `/s/{token}`, its data at `/v1/s/{token}` |

### 2.2 driver-bff (main endpoints)

| Endpoint | Domain calls | Notes |
|---|---|---|
| `POST /auth/*` | identity | As rider, role `driver` |
| `POST /liveness`, `/liveness/{id}/complete` | driver-supply | Allowed with `dev_ok=false` (identity TSD §5.4) |
| `GET /document-kinds`, `POST /documents/uploads`, `/documents`, `/vehicles`, `/onboarding/submit`; `GET`, `POST /training`, `/terms` | driver-supply | Allowed with `dev_ok=false`. The photo itself goes straight to the store with the signed URL, never through the BFF (driver-supply TSD §5.8) |
| `POST /online`, `/offline`, `PUT /preferences` | driver-supply | `GoOnline` may answer `liveness_required` |
| `POST /offers/{id}/accept`, `/decline` | dispatch `AcceptOffer` / `DeclineOffer` | Deadline 1.5 s; idempotent |
| `POST /trips/{id}/arrived`, `/start`, `/complete`, `/cancel`, `/no-show`, `/cash-collected`, `/rider-did-not-pay` | trip (and payments for cash reports) | `complete` waits up to 5 s for the final fare (trip TSD §5.3) |
| `GET /trips/{id}/route` | trip `GetLiveRoute` | As the rider's. Not for an unconfirmed device. |
| `POST /trips/{id}/navigation` | trip `GetNavigation` | The road and its turns from the phone's own position (trip TSD §5.7); `{}` when there is none. The position is in the body, never in a URL. Changes nothing and takes no `Idempotency-Key`; rate class `navigation`, 20 a minute. Marked `TripInProgress`. |
| `GET /earnings`, `/balance`, `/payouts`, `/recoveries` | ledger, payments | PAY-FR-06, DRV-FR-15 |
| `GET /debt` | ledger, payments | PAY-FR-08 |
| `POST /step-up`, `/step-up/verify`; `GET`, `PUT /bank-account` | identity, payments | The `PUT` needs the step-up token as its bearer token (payments TSD §5.14) |
| `GET /statements?period=WEEK\|MONTH&start=` | ledger `GetDriverStatement` | PAY-BR-10, 11: opening, earnings by kind, payouts, debt paid, closing; `provisional` until the period is over and closed |
| `POST /debt/checkout` `{method, amount_minor?}`, `GET /checkouts/{id}` | payments `CreateCheckout` / `GetCheckout` | PAY-BR-32: FPX or DuitNow; the whole debt by default, or a part of at least `PAY-P-22`; built in E4a |
| `GET /quality`, `/surge-map` | driver-supply, pricing | Surge map CloudFront-cached 30 s per city/tier |
| `GET /service-types`, `PUT /service-types/{tier}` `{off}` | driver-supply `GetServiceTypes` / `SetServiceTypeOff`, pricing `GetCatalog` | Only types the city offers, in catalog order, with `held`, `switched_off`, `can_switch_off` (from `SVC-P-10` for the driver's city), `failing` [{rule, needed, actual}] and `next_check_at_ms` (SVC-FR-05, 06); `GET` allowed before liveness |
| `GET /vehicle-models?q=&limit=`, `/colours` | driver-supply | Pickers for adding a vehicle (SVC-FR-04), allowed before liveness; each model carries its `picture_key`. `POST /vehicles` takes `model_id` and `colour_code`, or make, model and seats for a model not listed |
| `POST /appeals` | driver-supply `SubmitAppeal` | DRV-BR-13. The open actions are in `GET /me` |
| `POST /trips/{id}/sos`, chat, call | trust-safety, notification | |

### 2.3 ops-bff (main endpoints)

| Area | Endpoints | Domain calls |
|---|---|---|
| Search and views | `GET /search?q=`, `/trips/{id}` (timeline, quote, fare, trace replay, offers + `ExplainJob`, payments, ledger) | trip, dispatch, location, maps, payments, ledger |
| PII | `POST /reveal` (subject, field, reason) | owning service with `reveal=true` |
| Refunds | `GET /refunds/queue`, `GET /refunds/{id}` (with fare-review evidence), `POST /refunds/{id}/review` (decision, liable party, amount, destination), `POST /trips/{id}/refunds` (agent-initiated, goodwill) | payments; the reason catalog, destinations and limits are parameters (`/params/payments`) |
| Drivers | review queue, document viewer, suspend / reactivate / deactivate, appeals | driver-supply |
| Safety | case queue, `GET /cases/{id}/live` (P1 view), assign, resolve, actions | trust-safety, location, notification (dial-out) |
| Config | `GET /params/{service}`, `GET …/{name}/versions/{v}`, `POST …/{name}/proposals`, `…/versions/{v}/approve`, `…/reject`; zones and pickup-point editor; emergency cap | every owning service through `rh.params.v1.ParamsService` (ADR-0018); maps; pricing |
| Live ops map | `GET /ops-map?city=&tier=` | location (supply), pricing (surge, demand) |
| Finance | payout batches, holds, recon breaks; `GET /chargebacks`, `GET /chargebacks/{id}` (with the evidence pack), `POST /chargebacks/{id}/submit`, `/accept` (audited `chargeback.submit`, `chargeback.accept`; built in E4b) | payments, ledger |
| Broadcasts | `POST /broadcasts` | notification |
| Audit and reports | `GET /audit?…`, `POST /exports` | Athena over the audit table and the lake |

## 3. Shared middleware (`internal/bffkit`)

Order of the Chi middleware chain:

| # | Middleware | Behaviour |
|---|---|---|
| 1 | Recover, request ID, OpenTelemetry | `traceparent` accepted from apps |
| 2 | App version gate | `X-App-Version` + `X-Platform` below the minimum (AWS AppConfig, no deploy) → `426` with upgrade link. Safety routes skip it. Routes marked `TripInProgress` skip only the minimum, so a trip under way can be finished: both apps `POST /auth/refresh`, `/auth/logout`, `GET /trips/active`, `POST /trips/{id}/cancel`; driver `POST /trips/{id}/arrived`, `/start`, `/complete`, `POST /offline`; rider `GET /trips/{id}`, `/cancel-preview`, `/payment`, `/receipt` |
| 3 | AuthN | `internal/authn`: JWT via JWKS, incident grace rules (identity TSD §5.8); ops-bff uses staff session (§5.5) |
| 4 | Endpoint policy | Per-route: roles, `acr=step_up` needed, sensitive (no incident grace), allowed with `dev_ok=false` |
| 5 | Rate limit | Token buckets in `valkey-edge` per user, device and IP (§5.6) |
| 6 | Idempotency | Required on every mutating route except safety routes (§5.2) |
| 7 | Deadline | From the route's budget; propagated as gRPC deadline |
| 8 | Handler | Generated strict interface; errors mapped by `internal/bffkit/problem` |

**Safety routes are exempt** from steps 2, 4 (incident-grace restrictions), 5 and 6: SOS, share links and
ride-check answers must work from an outdated app, during an identity incident and on retries. SOS is idempotent on
the trip in trust-safety itself. A token expired by up to 24 h is still accepted for SOS (signature, deny-list and device still checked).

Error mapping: gRPC `ErrorInfo.reason` → `https://errors.<domain>/{reason}` as the Problem `type`; `UNAVAILABLE` and
`DEADLINE_EXCEEDED` → `503` with `Retry-After`; validation → `422` with field errors. The apps switch on `type`, never on
message text.

## 4. Data
No database. `valkey-edge` keys:

| Key | Content / TTL |
|---|---|
| `idem:{bff}:{principal}:{key}` | request hash, status, response bytes · 60 s while `IN_PROGRESS`, 24 h once done. `principal` = user ID, or device ID before sign-in |
| `rl:{bff}:{dim}:{value}:{route_class}` | token bucket · window |
| `staff:sess:{id}` | staff session (subject, roles, elevation expiry) · 8 h idle 30 min |
| `bulk:{id}` | proposed bulk action awaiting Admin approval (OPS-BR-06) · 24 h |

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
- Just-in-time elevation (refunds above role limit, P0 reveal, bulk actions): re-authentication at the IdP with a
  higher `acr`, elevated roles for 30 min.
- Domain calls carry staff identity in gRPC metadata (`x-staff-id`, `x-staff-roles`, `x-reason`, `x-case-id`);
  domain services trust it only from ops-bff's SPIFFE ID and enforce their own role checks.
- **Audit before action (OPS-BR-04):** every write first produces an `AuditRecorded` event to `ops.audit.v1`
  (acks=all). If that fails, the action is not sent. The result (before/after from the domain response) is produced
  as a second event. A sink writes both to an append-only Iceberg table on S3 with Object Lock; the audit viewer
  queries it through Athena.
- OPS-BR-05: ops-bff refuses actions on subjects linked to the agent (own phone, own driver account, flagged relations).
- **Bulk actions (OPS-BR-06):** a bulk request (for example mass suspension) is stored as a proposal (`bulk:{id}`,
  audited), approved by a different Admin, then executed at most 60 subjects per minute, each as a normal audited
  single action. A proposal lost from `valkey-edge` is simply proposed again.

### 5.6 Rate limits (illustrative)

| Route class | Per user | Per device | Per IP |
|---|---|---|---|
| OTP start (per phone number, as there is no user yet) | 5 / h | 10 / h | 30 / h |
| Quotes | 60 / min | 60 / min | 600 / min |
| Book trip | 10 / min | 10 / min | 100 / min |
| Autocomplete | 10 / s | 10 / s | 100 / s |
| Refund requests | 5 / day | — | — |
| SOS | unlimited | unlimited | unlimited |
| Everything else | 120 / min | 120 / min | 1200 / min |

## 6. Failure modes

| Failure | Behaviour |
|---|---|
| A domain service on a fan-out is down | Optional parts omitted; required → `503` with `Retry-After`; never a partial write |
| `valkey-edge` down | Idempotency falls through to the domain `request_id` (still exactly-once for money and booking); rate limits fail open with a stricter WAF rule switched on by alarm; staff sessions are lost, so staff sign in again through the IdP |
| identity down | Incident grace (identity TSD §5.8); sign-in endpoints return `503` |
| CloudFront origin errors on nearby vehicles | Apps keep the last snapshot; the map is decorative |
| Audit topic unavailable | ops-bff writes are refused (reads still work) — no unaudited staff actions |
| Overload (CPU or downstream saturation) | Shed by route class, lowest first: nearby cars, autocomplete, history; then quotes above 10/min per user. Never shed: trip actions, offer accept/decline, SOS, provider webhooks ([DR doc](../05-cross-cutting/dr-resilience.md) §6) |

## 7. SLOs, capacity and scaling
- Booking path routes inherit NFR §2 budgets: quotes p99 300 ms, book p99 250 ms, accept offer p99 500 ms.
- Origin load at Y3 peak: nearby vehicles ~2k req/s after CloudFront (> 95% hit ratio), quotes ~500/s, trips and
  trip actions ~500/s, everything else ~1k/s.
- rider-bff 6 pods min / HPA 40; driver-bff 4 / 20; ops-bff 2 / 6. CPU-bound on JSON; `GOMEMLIMIT` per conventions.

## 8. Configuration
Minimum app versions, route deadlines, rate limits and the app's nearby-cars refresh intervals live in AWS AppConfig (changed without
deploy, audited). BFFs own no FSD parameters.

## 9. Observability
RED per route and per downstream call, `rh_bff_idempotent_replays_total`, `rh_bff_problem_total{type}`,
`rh_bff_forced_upgrade_total{platform,version}`, `rh_bff_rate_limited_total{class}`, app-version adoption (for
retiring old endpoints, ADR-0006), CloudFront hit ratio. Alerts: booking route SLO burn; spike in
`QUOTE_EXPIRED` or `UNPAID_BALANCE` problems (client or rule regression).

## 10. Security and privacy
- WAF managed rules + bot control on auth routes; payload size limits; strict JSON decoding (unknown fields rejected
  on writes, ignored on reads for forward compatibility).
- No PII in logs or URLs; coordinates only in bodies; `cell` instead of position for public endpoints.
- ops-bff is reachable only through an IdP-aware proxy (AWS Verified Access, or self-hosted Pomerium if Verified
  Access is not in ap-southeast-5) in front of an internal ALB — no VPN ([threat model](../05-cross-cutting/threat-model.md) §6).

## 11. Testing
- Contract: OpenAPI lint and breaking-change diff in CI; generated code must be current.
- Retry drill (ADR-0006): 1,000 replays of booking requests → exactly one trip each, also with `valkey-edge` flushed.
- Old-app drill: min-version − 1 gets `426` on every route except the safety routes, where SOS still works, and the
  `TripInProgress` routes (§3). Done on 2026-12-20 on the local stack: an app outdated right after accepting an offer
  drove the trip, completed it and saw the payment; going online, quoting, booking and accepting then answered `426`.
- Crash drill: kill a BFF pod mid-booking; the client's retry succeeds within 60 s with exactly one trip.
- ops-bff: audit-before-action test (topic down → no domain call); OPS-BR-05 self-action test.

## 12. Implementation status
Built in `services/rider-bff` (HTTP `:8100`, admin `:8101`), `services/driver-bff` (`:8200`, `:8201`) and
`services/ops-bff` (`:8300`, `:8301`), each `<bff> serve`, on the shared kit in `internal/bffkit` (middleware, problem
mapping, token auth) and `internal/bffkit/appserver` (configuration from `<PREFIX>_*` variables, gRPC clients, the
server and its shutdown order). Servers are generated by `oapi-codegen` v2 (strict server on Chi, spec embedded) into
`gen/openapi/{riderapi,driverapi,opsapi}` with `make openapi`. Only endpoints whose domain service exists are built:

| BFF | Built | Domain calls |
|---|---|---|
| rider-bff | `POST /auth/otp`, `/auth/verify`, `/auth/refresh`, `/auth/logout`; `GET`/`PUT /me`; `GET /nearby-vehicles`; `POST /places/search`, `/places/at`, `/me/places`; `POST /quotes`; `POST /trips`; `GET /trips/active`, `/trips/{id}`, `/trips/{id}/cancel-preview`; `GET /trips`, `/trips/{id}/route`; `POST /trips/{id}/cancel`; `GET /trips/{id}/payment`; `GET /payment-methods`, `POST /payment-methods/setup`, `/payment-methods/confirm`, `PUT /payment-methods/{id}/default`, `DELETE /payment-methods/{id}`; `GET /outstanding`, `POST /outstanding/pay`, `/outstanding/checkout`; `GET /checkouts/{id}`; `GET /service-types`; the step-up code and `GET`/`PUT /bank-account` | identity, location `GetViewport`, pricing, trip (new `CancelPreview`, trip TSD §2), driver-supply `GetDriverCard`, payments |
| driver-bff | auth as rider; `GET /me`, `PUT /me/profile`, `GET/POST /vehicles`, `GET /document-kinds`, `POST /documents/uploads`, `/documents`, `/onboarding/submit`, `GET/POST /training`, `/terms`, `POST /appeals`, `/liveness`, `/liveness/{id}/complete`; `POST /online`, `/offline`, `PUT /preferences`; `GET /offers/active`, `POST /offers/{id}/accept`, `/decline`; `GET /trips/active`, `POST /trips/{id}/arrived`, `/start`, `/complete`, `/cancel`; `GET /trips/{id}/route`, `POST /trips/{id}/navigation`; `GET /surge-map`; `GET /earnings`, `/balance`, `/payouts`, `/statements`; a checkout for the debt; the step-up code and `GET`/`PUT /bank-account`; service types and vehicle models | identity, driver-supply, dispatch, trip, pricing, ledger |
| ops-bff | `GET /auth/login`, `/auth/callback`, `POST /auth/logout`, `GET /me`; `GET /trips/{id}` (trip + driver card + `ExplainJob`), `POST /trips/{id}/cancel`; `GET /drivers/{id}`, `POST /drivers/{id}/suspend`, `/deactivate`, `/reactivate`, `/reject`; `GET /review-queue`, `POST /documents/{id}/review`, `GET /documents/{id}/photos` (audited like a write); `GET /appeals`, `POST /appeals/{id}/decide`; `GET /ops-map`; Finance's `/ledger`, `/recon`, `/payouts` and `/chargebacks` | trip, dispatch, driver-supply, pricing, payments, ledger |

- **Safety** (trust-safety TSD §13.3, §13.7): rider-bff `POST /trips/{id}/sos`, `POST`/`DELETE /trips/{id}/share-link` and
  the public share page `GET /s/{token}`; driver-bff `POST /trips/{id}/sos`; both `POST /ride-checks/{id}/answer`
  (a safety route, as SOS); after a trip, rider-bff `POST /trips/{id}/safety-report`, `/lost-item`, `/block-driver` and
  driver-bff `POST /trips/{id}/safety-report` (ordinary writes with idempotency keys); ops-bff `/safety/data-requests`
  (`safety_lead` only); ops-bff `/safety/cases` (queue, case,
  assign, ack, notes, resolve, actions, evidence) and `POST /safety/flags/{id}/clear`, `/safety/cases/{id}/holds` and
  `/safety/holds` (`safety_lead` only), calling trust-safety; evidence reads are audited like writes. SOS and share-link routes are safety routes (`Policy.Safety`: no version gate, rate limit or
  idempotency key); an SOS that trust-safety cannot take after three tries goes to `safety.sos.fallback.v1` and
  answers `202`. The share page is a `Policy.Browser` route: a browser sends no app headers, so it skips the version
  gate but keeps its own rate class (`share`, 120 a minute per IP).
- **Chain** (§3): recover, request ID, span from `traceparent`, access log and RED metrics wrap a gate that runs the
  version gate, authentication, the route policy, the rate limit, request validation, the deadline (default 2 s) and
  idempotency in that order. The route pattern is resolved before routing, so every step knows its policy. A route
  without a policy is refused, and a test checks that every spec operation has one and every policy an operation.
- **Validation** against the embedded spec with `kin-openapi`'s `openapi3filter` (body limit 64 KiB): `422
  VALIDATION_FAILED` with one entry per field (`body:/pickup/lat`, `query:cell`, `path:tripId`). `format: uuid` is
  checked as the plain 8-4-4-4-12 hex form, the same as the domain services parse.
- **Route budgets:** quotes 800 ms (the 300 ms p99 is the SLO; the deadline is the cut-off), book 3 s, accept and
  decline 1.5 s, trip complete 6 s (trip waits up to 5 s for the fare), liveness complete 10 s.
- **Rate classes** (§5.6) for the apps: OTP 5/h per phone (hashed), 10/h per device, 30/h per IP; quotes and book as
  §5.6; everything else 120/min per user, 1,200/min per IP. ops-bff: 300/min per staff member, 3,000/min per IP, and
  sign-in 30/min per IP. `X-Forwarded-For` is believed only from peers in `<PREFIX>_TRUSTED_PROXIES` (the ALB); otherwise the
  client IP is the peer address.
- **Errors:** a domain error with a reason keeps its domain (`https://errors.trip.rh/TRIP_NOT_FOUND`); one without
  gets the BFF's domain (`<bff>.rh`) and a reason from its kind (`INVALID_REQUEST`, `NOT_FOUND`,
  `FAILED_PRECONDITION`, `UNAVAILABLE`, …), so every Problem has a `type` the apps can switch on.
- **Idempotency** (§5.2): `idem:{bff}:{hash(principal)}:{key}`; responses up to 256 KiB are stored; replays carry
  `Idempotent-Replayed: true`; the same key in flight is `409 REQUEST_IN_PROGRESS`, a different body
  `422 IDEMPOTENCY_KEY_REUSED`.
- **Staff sign-in** (§5.5): OIDC code flow with PKCE (S256) and nonce; ID tokens checked against the IdP's JWKS (RS256
  or ES256), issuer, audience and nonce. `staff:login:{sha256(state)}` holds the verifier for 10 min and is taken
  once; `staff:sess:{sha256(id)}` is refreshed on every request (30 min idle, 8 h absolute). Cookie `__Host-rh_ops`
  (`Secure`, `HttpOnly`, `SameSite=Strict`); every non-GET needs `X-CSRF-Token`. Roles come from the ID token's
  `roles` claim: `cs_l1`, `cs_l2`, `onboarding_reviewer`, `safety_agent`, `safety_lead` (SAF-BR-12; `safetylead` in devidp), `finance`, `city_ops`, `admin`. Locally
  `tools/devidp` (`make run-devidp`, `:8400`) is the IdP, with a user per role.
- **Audit before action** (§5.5): each write produces an `INTENT` `rh.ops.v1.AuditRecorded` to `ops.audit.v1`
  (synchronous, acks=all, keyed `subject_type:subject_id`) before the domain call; if that fails the answer is
  `503 AUDIT_UNAVAILABLE` and the domain is not called. A `RESULT` record follows with the outcome (`OK` or the
  Problem reason) and before/after values. Staff identity, reason and case reach the domain as `x-staff-id`,
  `x-staff-roles`, `x-reason`, `x-case-id` and in the RPC's own actor fields.
- **Local:** `make run-rider-bff`, `make run-driver-bff`, `make run-ops-bff`, `make run-devidp`.

Deviations from the sections above:
- **Attestation is a stand-in.** The Play Integrity / App Attest verifiers are not built: the BFFs send identity the
  verdict `UNKNOWN`, and driver-supply then refuses to put a driver online. `<PREFIX>_DEV_ATTESTATION=true` (local
  only, logged as a warning at start) maps the attestation `dev-passed` to `PASSED` and `dev-failed` to `FAILED`.
- **Ownership is checked twice.** rider-bff still compares the trip's rider with the token's subject, and since
  hardening round 1 trip, payments, dispatch, pricing, ledger and driver-supply check it themselves (conventions
  §5.1), so a call that skips the BFF gets the same `NOT_FOUND`. Domain services also check `x-staff-roles` per RPC
  and accept staff metadata only from ops-bff's certificate (ADR-0017), so ops-bff's route roles are no longer the
  only check.
- **The client IP reaches identity.** The BFFs forward it as `x-client-ip` (the address the rate limiter used), and
  identity limits OTPs per network (identity TSD §12).
- **Parameter sets** (ADR-0018): `GET /params/{service}`, `GET /params/{service}/{name}/versions/{version}` (0 is the
  active one; `admin`, `city_ops`, `finance`), and `POST …/proposals`, `…/versions/{v}/approve`, `…/reject`
  (`admin`, audited). A proposal is a JSON merge patch on the active version; the owning service validates it and
  refuses the proposer's own approval of a four-eyes set (`PARAMS_FOUR_EYES_REQUIRED`). Schedule is
  `activate_at_ms` on the proposal; roll back is a new proposal of the old values.
- **ops `admin` is not given every action.** Each write lists the roles that may make it (cancel: `cs_l2`,
  `safety_agent`; enforcement: `safety_agent`; reviews: `onboarding_reviewer`); `admin` is for configuration, the
  parameter sets above.
- **The ops map is surge only** (pricing `GetSurgeMap`); supply and demand counts from location are not served yet.
- **`case_id` is a UUID** on every ops write, as driver-supply stores it.
- **Payment methods are checked in the BFF.** `POST /trips` refuses a `payment_method_id` that is neither `CASH`
  nor one of the rider's cards with `422 payments.rh/PAYMENT_METHOD_NOT_FOUND` before trip is called, and
  `GET /trips/{id}/payment` answers only for the rider's own trip. Card entry is the provider's hosted page
  (`redirect_url`, locally the stand-in's form); the app confirms the session afterwards.
- **Refunds (payments slice A1, 2026-12-15):** rider `GET /refund-reasons` (codes and fare-review kind; names in
  `lang` are not built, the app maps codes), `POST /trips/{id}/refund-requests` and `GET /refunds/{id}`; ops
  `GET /refunds/queue`, `GET /refunds/{id}`, `POST /refunds/{id}/review`, and `GET|POST /trips/{id}/refunds` for a
  trip's refunds and an agent's request, for CS L1, CS L2 and Finance, audited before and after. The reviewer's
  limit and the self-review check are payments' (payments-ledger TSD §12), not the console's. The result of a
  fare review is on the refund (A1b). The rider's 5-a-day rate class is not built.
- **Receipts (payments slice A4, 2026-12-16):** rider `GET /v1/trips/{id}/receipt` composes trip's `GetTrip`
  (final fare lines) with payments' `GetTripPayment` and `ListRefunds`; nothing is stored. Lines come as codes the
  app names, discounts negative, empty ones left out; `refunded_minor` counts paid refunds. A trip not completed
  is `RECEIPT_NOT_READY`; another rider's trip is not found. E-invoices (MyInvois) are not built.
- **Vouchers (payments slice A2, 2026-12-16):** rider `GET /me/vouchers` (pricing's `ListVouchers`), and
  `voucher_minor` on each quote offer. Since A3, `carried_minor` too (earlier cash fees collected on the trip).
- **Start:** the three BFFs refuse an `ENV` other than `local` (`appserver.Load`, 2027-01-01), since the phone's check
  is a stand-in.
- **Not built** (looked through on 2027-01-01):
  - for riders: pickup points, consents, the rest of the profile, deleting the account, rating, another destination,
    chat and calls, push tokens, e-invoices;
  - for drivers: trips with their earnings, refund recoveries and their appeal, "rider didn't pay", ratings and
    acceptance rate, chat and calls, push tokens;
  - for the console: search, showing personal data with a reason, riders' accounts, zones and promo campaigns, supply
    and demand on the map, messages to drivers, reports, the audit viewer, just-in-time elevation, OPS-BR-05
    self-action checks, bulk actions (`bulk:{id}`). **The console has no web app**, only this API;
  - on the platform: the audit sink to Iceberg; AppConfig (minimum versions, deadlines and limits are environment
    variables); CloudFront, the edge function and WAF in front of nearby vehicles (rider-bff sends `Cache-Control:
    public, max-age=3` and keeps the 1 s in-process cache); load shedding by route class.

## 13. Open questions
1. ~~Corporate access path for the ops console~~ — decided in the threat model §6: IdP-aware proxy, no VPN.
2. Ticketing tool integration (OPS open question 1).
3. Web booking (desktop) — would be a fourth client; not planned for MVP.
