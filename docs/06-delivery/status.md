# Delivery status: what is built, what is under way, what is next

| | |
|---|---|
| As of | 2027-01-02, after the whole backend was read against its documents |
| Detail | Requirement by requirement: [FSD index](../03-fsd/README.md#state-of-the-requirements). Per service: the last section of each [TSD](../04-tsd/README.md). Who calls whom: [system map](../02-hla/system-map.md) |
| Apps | [go-android's status page](https://github.com/h2a26/go-android/blob/main/docs/06-delivery/status.md) |

This is the one page that says where the system stands. When it disagrees with a TSD, the TSD is right and this page is stale.

## 1. At a glance

- **15 services run on the local stack** and carry a ride from sign-in to the driver's payout: `make e2e` proves it on every run.
- **65 of the 109 launch requirements are built, 27 partly, 17 not.**
- **Nothing runs in the cloud yet**, and nothing is connected to a real provider: cards, bank, payout rail, SMS, push, face
  and paper checks are stand-ins. Every service refuses to start with an `ENV` other than `local`.
- The company is **Radish**; the product is still called Go in code and apps.

## 2. Built

| Area | What works, end to end on the local stack |
|---|---|
| Booking | Sign-in with a code; place search; quotes over real roads with a fixed price; offers one driver at a time; live route and arrival time; free waiting and its clock; fair cancelling; the fare from the way really driven; names instead of points; a note for the driver; the list of rides |
| Service types | Just Go, 6 Seats, Plus; names, rules, fares and car models without a release. **Plus has the rules of Just Go for drivers and fees until ratings exist** ([SVC decision S5](../03-fsd/09-service-types.md)); its own fare and its car rules stay |
| Drivers | Sign-up with papers, lesson and terms; going online with a face check; offers, navigation, cash; earnings per day, debt, bank account, payouts, statements; appeals |
| Money | Holds and charges with retries; unpaid balance; refunds with fare review, vouchers, bank transfers; carried fees; write-offs; double-entry books with daily and monthly close; reconciliation; daily payouts with holds; FPX and DuitNow checkout; chargebacks |
| Safety | SOS with a way round an outage; cases with targets; evidence with retention and holds; ride check; reports, lost items, blocks; shared trips; rules against false positions and fraud |
| Console (API only) | Reviews, suspensions, parameters with two people, refunds, safety cases, the books. Every write is audited first |
| Platform | mTLS and allowlists between services; parameter store; outbox with pruning; dead-letter topics; leader-elected jobs; traces, metrics and logs without personal data; log level of a running service (`PUT /loglevel`) |
| Seeing the system | The [system map](../02-hla/system-map.md), the [flows](../02-hla/flows.md) step by step and the [endpoints](../02-hla/endpoints.md) are **made from the code** (`make sysmap`) and checked in `make ci`; five Grafana dashboards ([local stack](local-stack.md)) |

## 3. Under way

| What | State |
|---|---|
| Third release of the apps (M3) | Backend and apps: fair waiting, names and note, saved places and default card, list of rides are built. Rest: §4 |
| Maps of our own ([ADR-0022](../adr/0022-open-source-maps.md)) | Tiles, place search, route lines and navigation built. Test drives (S-05) open |
| Contracts for the apps | Last tag `api/v1.6.0`. The next, `api/v1.7.0`, is not tagged: it holds everything since 2027-01-01 |

## 4. To do, in order

The owner confirms the order. Each starts at its FSD ([how to contribute](../README.md#how-to-contribute)).

1. **Ratings** ([trip TSD §5.12](../04-tsd/trip.md), rules proposed): rider rates driver, then driver rates rider; after one
   star the two are kept apart. **Then refactor Plus:** bring back SVC-P-05..07 (rating 4.85, 50 rated trips, 5 %
   cancelled), and decide its fees again.
2. **Earnings per trip** for drivers.
3. **Notification**: push, SMS, WhatsApp, chat and masked calls. The only one of the 16 services not started;
   [its TSD](../04-tsd/notification.md) is the design. Waiting for it: waking a frozen driver app, emergency contacts, receipts by
   email, reminders.
4. Change of destination; trip PIN; pickup points and no-pickup zones (MAP-5); traffic (MAP-4).
5. Consents and deleting an account (legal texts first).
6. Zones: airport queue, arrival distance and fees per zone. Free waiting and the no-show time can already differ by city,
   type or zone ([trip TSD §8](../04-tsd/trip.md)); today they are 3 and 5 minutes everywhere (owner, 2027-01-02).
7. A web app for the console; search, audit viewer, reports, messages to drivers.
8. `ts-pay`: refunds and chargebacks as signals for the safety team.
9. Real providers: cards, bank, payout rail (PAY open questions 1–2); e-invoices; statements as PDF.

### Smaller gaps found in the review

| Gap | Where |
|---|---|
| There is no toll list, so no fare has a toll yet; `toll_plazas` and `toll_rates` are empty | pricing |
| The emergency cap on surge and new promo campaigns are set by command, not in the console | pricing |
| A driver who is deactivated stays signed in until the token ends; they cannot go online | identity, driver-supply |
| The grace rule for an outage of identity exists, but no service switches it on | `internal/authn` |
| Old sign-in tokens, trips and online records are kept for ever | identity, trip, driver-supply |
| identity and driver-supply have no metrics of their own, payments none for collections | observability |
| Car models are added by migration only | driver-supply |
| Signing keys are not changed by themselves | identity |

## 5. Services

| Service | Left to build |
|---|---|
| trip | Ratings, change of destination, PIN, arrival distance and no-show time per zone |
| dispatch | Zone rules, airport queue, batching |
| location | Archive of traces, reports of suspicious positions |
| device-gateway, push-router | Limits per address for QUIC; a break-glass mode |
| maps | Pickup points, no-pickup zones, a model for arrival times, toll list |
| pricing | New quote on a change, approval of promo campaigns, an API for the emergency cap |
| identity | Consents, deletion, change of keys, a second try to send a code, risk scoring |
| driver-supply | Real paper and face checks, S3, ratings into quality |
| payments, ledger | Real rails, e-invoices, earnings per trip |
| trust-safety | What waits for notification and ratings; `ts-pay`; live view for the safety team |
| rider-bff, driver-bff, ops-bff | The check of the phone; the endpoints for the above |
| notification | Everything |

## 6. Quality

- **`make ci`**: format, vet, lint, generated code, contracts, unit tests, known vulnerabilities, secrets. `make check` alone runs
  **no** unit tests.
- **`make test-integration`**: every service against real Postgres, Kafka, Valkey and Temporal. **`make e2e`**: the whole system,
  about 5 minutes.
- On GitHub: `ci`, `integration` and `images` on every push, `e2e` each night.
- Hardening round 1 is built in its local form ([hardening.md](hardening.md#5-result)).
- Open for the owner: protection of the `main` branch.

## 7. The AWS phase

Not started: everything in [hardening.md §3](hardening.md#3-left-for-the-aws-deployment-phase), and the real check of
phones. No target is measured under load: the [spikes](../spikes/README.md) have their tools and run on AWS in short windows
(ADR-0015 D3). Capacity and cost are estimates until then.

## 8. Decisions

[ADRs](../adr/README.md): 0014, 0017, 0018 and 0021 are `Accepted`, 0019 for CI; the others are `Proposed` with their local
evidence. Questions for the owner are in one list in the [FSD
index](../03-fsd/README.md#open-questions-for-the-owner-all-fsds).
