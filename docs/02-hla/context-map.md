# Context map

Which part of the business each service owns, and the rules for how they may talk. Which calls and events exist today
is in the [system map](system-map.md), drawn from the source.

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
    NOT["Notification (not built)"]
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
  PAY -- "sync: fare review, cancel voucher" --> PRC
  PAY -- "sync: balances, posted journals" --> LED
  PAY -- "sync: legal name" --> DS
  DSP -- "sync: GetBlocks" --> TS
  DS & PAY -- "sync: CheckRisk" --> TS
  DS -- "sync: ConfirmDevice" --> ID
  TS -- "sync: GetTrip, GetLiveRoute" --> TRP
  TS -- "sync: GetTrace (evidence)" --> LOC
  TRP -. "event: job requested" .-> DSP
  TRP -. "events: trip lifecycle" .-> LOC & LED & PAY & TS & PRC & DS
  DSP -. "events: offer lifecycle" .-> TRP & PRC
  DS -. "events: driver status" .-> DSP & LOC
  PAY -. "events: charge, refund, payout" .-> LED
  PAY -. "events: refund" .-> PRC
  PAY -. "events: what is owed" .-> TRP & PRC & DS
  LED -. "event: journal posted" .-> PAY
  TS -. "event: risk flag" .-> DS & PAY & PRC
  ID -. "event: account created" .-> DS & TS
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
   via JWKS. The few other callers are off the booking path: driver-supply (`ConfirmDevice`), rider-bff and driver-bff
   (profile, the rider's name for the driver), and later notification (`GetContactPoints`).
4. **External vendors sit behind exactly one context** (see [C4 L1](c4-context.md#external-dependencies)).
5. **Background reads are not request-path calls.** A service may read configuration or repair state from another in the
   background, in any direction, if it keeps working on its last answer or a default when that service is down
   (the registry, the reconciler). Such a read must never sit on a request path.
6. **Trust & Safety is called, and acts through events.** driver-supply and payments call `CheckRisk`, dispatch calls
   `GetBlocks`; trust-safety itself calls only trip (`GetTrip`, `GetLiveRoute`) and location (`GetTrace`, for case
   evidence), and later notification (`ListChat`, `ListCalls`, for case evidence; SAF-BR-13). Every action on another
   context travels as `RiskFlagged`, applied by the owner.

## 2. Data ownership

| Context | Owns (source of truth) | Others get it via |
|---|---|---|
| Identity | Rider/driver accounts, credentials, sessions | JWT claims; `identity.account.*` events |
| Driver Supply | Driver profile, documents, vehicles, eligibility, online/offline intent, service-type rules, vehicle model catalog, held service types | `supply.driver.status.v1` (incl. `ServiceTypesChanged`); gRPC `GetDriver`, `GetServiceTypes` |
| Location | Live position and operational state of drivers; active-trip traces | Valkey reads (dispatch, pricing); gRPC `Nearby`, `GetTrace`; `location.driver.ping.v1` |
| Maps | Zones, pickup points, road graph versions, ETA model | gRPC |
| Pricing | Fare rules, surge multipliers, quotes, promos and refund vouchers, toll tables, service type registry and catalog | gRPC `ClaimQuote`, `FinalizeFare`; `pricing.surge.updated.v1`, `pricing.promo.lifecycle.v1` |
| Dispatch | Jobs in search, offers, match decisions and their explanations | `dispatch.offer.lifecycle.v1` |
| Trip | Trip state, assignment, quote snapshot, final fare, cancellations (ratings: not built) | `trip.trip.lifecycle.v1`; gRPC `GetTrip` |
| Payments | Payment methods (PSP tokens), charges, refunds, payouts, disputes, reconciliation (e-invoices: not built) | `payment.*` events |
| Ledger | Journal and balances | gRPC `GetDriverPosition`, `GetPayables`, `GetEarnings`, statements; `ledger.journal.posted.v1` |
| Trust & Safety | Safety cases, blocks, fraud scores | gRPC `CheckRisk`; `safety.*` events |
| Notification (not built) | Delivery log, templates, preferences | — |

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

## 3. Events

The catalog is drawn from the source: every topic with its producers, its key, its events and what each reader does is in
the [system map](system-map.md#2-events); who may write what is enforced in the producer (`internal/rpcpolicy`). Names
follow ADR-0003: `<domain>.<entity>.<event-or-stream>.v<major>`. Payloads are Protobuf (`api/proto/`); the header
`ce_type` names the message.

Designed and not built: the notification service with its topic `notify.delivery.v1` and its reading of trip, charge,
payout, driver and safety events; identity's `AccountDeletionRequested`, `AccountDeleted` and `ConsentChanged`; trip's
`TripRated` and driver-supply's `DriverQualityFlagged` (ratings); the lake and the traffic builder, which would read
`location.driver.ping.v1`, `maps.trace.matched.v1` and the topics without a reader.
