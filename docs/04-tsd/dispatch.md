# TSD — Dispatch (`dispatch`)

| | |
|---|---|
| Status | Draft — built locally (§11) |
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
- Kafka ownership: a pod owns the regions mapped to its assigned partitions (cooperative-sticky assignor). Region →
  partition map is versioned config; changing it uses a drain procedure (stop new jobs for the region, let offers expire, switch).

## 3. API (`rh.dispatch.v1.DispatchService`, gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `AcceptOffer(offer_id, driver_id, request_id)` | driver-bff | Any pod; DB-validated (§5.3) |
| `DeclineOffer(offer_id, driver_id, reason)` | driver-bff | Any pod |
| `GetActiveOffer(driver_id)` | device-gateway `Sync()` | Returns remaining time from server clock |
| `ExplainJob(job_id)` | ops-bff | Candidates, filters, scores, offers |

Reasons: `OFFER_EXPIRED`, `OFFER_NOT_OPEN`, `NOT_OFFER_RECIPIENT`, `TRIP_NO_LONGER_SEARCHING`.

## 4. Data model

```sql
CREATE TABLE jobs (
  job_id uuid PRIMARY KEY,                -- = trip_id for rides
  job_type text NOT NULL,                 -- RIDE (later DELIVERY)
  region_id int NOT NULL,
  search_round int NOT NULL,
  state text NOT NULL,                    -- SEARCHING | ASSIGNED | NO_DRIVER | CANCELLED
  priority boolean NOT NULL DEFAULT false,
  tier text NOT NULL, city text NOT NULL,
  pickup_lat_e7 int NOT NULL, pickup_lng_e7 int NOT NULL,
  payment_is_cash boolean NOT NULL,
  rider_id uuid NOT NULL,
  excluded_driver_ids uuid[] NOT NULL DEFAULT '{}',
  deadline_at timestamptz NOT NULL,       -- now + TRP-P-06
  attempts int NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL,
  UNIQUE (job_id, search_round)
);
CREATE INDEX jobs_open ON jobs (region_id) WHERE state = 'SEARCHING';

CREATE TABLE offers (
  offer_id uuid PRIMARY KEY,
  job_id uuid NOT NULL, search_round int NOT NULL, driver_id uuid NOT NULL,
  state text NOT NULL,                    -- OFFERED | ACCEPTING | ACCEPTED | DECLINED | EXPIRED | WITHDRAWN
  created_at timestamptz NOT NULL,
  delivered_at timestamptz,
  hard_cap_at timestamptz NOT NULL,       -- created + DSP-P-06
  expires_at timestamptz NOT NULL,        -- min(delivered + DSP-P-05, hard_cap); = hard_cap until delivered
  pickup_eta_s int NOT NULL, score real NOT NULL, params_version int NOT NULL
);
CREATE UNIQUE INDEX one_open_offer_per_driver ON offers (driver_id) WHERE state IN ('OFFERED','ACCEPTING');
CREATE INDEX offers_open_by_job ON offers (job_id) WHERE state IN ('OFFERED','ACCEPTING');
-- plus outbox, processed_events
```

The partial unique index is a second database-level guard against two open offers to one driver. `jobs` and
`offers` are not partitioned: closed rows are moved to the lake and deleted after 30 days, keeping both tables small.

## 5. Key algorithms

### 5.1 Job intake
Consume `JobRequested` → upsert `jobs` on `(job_id, search_round)` → hand to region actor → commit offset.
On partition assignment: load `jobs WHERE state='SEARCHING' AND region_id IN (owned)` and open offers; rebuild timers.

### 5.2 Matching round (region actor)
1. `location.Nearby(pickup, tier, limit=DSP-P-01, max_age=15s, max_radius=DSP-P-03)` — k-ring expansion is inside location.
2. Filter: excluded drivers, mutual blocks (`trust-safety.GetBlocks` per round, deadline 50 ms; on failure the
   per-rider copy from the last successful call, kept up to 1 h), cash rule (DSP-BR-08), zone rules.
3. `maps.Matrix(sources=candidates, targets=[pickup])`, deadline 300 ms; on failure use haversine ÷ city speed factor.
4. Drop candidates with ETA > `DSP-P-02`; score (DSP-BR-02); sort.
5. For the best candidate: `driverstate.CAS(driver, available→offered, expected_ver, ttl=25s)`; on failure try next.
6. Transaction: insert `offers` row, outbox `OfferSent` (`dispatch.offer.lifecycle.v1`) + `OfferCreated` to the driver
   (`device.outbound.v1`, contains `offer_id`, `hard_cap_at`, `countdown_s`, server time).
7. Schedule timer at `expires_at + DSP-P-07` (grace).
8. Emit decision log (`dispatch.decision.logged.v1`, best-effort, not outbox) with candidates, filter reasons, scores.

### 5.3 Accept (any pod)
```sql
BEGIN;
UPDATE offers SET state='ACCEPTING'
 WHERE offer_id=$o AND driver_id=$d AND state='OFFERED'
   AND now() <= expires_at + make_interval(secs => $grace)
RETURNING job_id, search_round;                     -- 0 rows → OFFER_EXPIRED / OFFER_NOT_OPEN
COMMIT;
-- then
trip.AssignDriver(job_id, search_round, offer_id, driver_id, vehicle)
-- success:  offers → ACCEPTED, jobs → ASSIGNED, outbox OfferAccepted       (one tx)
-- failure:  offers → WITHDRAWN, release CAS, outbox OfferWithdrawn to device (one tx)
```
`ACCEPTING` blocks the region actor's expiry timer from closing the offer while the assignment is in flight.
A crash between the two steps is repaired by the actor: offers stuck in `ACCEPTING` > 10 s are resolved by asking
`trip.GetTrip` whether the driver was assigned.

### 5.4 Timers and delivery
- `device.delivery.acked.v1` (from device-gateway) sets `delivered_at` once and recomputes
  `expires_at = min(delivered_at + 15 s, hard_cap_at)`; the actor reschedules the timer.
- Timer fire: `UPDATE offers SET state='EXPIRED' WHERE offer_id=$o AND state='OFFERED'`; if 1 row → release CAS,
  outbox `OfferExpired` + `OfferWithdrawn` to device, next candidate; if 0 rows → already handled, stop.
- Consecutive timeouts per driver tracked in Valkey (`dsp:to:{driver}`); at `DSP-P-08` call `driver-supply.SetOffline`.
- Job deadline: at `deadline_at` → `jobs.state='NO_DRIVER'`, outbox `NoDriverFound`.

### 5.5 Reacting to other contexts
| Event | Action |
|---|---|
| `JobCancelled` / `TripCancelled` | Withdraw open offer (state `WITHDRAWN`, release CAS, notify driver); job `CANCELLED` |
| `DriverWentOffline` / `DriverSuspended` | Withdraw that driver's open offer |
| Re-dispatch `JobRequested{priority}` | New `search_round`; job jumps queue; excluded drivers applied |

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
- Commit → first offer sent p99 < 2 s (location p99 10 ms + matrix p99 50 ms + DB writes; budget dominated by outbox/Kafka hops).
- AcceptOffer p99 < 150 ms.
- ~50 jobs/s, ~150 offers/s at peak; 3–6 pods; partitions (64) cap parallelism far above need.

## 8. Parameters owned
`DSP-P-01..10`, region → partition map (region shapes are `DISPATCH_REGION` zones owned by maps), score weights (four-eyes, OPS-BR-01).

## 9. Observability
`rh_dispatch_time_to_first_offer_seconds`, `rh_dispatch_offers_total{outcome}`, `rh_dispatch_candidates_count`,
`rh_dispatch_matrix_fallback_total`, `rh_dispatch_accepting_stuck_total`, per-region queue depth; decision logs in the lake
for fairness analysis (idle-time distribution by region).

## 10. Testing
- Simulator (spike S-04) reused as a regression suite: replay a KL day; assert zero double offers and SLOs.
- Race tests: accept vs. expiry at the boundary, accept on pod A while pod B owns the region, cancel during `ACCEPTING`.
- Chaos: kill owner pods every 30 s under load.
- Synthetic monitoring ([observability](../05-cross-cutting/observability.md) §8): jobs and drivers in the `SYNTHETIC`
  tier are matched only with each other; a property test asserts no cross-matching with real tiers.

## 11. Implementation status
Built in `services/dispatch` (`dispatch serve | migrate`; gRPC `:9600`, admin `:9601`; `ENV=local` only):
- **API:** `AcceptOffer`, `DeclineOffer`, `GetActiveOffer` (the open offer with `remaining_ms` on the server clock, for
  the app's resync) and `ExplainJob` (job, offers and every search's ranked candidates). Contracts in `rh.dispatch.v1`.
- **Region actors:** one goroutine per owned partition of `dispatch.job.requested.v1`, started and stopped by the
  consumer's partition callbacks; a revoked region's actor stops before the partition is released. Each actor keeps
  its jobs priority-first, then oldest-first (DSP-BR-07), sleeps until the next due offer expiry, retry, repair or
  deadline (at most 1 s), and reloads a job from the database whenever something changes it. A new owner loads
  `SEARCHING` jobs and jobs with an open offer.
- **Matching:** §5.2 without step 2's zone rules. Mutual blocks come from `trust-safety.GetBlocks` each search
  (50 ms deadline, `DISPATCH_SAFETY_ADDR`) and are filtered as `BLOCKED`; when trust-safety does not answer, the
  rider's last answer up to 1 h old is used, otherwise the search goes ahead unfiltered (trust-safety TSD §13.8). Candidates come from `location.Nearby`
  (cash rule passed as `cash_only`); the idle bonus uses `NearbyDriver.state_since_ms`. Pickup ETAs come from
  `maps.Matrix` (`DISPATCH_MAPS_ADDR`; split into 50-driver calls; a driver with no road gets an ETA past every max
  so ranking filters them). Without maps, or when it fails, every ETA is the straight-line fallback (×1.3 at
  25 km/h) and `rh_dispatch_matrix_fallback_total` counts each search.
  Candidates are searched again after 3 offers or 20 s (DSP-FR-05), and every 5 s while nobody is eligible. A driver
  is offered a job at most once per round.
- **Offers:** the `OfferCreated` frame carries the pickup as its res-8 area centre and the destination as its res-7
  area centre, estimated net earnings (`Quote.est_driver_net_minor`), trip distance and duration, surge, payment
  type, `countdown_s`, `hard_cap_at_ms` and server time. Accept, decline, delivery acks and drivers going offline
  work on any pod (§5.3–§5.5); auto-offline after 3 consecutive timeouts calls `driver-supply.SetOffline`.
- **Local:** `make run-dispatch`, `make migrate-dispatch`; `DISPATCH_SEARCH_TIMEOUT` shortens TRP-P-06 for testing.
  Closed jobs, offers and decisions older than 30 days are deleted hourly (`pgdb.Periodic`), since the lake is not built.

Deviations from the sections above:
- **Region mailbox.** An offer closed or delivered on another pod is announced to the region's owner with an internal
  `OfferClosed` / `OfferDelivered` written through the outbox to `dispatch.job.requested.v1`, in the region's
  partition, so the owner sees it in order with trip's job events. There are no in-memory timers to reschedule.
- **`jobs` is keyed by `job_id`**, not `(job_id, search_round)`: a newer round replaces the row and withdraws an offer
  still open from the old round (`NEW_SEARCH_ROUND`). Trip keeps the history.
- **One open offer per job** is a second partial unique index (`one_open_offer_per_job`), so an owner that lost its
  region but has not noticed yet cannot send a second offer for the job.
- **Offer lock lapse.** `state_cas.lua` sets `offer_until` = now + 25 s on `→ offered`, and an `offered` state past
  it counts as `available`, so a dispatcher that died never strands a driver. Every state change records
  `state_at` (Valkey server time), the source of the idle bonus.
- **Columns added** for the offer terms and repair: `jobs.dropoff_*`, `est_earnings_sen`, `trip_distance_m`,
  `trip_duration_s`, `surge_x10`, `requested_at`; `offers.region_id`, `attempt`, `accepting_at`, `closed_at`,
  `reason`, `lock_ver` (the driver's `state_ver` after the lock, for releasing it) and `payload` (the sent
  `OfferCreated`). Decision logs are also stored in a `decisions` table for `ExplainJob`.
- **Cancellation** withdraws only an `OFFERED` offer; an `ACCEPTING` one is left to the accept, which trip refuses.
- **Accept** reads the driver's vehicle from `driver-supply.GetOnlineStatus` (150 ms budget; on failure trip records
  the assignment without it).

Built in hardening round 1 (`docs/06-delivery/hardening.md`): caller allowlists by SPIFFE ID, `AcceptOffer`/`DeclineOffer`
only for the offered driver's own token, and the DSP-P parameters as the `dispatch` set in `internal/params`
(four-eyes; offers record the set's version number in `params_version`).

Not built yet: zone rules and the airport queue, the `SYNTHETIC` tier, batched matching,
per-region queue depth metric, and the device gateway (locally, offers expire at the 20 s hard cap unless something
produces `DeliveryAcked`). The SLOs (§7) are not measured under load; locally, booking to offer sent takes ~10 ms and
`AcceptOffer` with trip's `AssignDriver` ~4 ms.

## 12. Open questions
1. Region granularity per city (res-5 groups) — tune with S-04.
2. Batched matching (v2) needs a time-windowed actor mode; design after S-04 results.
