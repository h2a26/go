# Context Map and Event Catalog

## 1. Bounded contexts and relationships

```mermaid
flowchart TB
  subgraph Core["Core domain - where we win"]
    DSP["Dispatch"]
    PRC["Pricing"]
    LOC["Location"]
  end
  subgraph Supporting["Supporting"]
    TRP["Trip"]
    DS["Driver Supply"]
    MAPS["Maps Platform"]
    TS["Trust & Safety"]
    LED["Ledger"]
    PAY["Payments"]
  end
  subgraph Generic["Generic"]
    ID["Identity"]
    NOT["Notification"]
  end

  DSP -- "sync: nearby candidates" --> LOC
  DSP -- "sync: ETA matrix" --> MAPS
  DSP -- "sync: AssignDriver" --> TRP
  PRC -- "sync: route, ETA" --> MAPS
  PRC -- "sync: nearby supply for pickup ETA" --> LOC
  TRP -- "sync: ClaimQuote, FinalizeFare" --> PRC
  TRP -- "sync: MatchTrace, Route (live route, navigation)" --> MAPS
  TRP -- "sync: GetTrace, GetPosition" --> LOC
  PAY -- "sync: GetTrip (refund)" --> TRP
  PAY -- "sync: fare review replay" --> PRC
  TRP -. "event: job requested" .-> DSP
  TRP -. "events: trip lifecycle" .-> LOC & LED & PAY & TS & NOT
  DSP -. "events: offer lifecycle" .-> TRP
  DS -. "events: driver status" .-> DSP & LOC
  PAY -. "events: charge, refund, payout" .-> LED & NOT
  PAY -. "events: refund, rider outstanding" .-> PRC
  PRC -. "events: voucher lifecycle" .-> LED
  LOC -. "event stream: pings" .-> TS
  DS == "background: service type registry" ==> PRC
  LOC == "background: service type registry" ==> PRC
  LOC == "background: reconciler" ==> DS & TRP
```

Solid = synchronous gRPC on a request path. Dotted = Kafka events. Thick = background gRPC reads off the request path,
each with a fallback: the service type registry (polled every 30 s, last-known or launch registry if pricing is down,
ADR-0020) and the location reconciler (TSD §5.5).

### Dependency rules
1. **No synchronous cycles.** Allowed sync direction: Dispatch → Trip → Pricing → Maps/Location, and Payments → Trip
   and Payments → Pricing for a refund request (neither calls Payments). Trip never calls
   Dispatch synchronously; it publishes `dispatch.job.requested.v1`. Dispatch never writes Trip state except through
   `Trip.AssignDriver`.
2. **Ledger and Payments are never on the booking path.** They react to events; a ledger or PSP outage cannot block
   a booking or a trip completion (NFR §1). Payments' own request paths (adding a card, a refund request) may call
   trip and pricing; nothing on the booking path waits for them.
3. **Identity is only on the request path at sign-in and token refresh.** Every other service verifies JWTs locally
   via JWKS. The few other callers are off the booking path: driver-supply (`ConfirmDevice`), trust-safety and ops-bff
   (`RevokeSessions`), notification (`GetContactPoints`).
4. **External vendors sit behind exactly one context** (see [C4 L1](c4-context.md#external-dependencies)).
5. **Background reads are not request-path calls.** A service may read configuration or repair state from another in the
   background, in any direction, if it keeps working on its last answer or a default when that service is down
   (the registry, the reconciler). Such a read must never sit on a request path.
6. **Trust & Safety is called, and acts through events.** driver-supply and payments call `CheckRisk`, dispatch calls
   `GetBlocks`; trust-safety itself calls only trip (`GetTrip`), location (`GetPosition`, and `GetTrace` for case
   evidence), notification (`ListChat`, `ListCalls`, for case evidence, off any request path; SAF-BR-13) and
   identity, and every action on other contexts travels as `RiskFlagged`, applied by the owner.

## 2. Data ownership

| Context | Owns (source of truth) | Others get it via |
|---|---|---|
| Identity | Rider/driver accounts, credentials, sessions | JWT claims; `identity.account.*` events |
| Driver Supply | Driver profile, documents, vehicles, eligibility, online/offline intent, service-type rules, vehicle model catalog, held service types | `supply.driver.status.v1` (incl. `ServiceTypesChanged`); gRPC `GetDriver`, `GetServiceTypes` |
| Location | Live position and operational state of drivers; active-trip traces | Valkey reads (dispatch, pricing); gRPC `Nearby`, `GetTrace`; `location.driver.ping.v1` |
| Maps | Zones, pickup points, road graph versions, ETA model | gRPC |
| Pricing | Fare rules, surge multipliers, quotes, promos and refund vouchers, toll tables, service type registry and catalog | gRPC `ClaimQuote`, `FinalizeFare`; `pricing.surge.updated.v1`, `pricing.promo.lifecycle.v1` |
| Dispatch | Jobs in search, offers, match decisions and their explanations | `dispatch.offer.lifecycle.v1` |
| Trip | Trip state, assignment, quote snapshot, final fare, ratings, cancellations | `trip.trip.lifecycle.v1`; gRPC `GetTrip` |
| Payments | Payment methods (PSP tokens), charges, refunds, payouts, e-invoices | `payment.*` events |
| Ledger | Journal and balances | gRPC `GetBalance`, statements |
| Trust & Safety | Safety cases, blocks, fraud scores | gRPC `CheckRisk`; `safety.*` events |
| Notification | Delivery log, templates, preferences | — |

### Driver operational state (who may change what)

`drv:{id}.state` in `valkey-geo` has several writers, so every transition is a compare-and-set on `state_ver`
(ADR-0004). The authoritative record of an assignment is always the Trip database (ADR-0009).

| Transition | Writer | Trigger |
|---|---|---|
| `offline → available` | driver-supply | Driver taps *Go online*, eligibility passes |
| attributes `tier_mask`, `cash_ok`, `pending_offline` | driver-supply (`set_attrs.lua`) | Go online, preference or debt change, go offline while busy |
| `available → offline` | driver-supply | Driver taps *Go offline*, or eligibility lapses, or no ping for 5 min |
| `available → offered` | dispatch | Offer created (TTL = expiry + grace) |
| `offered → available` | dispatch | Decline, timeout, or TTL expiry |
| `offered → en_route_pickup` | location (consuming trip events) | `DriverAssigned` |
| `en_route_pickup → arrived → on_trip` | location (consuming trip events) | `DriverArrived`, `TripStarted` |
| `on_trip → available` / `→ offline` | location (consuming trip events) | `TripCompleted` / `TripCancelled`, honouring a pending *go offline* |
| `en_route_pickup`, `arrived → available` / `→ offline` | location (consuming trip events) | `DriverUnassigned` (the driver cancelled, the trip searches again) / `TripCancelled`, honouring a pending *go offline* |

## 3. Event catalog (initial)

Naming per ADR-0003: `<domain>.<entity>.<event-or-stream>.v<major>`. Payloads are Protobuf; `ce_type` header names the message.

| Topic | Producer | Key | Main event types | Consumers |
|---|---|---|---|---|
| `location.driver.ping.v1` | device-gateway | `driver_id` | `LocationPing` | location (geo indexer, traces, tracking fan-out), trust-safety (spoofing), traffic-builder, lake |
| `device.outbound.v1` | dispatch, trip, location, driver-supply, trust-safety, notification (via outbox where DB-backed) | recipient `user_id` | `OfferCreated`, `OfferWithdrawn`, `TripUpdated`, `DriverPosition`, `RideCheckPrompted`, `ShiftEnded`, `Notice` | push-router |
| `device.delivery.acked.v1` | device-gateway | `user_id` | `DeliveryAcked` | dispatch (offer countdown) |
| `dispatch.decision.logged.v1` | dispatch (best effort) | `job_id` | `DecisionLogged` | lake (fairness and tuning analysis) |
| `platform.params.activated.v1` | every service owning parameters | parameter set | `ParamsActivated` | services caching those parameters (readers of pricing's service type registry poll instead) |
| `dispatch.job.requested.v1` | trip | explicit partition per dispatch region | `JobRequested`, `JobCancelled` | dispatch |
| `dispatch.offer.lifecycle.v1` | dispatch | `job_id` | `OfferSent`, `OfferAccepted`, `OfferDeclined`, `OfferExpired`, `NoDriverFound` | trip, pricing (demand), lake |
| `trip.trip.lifecycle.v1` | trip | `trip_id` | `TripRequested`, `DriverAssigned`, `DriverArrived`, `DriverUnassigned` (driver freed, the trip goes on), `TripStarted`, `TripCompleted` (fare pending, driver freed), `FareFinalized` (money acts on this), `TripCancelled`, `TripRated` | location, ledger and payments (`FareFinalized`, `TripCancelled`), notification, trust-safety, driver-supply (quality), pricing (demand, promos), dispatch (cancellations), trip fare finaliser, lake |
| `supply.driver.status.v1` | driver-supply | `driver_id` | `DriverApproved`, `DriverSuspended`, `DriverReactivated`, `DriverDeactivated`, `DriverWentOnline`, `DriverWentOffline`, `DriverAttributesChanged`, `DocumentExpiring`, `DocumentExpired`, `DriverQualityFlagged`, `ServiceTypesChanged` | location, dispatch, identity (deactivation), notification, trust-safety, lake |
| `pricing.surge.updated.v1` | pricing | `city:tier` | `SurgeUpdated` | pricing quoting pods, driver-bff surge map cache, lake |
| `pricing.promo.lifecycle.v1` | pricing | `campaign_id` | `PromoRedeemed`, `PromoReleased` | finance read models, lake |
| `payment.charge.lifecycle.v1` | payments | `payment_id` | `ChargeAuthorized`, `ChargeCaptured`, `ChargeFailed{stage}`, `ChargeVoided`, `Refunded`, `Chargeback*`, `SettlementPaid` | ledger, trip (payment status, action deadline), notification |
| `payment.account.status.v1` | payments | `user_id` | `RiderOutstandingChanged`, `DriverDebtStatusChanged` | trip (blocking balance), pricing (carried fees on quotes), driver-supply (online and cash eligibility) |
| `maps.trace.matched.v1` | maps | `trip_id` | `TraceMatched` (segment speeds, no user IDs) | traffic-builder, lake |
| `identity.account.lifecycle.v1` | identity | `user_id` | `AccountCreated`, `AccountDeletionRequested`, `AccountDeleted`, `AccountLocked`, `ConsentChanged` | driver-supply, trip, payments, maps, notification, trust-safety, lake |
| `identity.session.revoked.v1` | identity | `user_id` | `SessionRevoked` | device-gateway, push-router |
| `payment.payout.lifecycle.v1` | payments | `payout_id` (`BankAccountChanged`: the owner) | `PayoutRequested`, `PayoutSettled`, `PayoutFailed`, `PayoutReturned`, `BankAccountChanged`, `RefundSent` (ADR-0021 D8, payments TSD §5.14) | ledger, notification |
| `payment.settlement.v1` | payments | `rail` or bank account | `SettlementBatchReconciled`, `BankLineReconciled` (ADR-0021 D7) | ledger |
| `ledger.journal.posted.v1` | ledger | `account_id` | `JournalPosted` | lake, finance read models |
| `safety.case.lifecycle.v1` | trust-safety | `case_id` | `SosRaised`, `CaseOpened`, `CaseResolved`, `RideCheckEscalated`, `RiskFlagged{action}` | notification, driver-supply (suspend), payments (payout hold), pricing (promo block), lake |
| `safety.sos.fallback.v1` | rider-bff, driver-bff | `trip_id` | `SosRaised` (written only when trust-safety is unreachable) | notification (pages on-call, texts emergency contacts), trust-safety (imports as cases on recovery) |
| `safety.ridecheck.trips.v1` | trust-safety (internal) | `driver_id` | `RideTripStarted`, `RideTripEnded` (trip events re-keyed by driver, co-partitioned with pings) | trust-safety ride check only |
| `ops.audit.v1` | ops-bff | `staff_id` | `AuditRecorded` (before and after every staff write) | audit sink (S3 Object Lock, Iceberg) |
| `notify.delivery.v1` | notification | `user_id` | `NotificationDelivered`, `NotificationFailed` | lake |

The full schemas, field lists and compatibility rules belong to the TSDs and live in `api/proto/`.

Built as of 2026-12-15: every topic in `internal/rpcpolicy.EventProducers` (pings, device outbound and acks, dispatch,
trip, supply, identity, pricing, maps, payment charge and account status, ledger, ops audit, params). Not built:
`payment.payout.lifecycle.v1`, the `safety.*` topics and `notify.delivery.v1` (no payouts, trust-safety or
notification service yet).
