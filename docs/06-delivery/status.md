# Delivery status: what is built, what is left

| | |
|---|---|
| As of | 2027-01-01 |
| Sources | Each TSD's implementation-status section (the detail lives there), [ADR index](../adr/README.md), [threat model §9](../05-cross-cutting/threat-model.md) |
| Next | Backend: the owner picks from the queue (§3.2). Apps (§6): the Android apps have the core flows (M1, closed 2026-12-23), driver navigation, and safety, money and driver sign-up (M2, built 2026-12-30); of M3, parts 1 to 3 without deleting the account, and the list of rides, are built (2027-01-01). The company is called **Radish** since 2026-12-31; its [logo](../design/logo-radish.md) and [colours](../design/colour.md) are in both apps, the names "Go" and "Go Driver" not changed yet. Local tooling to explore the stack: [local-stack.md](local-stack.md) (§7) |

This page is the one place that says where the system stands. It summarises; when it disagrees with a TSD's
implementation-status section, the TSD is right and this page is stale.

## 1. Summary
**Built, on the local Docker stack (ADR-0015), and tested end to end by `make e2e`:**
- **Booking:** a driver onboards and goes online; a rider signs in, sees nearby cars, adds a card, gets a quote over
  real roads and books. Dispatch offers the trip over the device gateway's stream, the driver drives it, and trip
  map-matches the trace and finalises the fare.
- **Money:** payments captures the card, and the ledger posts balanced journals.
- **Corrections:** refunds, vouchers, carried fees and write-offs.
- **Payment engine** on simulated rails (ADR-0021), complete: the ledger of record with daily and month closes,
  payment instructions, settlement and three-way reconciliation, daily payouts with holds, bank-transfer refunds,
  statements, FPX/DuitNow checkout for debts, chargebacks.
- **Trust and safety:** SOS, cases, evidence, ride check, reports and blocks, integrity and fraud rules.
- **Service types:** Economy, Comfort and Plus, with the model catalog.
- **Driver sign-up** (2026-12-30): photos of papers, the lesson and the terms from the backend, reasons from a fixed
  list, appeals and refusals (driver-supply TSD §5.8 to §5.10).
- **A driver who gives a job back is free at once** (2027-01-01): trip says so with `DriverUnassigned`, and location and
  driver-supply act on it (trip TSD §12).
- **Fair waiting and cancelling** (2027-01-01): both apps get the waiting clock at the pickup, and cancelling is free when
  the driver asked for it or is very late (trip TSD §5.4 and §5.8).
- **Names instead of points** (2027-01-01): a trip keeps what its pickup and drop-off are called, an offer names the
  two parts of town, and the driver's API names the street for a call to 999 (trip TSD §5.9).
- **The rider's own things** (2027-01-01): one default card at all times (payments-ledger TSD, PAY-BR-35), and the list of
  rides (trip TSD §5.11).
- **Who the driver meets** (2027-01-01): riders say what they want to be called (identity TSD §5.9) and can leave a note
  for the driver of one ride (trip TSD §5.10). Only the driver of the trip gets them, and never in an offer.
- **The page behind a shared trip** has the Radish colours and mark (2027-01-01, trust-safety TSD §13.14).
- **Ops console:** reviews, suspensions, parameters with four-eyes approval, refund review, safety cases and
  Finance's books. Every write is audited first.

Every service runs on mTLS with default-deny allowlists.

**Not built** falls in four groups:
- product features the FSDs specify but no service has yet (§3.2);
- the production half of controls that need AWS (§4);
- measurements on AWS (§5);
- the mobile apps (§6).

## 2. Built

### 2.1 Services (15 deployables)
| Service | Built | Key gaps (TSD §12) |
|---|---|---|
| trip | Lifecycle, cancellations and fees, arrival geofence, fare finalisation from the map-matched trace, payment blocks, object-level authorisation, `trip` parameter set recorded on each trip | PIN check, destination change, ratings, a list of trips for the driver, waiting times per zone |
| identity | Phone OTP with phone, device and IP limits and a prefix alarm; tokens, refresh families, JWKS; device confirmation; the `identity` parameter set; OTP step-up for bank accounts (E3a) | `ResendOtp`, risk scoring, consents, deletion, key rotation |
| driver-supply | Onboarding; documents with photos, the lesson and the terms, appeals; liveness (stand-in vendor); online and offline; enforcement; debt flags; the `driver-supply` parameter set; service types (model catalog, held types, weekly run, per-city switch-off); safety holds from trust-safety | The S3 store, OCR and KYC, quality and its feed into Plus (until then no driver can hold Plus), the notice before a type is taken away |
| location | Ingest, geo index, traces, viewport, reconciler, supply sampler | Trace archive, suspect-ping reports, break-glass writes |
| maps | Routes, ETA matrices, map matching over Valhalla, place search with Photon, saved and recent places, zones, the `maps` parameter set | Pickup points, no-pickup zones (nothing checks them yet), ETA model, toll list |
| pricing | Signed quotes and ranges; surge, promos, tolls; final fares by recorded version; refund fare review; refund vouchers; carried fees; promo blocks from trust-safety; the `pricing` parameter set; the service type registry and catalog (ADR-0020 r2) | Re-quote on change, promo campaign approval, emergency-cap API |
| dispatch | Region actors, sequential offers, scoring, timeouts, auto-offline, explain, the `dispatch` parameter set, mutual blocks from trust-safety | Zone rules and airport queue, batching |
| device-gateway, push-router | HTTP/3 and HTTP/2 streams, delivery with acks, drain, sync | Break-glass mode, QUIC per-IP limits |
| ledger | Double-entry journals, insert-only by trigger and grants, earnings and positions. **E1:** the chart of accounts as a four-eyes parameter set, accounting dates, daily and month close, manual journals and reversals, trial balance, balance sheet, P&L, account history. **E2–E4:** journals for settlement, bank payouts, payouts and returns, bank-transfer refunds, debt payments and chargebacks | Hash chain |
| payments | **Phase 1:** stand-in card provider, holds, captures with retries (Temporal), unpaid balances, debt. **Slice A:** refunds with agent review and fare review, vouchers, carried cash fees, write-offs with recovery, nightly ledger invariant checks. **E2:** payment instructions for every rail movement, simulated settlement and bank statement, three-way reconciliation with breaks and suspense. **E3:** payout bank accounts with OTP step-up, name check and cool-off; daily payouts with debt netting, two-person hold release, failures and returns; refunds by bank transfer; driver statements as data. **E4:** FPX/DuitNow checkout for riders' and drivers' debts; chargebacks from the stand-in's dispute feed with an automatic evidence pack (no locations), Finance submit or accept, won and lost cases settled and reconciled. Trust-safety's card-testing and refund checks | Real PSP, bank and payout rails; statement PDFs; e-invoices and tax (slice D) |
| trust-safety | **T1:** SOS, P1 cases and the driver hold, share links, the case queue, SLA escalation, paging (logged locally). **T2:** evidence copied into cases, the retention purge, legal holds. **T3:** ride check (long stop, route deviation, "Are you OK?"). **T4:** reports with the P2 hold, lost items, rider and safety blocks honoured by dispatch, the disclosure log. **T5a:** mock location, impossible speed, odd trips, repeated cancels, the four-eyes risk rule set. **T5b:** card testing, refund abuse, accounts per device and number range. **For the apps' safety screens (2026-12-30, TSD §13.14):** an SOS keeps the sent link, only the rider answers for the rider at night or off the road, late calls for help become P1, reports without words, and the web page behind a shared link, with our map | `ts-pay` (chargebacks as risk signals; payments now emits them); the lake's nightly fraud jobs; the 1-star block (needs ratings); SMS to emergency contacts |
| rider-bff, driver-bff, ops-bff | The apps' and console's HTTP APIs (OpenAPI 3.1); idempotency, rate classes, version gate; staff OIDC and audit; routes for every built domain above (refunds, vouchers, receipts, outstanding and checkout, bank accounts, payouts and statements, SOS, share links, reports, blocks, safety cases, Finance's ledger, reconciliation, payouts, holds and chargebacks) | Routes for what no service has yet (bffs TSD §12). **The ops console has no web app** |

Not started: **notification** (TSD drafted; push-router and identity hold stand-ins).

### 2.2 Platform kit (`internal/`)
`obs` (OTel traces, metrics, logs; no PII), `config`, `run` (lifecycle, health), `grpcx` (servers, clients, error
mapping, mTLS and allowlists), `authn` (token verification, subject rules), `rpcpolicy` (the call graph, ownership
rules, event producers), `params` (parameter store), `outbox`, `kafkax` (consumers with DLQ and producer checks),
`pgdb` (migrations, transactions, leader-elected jobs), `valkeyx`, `idem`, `bffkit`, `devca`, `valhalla`,
`mapmatch`, `geo`, `fieldcrypt`, `driverstate`, `edge`, `clock`, `apperr`, `svctypes` (the service type registry and
its background reader), `carpics` (car picture keys and colours).

gRPC clients and OTLP exporters skip the service-config DNS lookup (`grpc.WithDisableServiceConfig`), and client
reconnects back off to at most 2 s. On a slow resolver, the `_grpc_config` TXT lookup had cost 5 s per connection.

### 2.3 Hardening round 1 (H1–H9)
All nine controls are built in their local form and tested ([hardening.md §5](hardening.md)). The deliberate
local-only stand-ins (dev CA, local secrets in `.env.example`, the dev attestation and OTP code) are refused or
inert outside `ENV=local`.

### 2.4 Quality gates
- **Tests:** unit and property tests (`make test`), integration tests on the stack (`make test-integration`), and
  the end-to-end test (`make e2e`, about 3 minutes, covering booking, money, safety and Finance).
- **`make ci` (ADR-0019):**
  - runs gofmt, vet, golangci-lint, generated code, `buf lint` and `buf breaking`, unit tests, govulncheck and
    gitleaks;
  - passes in full since Go 1.26.12 (2026-12-19).
- **On GitHub:**
  - the `ci`, `integration` and `images` workflows run on every push;
  - the nightly `e2e` workflow is scheduled for 02:00 MYT (GitHub starts it hours late at times).

## 3. Left — backend

### 3.1 Close out round 1
**Done:**
- `make ci` with every checker.
- The service image (distroless, `nonroot`).
- Parameter sets recorded on decision rows (ADR-0018).
- The contract tags for `go-android`: `api/v1.0.0`, `api/v1.0.1`, on 2026-12-19 `api/v1.1.0`, and on 2026-12-21
  `api/v1.1.1`: `off` quoted in `driver.yaml`, which YAML 1.1 tools read as false (no change on the wire); on 2026-12-23
  `api/v1.2.0`: place search and riders' own places; on 2026-12-24 `api/v1.3.0`: the live route and the quote's road;
  on 2026-12-29 `api/v1.4.0`: navigation for the driver; on 2026-12-30 `api/v1.5.0`: the ride-check prompt,
  reports without words, and the arrival time on a shared trip; on the same day `api/v1.6.0`: driver sign-up with photos, the
  lesson, the terms and appeals. Next, not tagged yet: `api/v1.7.0` with the contracts of 2027-01-01.
- The repository on GitHub, now **public**. On 2026-12-18 the 33 local commits were pushed, with tool state
  (`.omc/`) left out and the GitHub noreply address as author.
- The nightly e2e has run on GitHub every night since 2026-12-05; the first 13 runs failed, and the first
  green one was 2026-12-19:
  - **2026-12-05 to 2026-12-09:** the tests ran and failed the log check on one ERROR, from pricing's surge job when
    a dependency was not ready yet at startup. Since E4a such a failure logs WARN ("periodic job deferred").
  - **From 2026-12-10:** the runs failed while starting the stack, because PGDG had dropped the pinned PostGIS
    build from its live pool. The Postgres image now fetches from `apt-archive.postgresql.org`, which keeps every
    build, with unchanged checksums (2026-12-18).
  - **2026-12-11:** one run failed while building the tiles.

- Go 1.26.12 and every Go module at its latest release (2026-12-19). It fixes the five standard-library advisories
  that kept `govulncheck` red (GO-2026-7037, 7039, 7049, 7051, 7052). The 14-day minimum release age that had held it
  back is removed (ADR-0019, revision of 2026-12-19).

**Left:**
1. **Branch protection on `main`.** It is free now that the repository is public; whether to require reviews and
   checks is the owner's call.

### 3.2 Queue: product features not yet built
Each starts at its FSD and follows the order in [docs/README.md](../README.md#how-to-contribute). Done, in the
order agreed:

| Item | Slices | Built |
|---|---|---|
| Trust and safety | T1–T5b | 2026-12-16 to 2026-12-17 |
| Payments phase 2, slice A (money corrections) | A1–A4 | 2026-12-15 to 2026-12-16 |
| Payments phase 2, the engine on simulated rails ([ADR-0021](../adr/0021-payment-engine.md)) | E1 ledger of record, E2 instructions, settlement and reconciliation, E3a–c payouts and bank refunds, E4a checkout, E4b chargebacks | 2026-12-17 to 2026-12-18 |

Left, for the owner to order:
- **`ts-pay`**: trust-safety reads `Refunded` and `ChargebackOpened` as risk signals (trust-safety TSD §13.11; now
  unblocked).
- **Notification**: push, SMS and WhatsApp through one service (TSD drafted, readiness in its §13). Apps need it
  for a push that wakes a frozen driver app.
- **Open-source maps** ([ADR-0022](../adr/0022-open-source-maps.md), 2026-12-22, replaces Google): map tiles (MAP-1,
  **built 2026-12-23**), place search with saved and recent places (MAP-2, **built 2026-12-23**; the rider app uses it),
  route lines and arrival times (MAP-3a, **backend built 2026-12-24** and checked on the local stack with a ride through
  central KL; the **rider and driver apps built 2026-12-24**), in-app navigation (MAP-3b, **built 2026-12-29**
  and checked on the local stack from KLCC to Sunway; its test drives, S-05, are open), traffic (MAP-4), pickup points and
  aliases (MAP-5).
- **Smaller gaps per TSD §12**: ratings (and the 1-star block; rules proposed in trip TSD §5.12), re-quote on change, zones and
  the airport queue, earnings per trip.
- **A web app for the ops console**: its API has 69 operations and no screens; no document plans the app yet.
- **Later, with real rails**: real PSP, bank and payout adapters; statement PDFs; e-invoices and tax (payments
  slice D). PAY-1 and PAY-2 choose the providers; they no longer block design (ADR-0021).

Open owner questions are listed once in the
[FSD index](../03-fsd/README.md#open-questions-for-the-owner-all-fsds). SAF-1 and SAF-2 were decided on 2026-12-16,
and payments' E4 choices on 2026-12-18 (PAY FSD).

### 3.3 Docs
- **The ADRs:**
  - 0014, 0017, 0018 and 0021 are `Accepted`; 0019 is `Accepted` for CI.
  - 0001–0013, 0015, 0016 and 0020 are `Proposed`; the [ADR index](../adr/README.md) records the local evidence
    for each gate.
  - ADR-0020's gate is counsel on vehicle age (SVC S3).
- **Current through E4b:** the FSD and TSD indexes, each TSD's implementation-status section, and this page.
- **Still estimates:** the capacity and cost models (nothing measured until the spikes).
- **Deferred:** phase 5 (cross-cutting). The threat model records what is built (§9 there).

## 4. Left — the AWS deployment phase
Everything in [hardening.md §3](hardening.md): Istio ambient with the generated policies, IRSA, MSK IAM ACLs, KMS and
Secrets Manager, WAF and CloudFront, backups and vault lock, Terraform, image signing and admission, ArgoCD, and the
real attestation verifiers. Every service refuses `ENV` other than `local` until then (location, push-router, device-gateway and
the three BFFs since 2027-01-01; each of the 15 was started with another value to see it).

## 5. Left — measurements
The spikes (S-00 region and services check, S-01 connection plane, S-02 Valhalla, S-03 Valkey + H3, S-04 dispatch
simulation) have harnesses in `tools/` and run on AWS in short windows (ADR-0015 D3). No SLO is measured under load.

## 6. Next: the Android apps (`go-android`)

### 6.1 Decided
- Product name **Go**. One repository, `github.com/h2a26/go-android`, cloned beside this one in the workspace
  (`/Users/heinhtetaung/work/go/go-android`), holding the **rider** and **driver** apps (ADR-0016 D1).
- **Pure native Kotlin and Jetpack Compose**, for the best performance and platform fit on Android. Not Kotlin
  Multiplatform: iOS will be native Swift and SwiftUI in `go-ios`, later. Recorded on 2026-12-21 in
  [AND-0012](https://github.com/h2a26/go-android/blob/main/docs/adr/0012-native-android.md) (native, not
  cross-platform or hybrid). Inside the apps: strict Clean Architecture layers, with modules named after this
  repository's [contexts](../02-hla/context-map.md)
  ([AND-0013](https://github.com/h2a26/go-android/blob/main/docs/adr/0013-clean-layers-and-boundaries.md)).
- Platform decisions the apps inherit: Cronet for HTTP/3 to the device gateway with connect-kotlin (ADR-0001);
  MapLibre with our own tiles (ADR-0022, AND-0014); BFF HTTP/JSON APIs from `api/openapi` (ADR-0006); W3C trace
  context on every call
  (ADR-0014); attestation through Play Integrity (TM-03); contracts pinned to a backend tag (ADR-0016 D1).

### 6.2 Docs (in `go-android/docs/`)
Since 2026-12-19 they follow the same sequence as these, from `00-business` to `06-delivery`, and hold only what is
specific to Android: phones and Play rules, quality targets with IDs, architecture and flows, which requirement
arrives in which release, and how the apps implement the shared [design system](../design/design-system.md). What
both platforms share is in [design/](../design/README.md). Android's own status page says what is next there.

Records are numbered `AND-NNNN` so they never collide with these. All are `Proposed`.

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
| AND-0009 Testing and CI | JVM-first tests (unit, Room, Compose, Roborazzi screenshots), instrumented and end-to-end on an emulator against the local stack; GitHub-owned actions only; Renovate weekly |
| AND-0010 Design source | Figma is where screens are designed; colours, type and spacing reach the code through a versioned file here in `design/figma/`; no screen is coded before its flow is approved |
| AND-0011 Rider location | Android's location button instead of the location prompt, for Play's policy of 27 January 2027; agreed by the owner |
| `04-tsd/rider.md`, `driver.md` | Screens and navigation, flows mapped to FSD IDs and BFF calls, stream handling, state, offline and error behaviour, permissions and the backend gaps |

The repository is on GitHub (`h2a26/go-android`, private). Its end-to-end workflow
can check out this repository without a key, since this one is public.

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

**The Figma prototype** ([plan](app-prototype.md)). The owner decided on 2026-12-09 to design both apps in Figma
before building their screens, then chose the look and asked for the UX to be explored first
([app UX](../design/ux.md), approved). Stage 1, colours, text styles and components, is built, with three service
types and nine pictured car models. Since 2026-12-19 the shared design documents are in
[design/](../design/README.md): research on Grab, Bolt and inDrive, the UX rules and journeys, one screen list checked
against the backend, and the design system. Stage 1 was audited
against them on 2026-12-19 ([results](../design/design-system.md#8-stage-1-audit-2026-12-19)) and
approved by the owner on 2026-12-20. Stage 2, the core flow of both apps, was approved the same day; so were the
six other screens the first app release needs (R20, R21, R22, R27, D27, D30), the first part of stage 3. Planning them
showed that an outdated app could not finish a trip; the version gate now lets it
([ADR-0006](../adr/0006-external-api-bffs.md)). What the core screens still need from the backend is in
[screens.md §3](../design/screens.md#3-what-the-core-flow-still-needs); two items affect money (the arrival time, and the
free cancel of TRP-BR-12).

**Service types** ([SVC](../03-fsd/09-service-types.md), ADR-0020 revision 2, `Proposed` until counsel answers S3 on
vehicle age; owner decisions S1, S2, S4 taken 2026-12-15). Built locally and committed (`b39e30a`): the service type
registry in pricing, read every 30 s by driver-supply and location; rules with per-city switch-off and the weekly
schedule; the model catalog, held types and the weekly run in driver-supply; the catalog and `GetCatalog` in pricing;
the BFF endpoints. Not yet: a ratings feed into Plus, ops editing of models, the notice on a rule change, a picture CDN.

### 6.4 Backend gaps the apps will meet
Pickup points, push notifications (notification service), in-app chat and masked calls,
account deletion (Google Play requires it, in the app and on the web), and the real attestation verifiers. The first app milestones can use what exists
(sign-in, nearby cars, quote, book, track, pay by card or cash, driver onboarding, online, offers, trip, earnings);
each gap gets a backend task when an app screen needs it.

The app specs add: the liveness vendor (driver-supply; document uploads were built on 2026-12-30), a push to wake a frozen driver app
for an offer (notification), and an OTLP endpoint for app spans (platform); each TSD's §8 lists the gaps per
screen. Driver FSD §5 no longer asks for "always" location: a foreground service with while-in-use permission
meets its aim (AND-0006), agreed with product on 2026-12-06.

## 7. Local tooling: run, look inside, call

Added 2026-12-18 so the whole stack can be explored before the apps exist; the guide is
[local-stack.md](local-stack.md).

| Need | Tool |
|---|---|
| One command for every service | `make dev-up` / `dev-status` / `dev-logs S=` / `dev-restart S=` / `dev-down` ([dev.sh](../../tools/scripts/dev.sh)) |
| Databases | pgAdmin 4 with [servers.json](../../deploy/local/pgadmin/servers.json): the superuser and one server per service role |
| Kafka | Kafka UI on :8080; `make kafka-tail TOPIC=` decodes records by `ce_type`, locations hidden |
| Valkey | Redis Insight on :5540, pre-connected |
| How the system works together | four Grafana dashboards in the **Go** folder: system overview with the service graph, booking/money/safety, infrastructure (Postgres, Kafka, Valkey, Temporal read by the collector), service detail with Go runtime and DB pool metrics |
| Every feature step by step | the Postman collection in [api/postman](../../api/postman) (14 folders, 236 requests), with `make driver-phone` as the driver's phone; `make postman-run` runs it in Newman, and it passes against `make dev-up` |
| gRPC | `buf curl` or Postman gRPC with the developer certificate and reflection |

Found on the way and fixed: Postgres ran out of connections with every service up (`max_connections` 100, now 300
locally); the nightly e2e had failed since 2026-12-10 because the PostGIS package left the live apt pool (now
fetched from the archive with the same checksums).
