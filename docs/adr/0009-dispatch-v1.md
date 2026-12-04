# ADR-0009: Dispatch v1 — geo-partitioned owners, ETA-ranked sequential offers, layered locking

| | |
|---|---|
| Status | **Proposed** — algorithm parameters tuned by spike S-04 (dispatch simulator) |
| Date | 2026-12-02 |
| Deciders | Principal Architect, Dispatch lead, Product |
| Related | ADR-0001 (offer delivery), ADR-0002 (ETA matrix), ADR-0003, ADR-0004 (state CAS), ADR-0007, NFR §2–3, REG-12, REG-14 |

## Context and problem statement

Dispatch decides which driver gets which job. It must:
- Send the first offer within p99 2 s of booking (NFR §2).
- **Never** let a driver hold two active assignments, nor a trip get two drivers (NFR §3 invariant 1).
- Be fair enough that drivers trust it, and efficient enough to minimise pickup ETA.
- Be vertical-agnostic: a *job* (glossary), so deliveries can reuse it.
- Handle ~50 bookings/s peak (capacity §3.3) — modest load, but bursty around events and rain.

## Decision drivers
1. Correctness under concurrency, crashes and rebalances.
2. Pickup ETA and fulfilment rate.
3. Simplicity of v1; clean path to batched matching.
4. Explainability for driver disputes and REG-12 (no protected attributes).

## Considered options

| Area | Options | Chosen |
|---|---|---|
| Ownership | (a) any pod handles any request with global locks; (b) **geo-partitioned single owner per dispatch region** | (b) |
| Owner assignment | etcd/K8s Lease per region; Postgres lease table with fencing; **Kafka consumer-group partitions** | Kafka partitions |
| Algorithm v1 | nearest by distance; **ETA-ranked greedy, sequential offers**; broadcast to many drivers; batched global assignment | ETA-ranked sequential |
| Algorithm v2 | **batched matching in short windows (min-cost assignment)** | Planned, gated by S-04 |

Broadcast ("first to accept wins") was rejected: drivers race, acceptance quality drops, and it harms fairness.

## Decision

### 1. Partitioning and ownership
- **Dispatch region** = a set of H3 res-5 cells (~250 km² each), grouped per city into regions, defined in versioned config.
- Trip service publishes `dispatch.job.requested.v1` to Kafka with an **explicit partition = region's partition**.
- Dispatch pods form a **consumer group** (cooperative-sticky assignor). Owning a Kafka partition = owning those regions.
  Kafka gives single ownership, failover and rebalancing for free; ~10–30 ms added latency is within budget.
- On gaining a partition, a pod rebuilds its open-job queue from dispatch's own `jobs` and `offers` tables
  (`jobs in SEARCHING for regions X`), which are written as jobs arrive ([dispatch TSD](../04-tsd/dispatch.md) §5.1).
- Candidate search is **not** partition-bound: a pickup near a region edge searches neighbouring cells freely via
  Valkey; conflicts are handled by the locking layers below.

### 2. Layered locking (why double assignment cannot happen)

| Layer | Mechanism | Purpose |
|---|---|---|
| L1 — fast | Valkey CAS `available → offered` on `drv:{id}` with TTL = hard cap + grace + margin, 25 s (ADR-0004, DSP-BR-03) | Stop concurrent offers to the same driver |
| L2 — authoritative | Trip service `AssignDriver` transaction: `UPDATE trips … WHERE id=$1 AND state='SEARCHING' AND version=$v` **and** `INSERT INTO driver_active_assignment(driver_id PRIMARY KEY, trip_id)` | One driver per trip and one active trip per driver, guaranteed by Postgres even if L1 fails or two owners briefly overlap during a rebalance |
| L3 — device | Offer carries `offer_id` + server expiry; device acks; accept after expiry is rejected | Stale or duplicate accepts are harmless |

Dispatch owns **offers**; Trip owns **assignments**. Dispatch never writes Trip tables (ADR-0007 rule).

### 3. Algorithm v1 (per job)
1. **Candidates:** k-ring search around pickup (ADR-0004), expanding k until ≥ 20 valid candidates or a per-city radius cap.
   Filters: tier, `available`, ping age < 15 s, not blocked for this rider (mutual blocks), zone rules (e.g. airport queue, REG-14).
2. **Shortlist** top 20 by haversine, then one Valhalla `sources_to_targets` 20×1 call (ADR-0002) for pickup ETA.
3. **Score** = `pickup_eta_s + w_heading·heading_penalty − w_idle·min(idle_time_s, cap)`
   — prefers close drivers, avoids U-turn-heavy pickups, nudges long-idle drivers (fairness). Weights per city, tuned in S-04.
   **No rider or driver demographic features** (REG-12). Every decision logs candidates + scores for explainability.
4. **Offer** to best driver (L1 lock): 15 s countdown from delivery, hard cap 20 s from creation (DSP-BR-03). The offer row and its outbox event commit together, and the
   offer reaches the phone via `device.outbound.v1` and the push router (ADR-0001). On decline/timeout/expiry → release lock, next candidate.
   Re-run candidate search every 3 attempts or 20 s (supply moves).
5. **Give up** after 3 min (configurable) → job `NO_DRIVER_FOUND`; rider prompted to retry; demand signal recorded for surge.
6. Decline/timeout rates feed driver acceptance metrics (visible to driver; used for incentives, not punishment, at launch).

### 4. Algorithm v2 (planned)
In dense areas and peaks, collect jobs and available drivers in **2–5 s windows per region**, build an N×M ETA matrix,
solve min-cost assignment (Hungarian / min-cost flow), then offer. Gate: S-04 shows ≥ 10% lower mean pickup ETA
or higher fulfilment vs. v1 at peak density without hurting p99 time-to-offer.
v1 and v2 share the job model, candidate search and locking layers — only the decision step changes.

### 5. Failure behaviour
- Owner pod dies → Kafka rebalance (< 10 s) → new owner rebuilds queue; in-flight offers expire via TTL; drivers released.
- Valhalla down → ETA approximated by haversine × city speed factor (NFR §1).
- Connection plane can't reach driver → FCM/APNs wake-up (ADR-0001); offer timer unchanged.

## Consequences
**Positive** — correctness rests on Postgres constraints, not on perfect lock behaviour; scales by adding partitions;
v2 is a contained change.
**Negative / risks** — Kafka rebalance pauses briefly delay jobs in moved partitions (cooperative-sticky minimises);
sequential offers make time-to-assign sensitive to decline rates (monitored; v2 and offer-timeout tuning mitigate).

## Validation — spike S-04 (dispatch simulator)
Replay synthetic Klang Valley demand/supply (rush hour, rain, event at Bukit Jalil) against v1 and v2:
| Metric | Pass for v1 |
|---|---|
| Time from booking to first offer | p99 < 2 s |
| Double assignments under chaos (pod kills, Valkey failover, rebalances) | **0** |
| Fulfilment rate at simulated peak | ≥ 85% (business-scope target) |
| Pickup ETA distribution | Baseline recorded for v2 comparison |
