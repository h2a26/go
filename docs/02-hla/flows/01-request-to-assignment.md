# Flow 1 — Request to assignment

Quote → book → dispatch → offer → accept → assigned.
Refs: ADR-0001, 0002, 0003, 0004, 0006, 0009; NFR §2–3.

```mermaid
sequenceDiagram
  autonumber
  participant RA as Rider app
  participant RB as rider-bff
  participant PRC as pricing
  participant MAPS as maps
  participant LOC as location
  participant VG as valkey-geo
  participant TRP as trip
  participant K as Kafka
  participant PAY as payments
  participant DSP as dispatch
  participant PG as push-router + gateway
  participant DA as Driver app
  participant DB as driver-bff

  RA->>RB: POST /v1/quotes (pickup, dropoff, tiers)
  RB->>PRC: CreateQuotes
  PRC->>MAPS: Route(pickup, dropoff) via Valhalla
  Note over PRC: tiers = the city's offered service types in catalog order (SVC-FR-01, ADR-0020)
  PRC->>LOC: NearbySupply(pickup, tiers)
  PRC->>MAPS: Matrix(nearby drivers to pickup)
  PRC->>VG: read surge for pickup cell
  Note over PRC: fare rules + tolls + surge, then sign quote (Ed25519)
  PRC->>VG: store quotes, TTL 10 min
  PRC-->>RB: quotes
  RB-->>RA: fares, pickup ETA, surge shown

  RA->>RB: POST /v1/trips (quote_id, payment method, Idempotency-Key)
  RB->>TRP: CreateTrip
  TRP->>PRC: ClaimQuote(quote_id, request_id) - verify signature and expiry, reserve promo
  Note over TRP: one transaction - trip SEARCHING + quote snapshot + trip_quotes (single use) + outbox rows
  TRP-->>RB: trip_id, SEARCHING
  RB-->>RA: 201 trip_id
  RA->>PG: open device connection, Subscribe + Sync

  TRP->>K: outbox relay - TripRequested, JobRequested (region partition)
  par Card payment hold
    K->>PAY: TripRequested
    PAY->>PAY: start authorise workflow (pre-auth hold)
  and Dispatch
    K->>DSP: JobRequested (owner pod of the region)
    DSP->>LOC: Nearby(pickup, tier) k-ring search, drivers whose tier_mask has the tier's bit
    DSP->>MAPS: Matrix 20 x 1 pickup ETAs
    Note over DSP: score = ETA + heading penalty - idle bonus
    DSP->>VG: CAS driver available to offered (TTL 25 s)
    Note over DSP: one transaction - offer row + outbox OfferCreated
    DSP->>K: OfferCreated to device.outbound, OfferSent event
    K->>PG: device.outbound
    PG->>DA: offer frame (15 s from delivery, hard cap 20 s from creation)
    DA->>PG: Ack(msg_id)
  end

  alt Driver accepts
    DA->>DB: POST /v1/offers/{id}/accept (Idempotency-Key)
    DB->>DSP: AcceptOffer
    DSP->>TRP: AssignDriver(trip_id, driver_id, offer_id, version)
    Note over TRP: one transaction - trip to DRIVER_ASSIGNED if still SEARCHING, insert driver_active_assignment (PK driver_id), outbox DriverAssigned + device messages
    TRP-->>DSP: assigned
    DSP-->>DB: accepted
    DB-->>DA: trip details, navigate to pickup
    TRP->>K: DriverAssigned, TripUpdated to device.outbound
    K->>LOC: DriverAssigned - CAS offered to en_route_pickup, start tracking fan-out
    K->>PG: TripUpdated
    PG->>RA: driver, vehicle, pickup ETA
  else Decline, timeout or expiry
    DSP->>VG: CAS offered to available
    DSP->>DSP: next candidate, new search every 3 attempts or 20 s
  else AssignDriver rejected (trip cancelled or driver already assigned)
    DSP->>VG: release driver
    DSP->>K: OfferWithdrawn to device.outbound
  end
```

## Latency budget (booking path)

| Segment | Target | NFR |
|---|---|---|
| Quote end to end (steps 1–9) | p50 120 ms, p99 300 ms | §2 |
| Create trip (steps 10–14) | p50 80 ms, p99 250 ms | §2 |
| Commit → first offer sent (outbox → Kafka → dispatch → candidates → matrix → CAS → offer) | p50 500 ms, p99 2 s | §2 |
| Offer sent → shown on driver app | p50 300 ms, p99 1.5 s | §2 |

## Invariants exercised
- **One driver per trip, one active trip per driver** — enforced in `AssignDriver` by the conditional update and the
  `driver_active_assignment` primary key, regardless of Valkey state (NFR §3 invariant 1, ADR-0009 L2).
- **Booking is idempotent** — same `Idempotency-Key` returns the same `trip_id` (ADR-0006).
- **Fare reproducible** — trip stores the signed quote snapshot including tile and speed-tile versions (ADR-0002 D3).

## Notes
- Card pre-authorisation runs **in parallel** with dispatch so it never delays the first offer. If it fails before
  pickup, the rider is asked to switch method (e.g. cash); rules belong in the payments FSD.
- The rider holds a device connection from booking until the trip ends, for assignment and tracking updates.

## As built (2026-12-15)
`make e2e` runs this flow through the BFFs on the local stack: "rider signs up and sees the car" (`GET /service-types`
for the pickup), "rider books, replays and reuses the key", "driver accepts the offer from the stream", "the booking is
one trace". Service types: a driver is a candidate for a tier only if its bit is in `tier_mask`, the bits come from
pricing's service type registry, and a tier the registry does not know matches no driver (ADR-0020 revision 2).
Stand-ins: the card pre-authorisation runs against the local PSP (`devpsp`).
