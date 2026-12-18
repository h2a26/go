# Delivery status: what is built, what is left

| | |
|---|---|
| As of | 2026-12-18, after service types (ADR-0020 r2), the documents refresh (00 → 06), payments slice A (A1–A4), E1 (ledger of record, ADR-0021) and E2 (instructions, settlement, reconciliation), E3a (step-up, bank accounts, payout rail), E3b (daily payouts, holds, failures and returns), E3c (bank-transfer refunds, statements), E4a (FPX/DuitNow checkout), E4b (chargebacks) and trust-safety slices T1 (cases and SOS), T2 (evidence and retention), T3 (ride check) and T4 (reports and blocks) |
| Sources | Each TSD's implementation-status section (the detail lives there), [ADR index](../adr/README.md), [threat model §9](../05-cross-cutting/threat-model.md) |
| Next | The owner picks the next backend feature from the queue (§3.2), starting at its FSD. Apps: the [Figma prototype](app-prototype.md) stages 1–2 before more app code (§6) |

This page is the one place that says where the system stands. It summarises; when it disagrees with a TSD's
implementation-status section, the TSD is right and this page is stale.

## 1. Summary
The booking path runs end to end on the local Docker stack (ADR-0015): a driver onboards and goes online, a rider
signs in, sees nearby cars, adds a card, gets a quote over real roads, books; dispatch offers the trip over the
device gateway's stream; the driver drives it, trip map-matches the trace and finalises the fare; payments captures
the card and the ledger posts balanced journals; ops can review, suspend and change parameters, every write audited
first. `make e2e` exercises all of it through the BFFs, with every service on mTLS and default-deny allowlists.

What is not built falls in four groups: product features the FSDs specify but no service has yet (§3), the
production half of controls that need AWS (§4), measurements on AWS (§5), and the mobile apps (§6).

## 2. Built

### 2.1 Services (14 deployables)
| Service | Built | Key gaps (TSD §12) |
|---|---|---|
| trip | Lifecycle, cancellations and fees, arrival geofence, fare finalisation from the map-matched trace, payment blocks, object-level authorisation, `trip` parameter set recorded on each trip | TRP-BR-04, TRP-BR-12, PIN, destination change, ratings, `ListTrips` |
| identity | Phone OTP with phone/device/IP limits and a prefix alarm, tokens, refresh families, JWKS, device confirmation, `identity` parameter set; step-up for bank accounts (payments E3a) | `ResendOtp`, risk scoring, consents, deletion, key rotation, step-up for other purposes |
| driver-supply | Onboarding, documents (no upload), liveness (stand-in vendor), online/offline, enforcement, debt flags, `driver-supply` parameter set recorded on sessions and actions; service types: model catalog, held types, weekly run, per-city switch-off; safety holds from trust-safety (`RiskFlagged`, `CheckRisk`) | Uploads/S3, OCR/KYC, appeals, quality and its feed into Plus |
| location | Ingest, geo index, traces, viewport, reconciler, supply sampler | Trace archive, suspect-ping reports, break-glass writes |
| maps | Routes, ETA matrices, map matching over Valhalla, zones, `maps` parameter set | Places and autocomplete, pickup points, ETA model, toll list |
| pricing | Signed quotes and ranges, surge, promos, tolls, final fares by recorded version, refund fare review (`ReviewFare`), refund vouchers (issued, quoted, reserved, used, expired), carried fees on quotes, trust-safety's promo blocks, `pricing` parameter set, the service type registry and catalog (ADR-0020 r2) | Re-quote on change, promo campaign approval, emergency-cap API |
| dispatch | Region actors, sequential offers, scoring, timeouts, auto-offline, explain, `dispatch` parameter set, mutual blocks from trust-safety with a 1 h fallback copy | Zone rules and airport queue, batching |
| device-gateway, push-router | HTTP/3 and HTTP/2 streams, delivery with acks, drain, sync | Break-glass mode, QUIC per-IP limits |
| ledger | Double-entry journals, insert-only by trigger and grants, earnings and positions, refund and voucher postings; slice E1: the chart of accounts as a four-eyes Finance parameter set, accounting dates and the daily close with late events on the open day, four-eyes manual journals and reversals, month close, trial balance, balance sheet, profit and loss and account history for Finance; slice E2: settlement and bank-payout journals, journal lookup for reconciliation, month close gated on clean reconciliation | Hash chain, payouts (E3) |
| payments | Stand-in card provider, holds, captures with retries (Temporal), unpaid balances, debt evaluation, `payments` parameter set recorded on charges and debt status; refunds with agent review, reason catalog, destination policy and PSP refund (phase 2 slice A1), fare review with automatic approval (A1b), refunds as vouchers (A2), cash fees carried to the next trip (A3), write-offs with recovery and nightly ledger invariant checks (A4); trust-safety's card-testing check with 3-D Secure step-up and the refund check; slice E2: payment instructions for every rail movement, a simulated settlement report and bank statement, three-way reconciliation with breaks and suspense for Finance; slice E3a: payout bank accounts for drivers and riders with OTP step-up, the bank's name check against the driver's legal name and a cool-off, a simulated payout rail; slice E3b: the daily payout batch of a closed day with debt netting, holds (one places, two Finance users release; trust-safety's HOLD_PAYOUT), failed and returned payouts back to the driver, payout bank lines matched in reconciliation; slice E3c: refunds by bank transfer (an agent's choice for cash trips, or the rider converting an unused voucher), a transfer that fails or comes back becoming a voucher again, driver week and month statements as data; slice E4a: riders and drivers paying what they owe by a simulated FPX or DuitNow checkout (a driver any part of at least RM 10), the debt payment posted to the ledger; slice E4b: chargebacks from the stand-in's dispute feed, an evidence pack without locations sent a day before the deadline unless Finance submits or accepts first, debits and reversals settled and reconciled, a lost case the platform's expense with the card removed | real PSP and payout rails, statement PDFs, e-invoices |
| trust-safety | Slice T1: SOS with P1 cases and the driver hold, share links and the public page, the case queue and actions for safety agents and the safety lead, SLA escalation, paging port (logged locally), SOS fallback import, `trust-safety` parameter set; slice T2: trip and trace evidence copied into cases, the retention purge, legal holds; slice T3: ride check (long stop and route deviation, cell speeds, "Are you OK?" to both apps, answers, P1/P2 escalation); slice T4: safety reports with the P2 driver hold, lost items and the non-return review, rider and safety blocks honoured by dispatch, the disclosure log; slice T5a: mock location suspends the driver, impossible speed, detoured or far-ended trips and repeated cancels with one driver open cases, the four-eyes risk rule set; slice T5b: card testing (3-D Secure, then refused), many refund requests sent to an agent, many accounts per device or number range blocking promos | Payout holds and chargeback signals (payments phase 2); the lake's nightly fraud jobs; the 1-star block (needs trip ratings); SMS to emergency contacts; the apps' safety screens |
| rider-bff, driver-bff, ops-bff | The apps' and console's HTTP APIs (OpenAPI), idempotency, rate classes, version gate, staff OIDC and audit, parameter endpoints, refund routes, the rider's vouchers and receipts, SOS with its fallback, share links, safety cases | Endpoints for unbuilt domains (places, reports) |

Not started: **notification** (TSD drafted; no service).

### 2.2 Platform kit (`internal/`)
`obs` (OTel traces, metrics, logs; no PII), `config`, `run` (lifecycle, health), `grpcx` (servers, clients, error
mapping, mTLS and allowlists), `authn` (token verification, subject rules), `rpcpolicy` (the call graph, ownership
rules, event producers), `params` (parameter store), `outbox`, `kafkax` (consumers with DLQ and producer checks),
`pgdb` (migrations, transactions, leader-elected jobs), `valkeyx`, `idem`, `bffkit`, `devca`, `valhalla`,
`mapmatch`, `geo`, `fieldcrypt`, `driverstate`, `edge`, `clock`, `apperr`, `svctypes` (the service type registry and
its background reader), `carpics` (car picture keys and colours).

### 2.3 Hardening round 1 (H1–H9)
All nine controls are built in their local form and tested ([hardening.md §5](hardening.md)). The deliberate
local-only stand-ins (dev CA, local secrets in `.env.example`, the dev attestation and OTP code) are refused or
inert outside `ENV=local`.

### 2.4 Quality gates
- Unit and property tests (`make test`), integration tests on the stack (`make test-integration`), the end-to-end
  booking test (`make e2e`).
- CI workflows and `make ci` (ADR-0019): `make ci` passes locally with every checker (gofmt, vet, golangci-lint,
  generated code, `buf lint` and `buf breaking`, unit tests, govulncheck, gitleaks), and the service image builds;
  on GitHub, `ci`, `integration` and `images` pass; the nightly e2e has not run there yet (§3.1).

## 3. Left — backend

### 3.1 Close out round 1
Done: `make ci` with every checker; one image built from `deploy/docker/service.Dockerfile` (trip: arm64,
distroless, 45 MB, runs as `nonroot`, 52 s cold); identity's parameter set; `params_version` on the decision rows
of trip, payments and driver-supply (ADR-0018 "As built"). Location's parameters stay code (no database).

Also done: pushed to `main`, and `ci`, `integration` and `images` pass on GitHub; the first contract release is
tagged `api/v1.0.0` for `go-android` (ADR-0016 D1). The first GitHub run caught CI using Go 1.26.0 (setup-go
ignored the `toolchain` line); the `go` line now pins 1.26.11.

Left:
1. **Go 1.26.12.** `make ci`'s `govulncheck` step fails on five standard-library advisories (GO-2026-7037, 7039,
   7049, 7051, 7052) fixed in go1.26.12, released 2026-12-08. Under the 14-day rule the `go` line can move to it from
   2026-12-22; until then `make ci` fails at `vuln` only (every other checker passes).
2. The nightly e2e's first run on GitHub (scheduled; or start it by hand), and its minutes against the quota.
   Measured so far: about 30 billed minutes for a typical change (ADR-0019 cost note). Account-level usage is on
   GitHub's billing page (the CLI token here lacks the `user` scope to read it).
3. Branch protection needs a paid plan on a private repository: the owner's call.

### 3.2 Product features (FSD scope not yet built)
Each starts at its FSD and follows the order in [docs/README.md](../README.md#how-to-contribute). In the agreed order: **trust and safety** (service, SOS, cases, blocks into dispatch and
pricing), then **payments phase 2**: scoped 2026-12-15 (PAY FSD §7) into slices A (money corrections), B (real PSP),
C (payouts) and D (tax). Slice A is being built in parts: **A1 refunds built** (agent review; 2026-12-15), **A1b fare
review built** (2026-12-16), **A2 vouchers built** (2026-12-16), **A3 carried fees built** (2026-12-16), **A4 write-offs, receipts and invariant checks built** (2026-12-16); slice A
is complete. **Re-sliced 2026-12-17 (owner, [ADR-0021](../adr/0021-payment-engine.md))**: real payment rails are not
in this phase; the engine is built complete on simulated rails, in slices E1 (ledger of record, **built 2026-12-17**),
E2 (payment instructions, settlement, reconciliation, **built 2026-12-18**), E3 (payouts with OTP step-up for bank accounts; **E3a, E3b and E3c built 2026-12-18**) and E4
(collections and disputes; **E4a checkout and E4b chargebacks built 2026-12-18**). The engine on simulated rails is
complete; trust-safety reading chargebacks as risk signals is slice T5b. Real PSP, bank and payout-rail adapters and tax (slice D) come later. Alongside: **notification** (push, SMS and WhatsApp through one service), maps places and pickup points. The apps need some of these to be complete products (§6.4).

Owner questions that shape them are listed once in the [FSD index](../03-fsd/README.md#open-questions-for-the-owner-all-fsds):
SAF-1 and SAF-2 are decided (2026-12-16: hybrid staffing with an in-house safety lead, SAF-BR-12; case evidence kept
2 years after resolution with legal hold, SAF-BR-13), so trust and safety can start from its TSD, built in slices T1–T5 (trust-safety TSD §13.1, approved 2026-12-16; T1–T5 built, §13.3, §13.5, §13.7, §13.9, §13.11 and §13.13; T5 split 2026-12-17; payout holds wait for payments slice E3); PAY-1 and PAY-2
no longer block payments (ADR-0021: rails are adapters, chosen when real rails come). The trust-safety and notification
TSDs list what must exist before their code (§13 of each).

### 3.3 Docs
- Refreshed 2026-12-15, folder by folder in order (00-business, 01-requirements, ADRs, 02-hla, 03-fsd, 04-tsd,
  spikes, this page): each now says what is decided and what is built. HLA flows have as-built sections; the FSD
  index summarises the build per FSD; the TSD index marks which services are built.
- Still estimates: the capacity and cost models (nothing measured until the spikes).
- Phase 5 (cross-cutting) is deferred; the threat model records what is built (§9 there).
- ADRs: 0014 `Accepted` (2026-12-15, its gate met locally), 0017 and 0018 `Accepted`, 0019 `Accepted` for CI.
  0001–0013, 0015, 0016 and 0020 are `Proposed`; the [ADR index](../adr/README.md) records the evidence the local
  build gives each gate. ADR-0020's gate is counsel on vehicle age (SVC S3).

## 4. Left — the AWS deployment phase
Everything in [hardening.md §3](hardening.md): Istio ambient with the generated policies, IRSA, MSK IAM ACLs, KMS and
Secrets Manager, WAF and CloudFront, backups and vault lock, Terraform, image signing and admission, ArgoCD, and the
real attestation verifiers. Every service refuses `ENV` other than `local` until then.

## 5. Left — measurements
The spikes (S-00 region and services check, S-01 connection plane, S-02 Valhalla, S-03 Valkey + H3, S-04 dispatch
simulation) have harnesses in `tools/` and run on AWS in short windows (ADR-0015 D3). No SLO is measured under load.

## 6. Next: the Android apps (`go-android`)

### 6.1 Decided
- Product name **Go**. One repository, `github.com/h2a26/go-android`, cloned beside this one in the workspace
  (`/Users/heinhtetaung/work/go/go-android`), holding the **rider** and **driver** apps (ADR-0016 D1).
- **Pure native Kotlin and Jetpack Compose**, for the best performance and platform fit on Android. Not Kotlin
  Multiplatform: iOS will be native Swift and SwiftUI in `go-ios`, later.
- Platform decisions the apps inherit: Cronet for HTTP/3 to the device gateway with connect-kotlin (ADR-0001);
  Google Maps SDK (ADR-0002 D1); BFF HTTP/JSON APIs from `api/openapi` (ADR-0006); W3C trace context on every call
  (ADR-0014); attestation through Play Integrity (TM-03); contracts pinned to a backend tag (ADR-0016 D1).

### 6.2 Docs (written 2026-12-06, in `go-android/docs/`)
Like the backend: decisions as ADRs before code, one technical spec per app, each linking to the platform FSDs and
ADRs rather than copying them. Android records are numbered `AND-NNNN` so they never collide with these. All are
`Proposed`; their gates are spikes A-1 to A-4 and a walking skeleton (go-android's ADR index).

| Doc | Decides |
|---|---|
| AND-0001 App architecture | Single activity, Compose, Navigation 3 with app-owned back stacks; `ui → domain → data`; one immutable `StateFlow<UiState>` per screen; the server is the truth (`Sync()`, `GET …/active`); `Outcome` and `AppError` mapped from Problem `type` |
| AND-0002 Modules and build | `:app:rider`, `:app:driver`, `:core:*`, `:feature:*` (features never depend on each other); convention plugins and a version catalog; minSdk 29, target and compile SDK 37; flavors `local`, `staging`, `prod`; application ids `com.h2a26.go.rider` and `com.h2a26.go.driver` (agreed); each app versioned and released on its own |
| AND-0003 Dependency injection | Hilt with KSP; a session scope dropped at sign-out |
| AND-0004 Networking and contracts | Contracts vendored from a tag with checksums; OkHttp with the Cronet interceptor for HTTP/3 (spike A-1 on streaming); openapi-generator (spike A-2 on 3.1) and connect-kotlin; header, auth, idempotency and retry rules; H3 cell on the device (spike A-4) |
| AND-0005 Local data | Room for the 600-point location buffer and pending trip actions; Proto DataStore for session, sequence counters and cached state; nothing backed up |
| AND-0006 Driver background work | A `location` foreground service exactly while online; while-in-use permission only (Driver FSD §5 amended to match, with product's agreement); server-tuned intervals; battery and data budgets (spike A-3) |
| AND-0007 Security | Access token in memory, refresh token under Tink and the Keystore; Play Integrity standard requests; SPKI pins on Cronet and OkHttp; no PII in logs; R8; Play App Signing |
| AND-0008 Observability | OpenTelemetry spans per user action with `traceparent`; offer accept continues the offer's trace; Crashlytics with `trace_id`; cold start, jank and ANR budgets |
| AND-0009 Testing and CI | JVM-first tests (unit, Room, Compose, Roborazzi screenshots), instrumented and end-to-end on an emulator against the local stack; GitHub-owned actions only; Renovate 14 days; minutes shared with this repository's quota |
| `tsd/rider.md`, `tsd/driver.md` | Screens and navigation, flows mapped to FSD IDs and BFF calls, stream handling, state, offline and error behaviour, permissions, the M1 scope and the backend gaps per screen |

The repository is on GitHub (`h2a26/go-android`, private). The owner approved read-only CI access from it to this
repository for the apps' end-to-end run (a deploy key, created with that workflow; AND-0009 D3).

### 6.3 Spikes (run 2026-12-06; results in `go-android/docs/spikes/`)
- **A-1** Cronet and connect-kotlin: unary calls, the device stream, the drain trailer `reconnect-after-ms` and the
  reconnect all work through the Cronet interceptor, on HTTP/2. QUIC never negotiated with the local gateway (its
  certificate is from the private dev CA, which Chromium refuses for QUIC), so **HTTP/3 is still to be shown on a
  gateway with a publicly trusted certificate**: the S-01 run on AWS (§4) or the first staging environment.
- **A-2** openapi-generator on the 3.1 specs: passes. It found eleven defects in `api/openapi/` that oapi-codegen
  had tolerated: nine descriptions with an unquoted comma inside a YAML flow mapping (the rest of the sentence
  became a stray key), and the `Problem` schema in `driver.yaml` and `ops.yaml` copied from the `Problem`
  response (so the Go type was `interface{}`). Fixed, the BFF servers regenerated, and `api/openapi/spec_test.go`
  now validates all three specs in `make ci`. The contracts changed, so `go-android` vendors them from the next
  tag, `api/v1.0.1`.
- **A-3** battery and data: needs physical phones; it runs on the walking skeleton's driver app.
- **A-4** H3 on the device: h3-java 4.5.1 gives the same resolution-8 cells as h3-go (4,000 vectors).

For local development the apps reach the stack at `10.0.2.2`; the spike's script issues the gateway a dev-CA
certificate with that address in its SAN. The local gateway certificate could carry it by default (a small
change to the cert script) once the walking skeleton needs it.

The backend's `make e2e` had a latent flake found on the way: a random pickup whose road route to the drop-off
detoured for kilometres made the drive outlast the 10-minute timeout. The test now draws another pickup when the
route is over 1.5 km.

**Walking skeleton (run 2026-12-09).** On an emulator against this stack: a rider signs in and sees nearby cars; a
driver signs in, confirms the phone, goes online, gets a dispatch offer over the gateway stream and accepts it, in
the booking's trace. Build-time and size budgets are met. Results, and what is still open (the map needs a Maps API
key that covers Android; no CI yet), are in go-android's AND-0002 Validation.

Seen on the way: just after `make up`, the first quote answered 503, because Valhalla's first route took longer than
pricing allows; a minute later quotes worked.

**Next: the Figma prototype** ([plan](app-prototype.md)). The owner decided on 2026-12-09 to design both apps in Figma
before building their screens, then chose the look and asked for the UX to be explored first
([app UX](app-ux.md), approved). Stage 1, colours, text styles and components, is built and awaits review, now with three service types and nine pictured car models.

**Service types** ([SVC](../03-fsd/09-service-types.md), ADR-0020 revision 2, `Proposed` until counsel answers S3 on
vehicle age; owner decisions S1, S2, S4 taken 2026-12-15). Built locally and committed (`b39e30a`): the service type
registry in pricing, read every 30 s by driver-supply and location; rules with per-city switch-off and the weekly
schedule; the model catalog, held types and the weekly run in driver-supply; the catalog and `GetCatalog` in pricing;
the BFF endpoints. Not yet: a ratings feed into Plus, ops editing of models, the notice on a rule change, a picture CDN. App code for the core flow starts once stage 2 of that plan is approved.

### 6.4 Backend gaps the apps will meet
Places and autocomplete, pickup points, receipts, push notifications (notification service), in-app chat and masked
calls, SOS (trust and safety), and the real attestation verifiers. The first app milestones can use what exists
(sign-in, nearby cars, quote, book, track, pay by card or cash, driver onboarding, online, offers, trip, earnings);
each gap gets a backend task when an app screen needs it.

The app specs add: document upload URLs and the liveness vendor (driver-supply), a push to wake a frozen driver app
for an offer (notification), and an OTLP endpoint for app spans (platform); each TSD's §8 lists the gaps per
screen. Driver FSD §5 no longer asks for "always" location: a foreground service with while-in-use permission
meets its aim (AND-0006), agreed with product on 2026-12-06.
