# TSD — Dispatch (`dispatch`)

| | |
|---|---|
| Status | Built, runs locally; what is missing is in §11 |
| FSD | [Dispatch](../03-fsd/03-dispatch.md) |
| ADRs | 0002, 0003, 0004, 0009 |
| Store | Aurora `trip` cluster, schema `dispatch`; `valkey-geo` (driver state CAS via `internal/driverstate`) |

## 1. Responsibilities
**Does:** owns jobs while searching, candidate selection, scoring, offers and their timers, decision logs.
**Does not:** own assignments (trip), positions (location) or ETAs (maps).

## 2. Runtime structure

```mermaid
flowchart LR
  K1[("dispatch.job.requested.v1<br/>64 partitions")] --> C["Job consumer<br/>owns partitions = regions"]
  C --> RA1["Region actor R1"]
  C --> RA2["Region actor R2"]
  RA1 & RA2 --> M["Matcher<br/>location.Nearby + maps.Matrix + score"]
  RA1 & RA2 --> OM["Offer manager<br/>CAS lock, offer row, timers"]
  API["gRPC AcceptOffer / DeclineOffer<br/>any pod"] --> DB[("dispatch schema")]
  OM --> DB
  K2[("device.delivery.acked.v1<br/>trip lifecycle, driver status")] --> RA1 & RA2
```

- **One actor (goroutine + mailbox) per owned region.** It processes job events, timer firings and acks sequentially,
  so region state needs no in-process locks. Cross-pod safety comes from the database (§5).
- A pod owns the regions of the partitions Kafka gives it. A revoked region's actor stops before the partition is released; the
  new owner loads the jobs that are `SEARCHING` and those with an open offer.
- An actor keeps its jobs priority first, then oldest first (DSP-BR-07), and sleeps until the next due time (at most 1 s).
  There are no timers in memory to move: every due time is in the database.
- **The region's mailbox is its partition.** An offer closed or delivered on another pod is told to the owner as
  `OfferClosed` or `OfferDelivered` in `dispatch.job.requested.v1`, in the region's partition, so it stays in order with
  trip's job events.

## 3. API (`rh.dispatch.v1.DispatchService`, gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `AcceptOffer(offer_id, driver_id, request_id)` | driver-bff | Any pod; DB-validated (§5.3) |
| `DeclineOffer(offer_id, driver_id, reason)` | driver-bff | Any pod |
| `GetActiveOffer(driver_id)` | driver-bff, device-gateway `Sync()` | The open offer with the time left by the server's clock |
| `ExplainJob(job_id)` | ops-bff | The job, its offers, and every search with its ranked and filtered candidates |

Reasons: `OFFER_EXPIRED`, `OFFER_NOT_OPEN`, `NOT_OFFER_RECIPIENT`, `TRIP_NO_LONGER_SEARCHING`.

## 4. Data model

The tables are in `services/dispatch/migrations`.

| Table | Holds | Rules |
|---|---|---|
| `jobs` | One search per trip: region, round, state (`SEARCHING`, `ASSIGNED`, `NO_DRIVER`, `CANCELLED`), type, pickup and destination, payment, excluded drivers, deadline, and the terms an offer shows | Key `job_id` (= trip). A newer round replaces the row and withdraws an offer still open from the old one; trip keeps the history |
| `offers` | One offer to one driver: state (`OFFERED`, `ACCEPTING`, `ACCEPTED`, `DECLINED`, `EXPIRED`, `WITHDRAWN`), times, pickup ETA, score, parameter version, the lock's version, the message that was sent | **At most one open offer per driver, and one per job**: two partial unique indexes, the guard below the lock in Valkey |
| `decisions` | Every search with its candidates, filters and scores, for `ExplainJob` | – |

Closed jobs, their offers and decisions are deleted after 30 days (hourly job).

## 5. Key algorithms

### 5.1 Job intake
Consume `JobRequested` → write `jobs` → hand to the region's actor → commit the offset.

### 5.2 Matching round (region actor)
1. `location.Nearby(pickup, type, limit=DSP-P-01, max_age=15s, max_radius=DSP-P-03, cash_only)`.
2. Filter: excluded drivers, drivers already offered this job in this round, and mutual blocks (`trust-safety.GetBlocks`,
   deadline 50 ms; if it fails, the rider's last answer up to 1 h old, else unfiltered).
3. `maps.Matrix` from the candidates to the pickup, 50 drivers a call. If maps fails, every ETA is the straight line × 1.3 at
   25 km/h.
4. Drop candidates with an ETA over `DSP-P-02`; score (DSP-BR-02; the idle bonus uses `state_since_ms`); sort.
5. For the best one: `driverstate.CAS(driver, available→offered, ttl=25s)`; on failure the next.
6. One transaction: the `offers` row, `OfferSent`, and `OfferCreated` to the driver's phone: areas of pickup (res 8) and
   destination (res 7), not addresses; expected earnings, distance, time, surge, payment type, countdown, hard cap, server
   time.
7. Write the decision log: the row, and `DecisionLogged` (best effort, not through the outbox).

Candidates are searched again after 3 offers or 20 s (DSP-FR-05), and every 5 s while nobody is eligible.

### 5.3 Accept (any pod)
1. `offers`: `OFFERED` → `ACCEPTING`, only for this driver and not later than `expires_at` plus the grace `DSP-P-07`. No
   row: `OFFER_EXPIRED` or `OFFER_NOT_OPEN`.
2. `driver-supply.GetOnlineStatus` for the car (150 ms; if it fails, trip records the assignment without it), then
   `trip.AssignDriver`.
3. Success: offer `ACCEPTED`, job `ASSIGNED`, `OfferAccepted`. Refused: offer `WITHDRAWN`, lock released, `OfferWithdrawn` to
   the phone.

`ACCEPTING` keeps the actor's expiry, and a cancellation, from closing the offer while the assignment is under way: trip
decides. After a crash between the steps the actor asks `trip.GetTrip` about offers that stay `ACCEPTING` for more than 10
s.

### 5.4 Countdown, expiry, deadline
- `DeliveryAcked` sets `delivered_at` once and `expires_at` = the earlier of delivery + `DSP-P-05` and the hard cap
  `DSP-P-06`. An offer that nobody acknowledges ends at the hard cap.
- Expiry: `OFFERED` → `EXPIRED`, lock released, `OfferExpired`, `OfferWithdrawn` to the phone, next candidate.
- Missed offers in a row are counted in Valkey (`dsp:to:{driver}`); at `DSP-P-08` dispatch calls `driver-supply.SetOffline`.
- Deadline (`TRP-P-06`): job `NO_DRIVER`, `NoDriverFound`.
- The driver lock ends by itself after 25 s (`offer_until`), so a dispatcher that died never keeps a driver.

### 5.5 What changes a job from outside
| Event | Action |
|---|---|
| `JobCancelled` | Withdraw an `OFFERED` offer, release the lock, tell the driver; job `CANCELLED` |
| `DriverWentOffline`, `DriverSuspended`, `DriverDeactivated` | Withdraw that driver's open offer |
| `JobRequested` with a higher round (a driver cancelled) | The job starts again, with priority and with that driver excluded |

All events, readers and calls: [system map](../02-hla/system-map.md).

## 6. Failure modes
| Failure | Behaviour |
|---|---|
| Pod crash | Partitions rebalance; new owner rebuilds from `jobs`/`offers`; CAS locks expire by TTL |
| location unavailable | Retry with backoff inside the job deadline; no offers sent meanwhile |
| maps unavailable | Haversine fallback (ADR-0002 D6) |
| Valkey CAS errors | Treat as "driver unavailable", try next |
| Trip `AssignDriver` unavailable | Offer stays `ACCEPTING`; driver app shows "Confirming…"; repaired per §5.3 |
| Kafka rebalance | Jobs in moved partitions pause < 10 s |

## 7. SLOs and capacity
- Commit → first offer sent p99 < 2 s (location p99 10 ms + matrix p99 50 ms + DB writes; budget dominated by outbox/Kafka
  hops).
- AcceptOffer p99 < 150 ms.
- ~50 jobs/s, ~150 offers/s at peak; 3–6 pods; partitions (64) cap parallelism far above need.

## 8. Parameters owned
`DSP-P-01..10` and the score weights: the set `dispatch` in `internal/params`, changed with two people (OPS-BR-01). An offer
records the version it was made with. One value for the whole system today.

## 9. Observability
`rh_dispatch_time_to_first_offer_seconds`, `rh_dispatch_offers_total{outcome}`, `rh_dispatch_candidates_count`,
`rh_dispatch_matrix_fallback_total`, `rh_dispatch_blocks_unavailable_total`, `rh_dispatch_auto_offline_total`,
`rh_dispatch_accepting_stuck_total`, `rh_dispatch_job_changed_under_actor_total`. One search can be read with `ExplainJob`.

## 10. Testing
Built: accept against expiry at the boundary, accept on one pod while another owns the region, cancel during `ACCEPTING`,
takeover of a region, no second offer for a job or a driver (integration tests with real PostgreSQL, Valkey and Kafka). To
do: the simulator of spike S-04 as a regression day, killing owner pods under load.

## 11. Built and not built
Built: everything above. `dispatch serve | migrate`, gRPC `:9600`, admin `:9601`, `make run-dispatch`.
`DISPATCH_SEARCH_TIMEOUT` shortens the search in tests. Measured locally: booking to offer sent about 10 ms, accept with
trip about 4 ms; the SLOs of §7 are not measured under load.

| Not built | Needs |
|---|---|
| Zone rules and the airport queue (DSP-FR-02, DSP-FR-07) | Zones in maps; a concession [REG-14] |
| Moving a region to another partition while running | More than one city |
| The `SYNTHETIC` type for monitoring, per-region queue depth | AWS phase |
| Batched matching (v2) | Results of S-04 |

## 12. Open questions
1. Region granularity per city (res-5 groups) — tune with S-04.
2. Batched matching (v2) needs a time-windowed actor mode; design after S-04 results.
