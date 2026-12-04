# S-04 — Dispatch Simulator and Dispatch v1 Validation

| | |
|---|---|
| Status | Planned |
| Gates | [ADR-0009](../adr/0009-dispatch-v1.md) (geo-partitioned owners, sequential offers, layered locking); also the [ADR-0005](../adr/0005-internal-rpc-grpc-buf-mesh.md) load-balancing scale-out test and the [ADR-0007](../adr/0007-transactional-storage-aurora-postgres.md) failover and constraint drills |
| Also sets | `DSP-P-01`, `DSP-P-04` (score weights), region granularity (dispatch TSD open question 1); evidence for or against batched matching v2 (open question 2) |
| Team | 2 backend, 1 data, platform lead part-time · 6 weeks (weeks 5–10); see the staffing note in the [index](README.md) |
| Depends on | S-03 motion model and Valkey set-up; S-02 Valhalla pool (haversine until it is ready); S-01 wake-up miss rates (as an input to driver behaviour) |

## 1. Questions
1. Does dispatch v1 send the first offer within 2 s (p99) at Year 3 peak and at 2× headroom?
2. Can anything we can break — pods, Valkey shards, Kafka rebalances, the Aurora writer — produce a double
   assignment? (Target: never.)
3. What fulfilment rate and pickup ETAs does v1 achieve at the capacity model's supply ratio, in the scenarios that
   stress KL most?
4. What should `DSP-P-01` (candidates) and `DSP-P-04` (score weights) be, and how big should dispatch regions be?
5. How much would batched matching (v2) improve pickup ETA and fulfilment in dense areas — enough to build in Year 1?
6. Does gRPC client-side load balancing spread load onto new pods quickly when services scale out (ADR-0005)?
7. Does an Aurora writer failover during matching cause only retryable errors, and do the database constraints stop
   a double assignment even when the Valkey layer is bypassed (ADR-0007)?

## 2. What gets built
- **Fleet simulator** (`/tools/fleetsim`, extended from S-03), which becomes the test strategy's KL fleet simulator:
  - *Drivers:* sign in, go online, move on the road graph, receive offers through the S-01 device protocol (or a
    shortcut for large runs that reads `device.outbound.v1` directly), accept with a probability that falls with
    pickup ETA and rises with fare, respond after a delay drawn from a distribution, miss a share of offers (from
    S-01's wake-up and connectivity results), cancel after accepting at a configured rate, go offline at shift ends.
  - *Riders:* demand per H3 res-8 cell and minute from a demand model; quote → book conversion; cancel while
    searching when waiting exceeds their patience (median 3 min); cancel after assignment if the ETA grows.
  - *Demand model:* built from public data — population density (DOSM), OSM points of interest, MRT/LRT ridership by
    station, time-of-day curves — scaled to the capacity model's launch, Year 1 and Year 3 volumes. With no real data
    before launch, every result is reported with a sensitivity range (demand ±30%, acceptance ±15 points).
- **Service prototypes on EKS with Istio ambient:** dispatch (region actors, offers, timers, `AcceptOffer` with
  `ACCEPTING`, per dispatch TSD §5), a minimal trip service (state machine, `AssignDriver`, the unique constraint for
  one active assignment per driver), location from S-03, maps over the S-02 Valhalla pool, a pricing stub, Kafka
  and an Aurora `trip` cluster.
- **v2 offline evaluator:** replays the same recorded requests and driver positions through a batched matcher
  (2–5 s windows, minimum-cost assignment on pickup ETA) to compare outcomes with v1 without building v2.

## 3. Scenarios

| Scenario | Shape |
|---|---|
| Normal weekday | Launch, Year 1 and Year 3 demand curves in real time over the morning and evening peaks (3 h each); off-peak hours skipped, not compressed, because offer timers, patience and TTLs only mean something at real speed |
| Friday rain in KL | Demand ×2 for 2 h, road speeds −30%, 10% of drivers go offline |
| Bukit Jalil concert end | 20,000 requests from 5 res-8 cells within 30 minutes |
| KLIA arrivals wave | Airport queue (DSP-FR-07) with 600 requests in 20 minutes |
| Iftar | Demand falls by 70% for 45 minutes, then spikes; drivers return slowly |
| 2× headroom | Year 3 peak doubled for 1 h |

## 4. Experiments

| # | Experiment | How |
|---|---|---|
| E1 | Latency | Time from `TripRequested` to first `OfferSent` and to assignment, per scenario |
| E2 | Chaos | During 2× headroom: kill a dispatch owner pod every 30 s; Valkey shard failover every 10 min; Kafka partition reassignment; trip pod kills during `AssignDriver` |
| E3 | Constraint drill | Disable the Valkey CAS layer (L1) and fire concurrent `AssignDriver` calls for the same driver from many pods; then Aurora writer failover in the middle of a run |
| E4 | Parameter sweeps | `DSP-P-01` ∈ {12, 20, 30}; idle-bonus weight and cap; heading penalty on/off; region size (res-5 groups of 1, 3, 7 cells) |
| E5 | v1 vs v2 | Same recorded runs through the offline batched evaluator, dense scenarios only |
| E6 | Scale-out (ADR-0005) | Scale trip and location 3 → 12 pods under Year 3 peak load; per-pod RPS every 30 s for 10 min. Then a rolling deploy of each under load. Dispatch is excluded: its load follows region ownership, not RPC balancing (E7 covers it) |
| E7 | Region repartition | Change the region → partition map under load with the drain procedure (dispatch TSD §2) |

Every run checks invariants with the production monitors (observability §4), not only the simulator's own counts.

## 5. Pass / fail

| # | Criterion | Pass | Source |
|---|---|---|---|
| 1 | Time to first offer | p99 < 2 s at Year 3 peak and at 2× | ADR-0009, NFR §2 |
| 2 | Double assignments | **0** across all chaos and constraint runs (E2, E3) | ADR-0009, NFR §3 inv. 1 |
| 3 | Fulfilment at the capacity-model supply ratio | ≥ 85% in normal weekday Year 3 peak (business scope) | ADR-0009 |
| 4 | Pickup ETA | Distribution recorded per scenario as the baseline for v2 and for launch targets | ADR-0009 |
| 5 | Offers per completed trip | Within the capacity model's 1.5–3 | Capacity A8 |
| 6 | Scale-out | Per-pod RPS within ±15% of the mean 6 min after scaling 3 → 12; rolling deploy with zero failed RPCs beyond the retry budget; a plaintext pod-to-pod call is blocked | ADR-0005 validation |
| 7 | Aurora failover | Booking and assignment errors retryable only, for < 60 s; each retried request succeeds exactly once | ADR-0007, F11 |
| 8 | Constraint drill | With L1 disabled the database still rejects every second assignment | ADR-0007, ADR-0009 L2 |
| 9 | Repartition | No job lost or offered twice during a region map change | Dispatch TSD §2 |

## 6. Decision rules
- **All pass** → ADR-0009, the ADR-0005 gate and the ADR-0007 drills `Accepted`; `DSP-P-01`, `DSP-P-04` and region
  sizes written into the dispatch FSD and TSD from E4.
- **2 fails** → stop: a double assignment is a design bug; fix and re-run E2–E3 in full before anything else.
- **1 fails** → profile; usual suspects are the matrix call (S-02 levers) and region actor queues (smaller regions).
- **3 fails** → check whether supply or matching is the cause: if the v2 evaluator closes the gap, plan v2 for
  Year 1; if not, it is a supply problem for the business plan, not a dispatch design problem.
- **E5 shows ≥ 10% better median pickup ETA in dense areas** → batched matching v2 enters the Year 1 roadmap.

## 7. Outputs
- `s04-results.md`; `/tools/fleetsim` and its scenarios as the regression and game-day tool (test strategy §4,
  dispatch TSD §10).
- Initial dispatch parameters per city; region map for the Klang Valley.
- A decision log sample in the lake format, to start fairness analysis (idle-time distribution by region).

## 8. Risks
- The demand and behaviour models are assumptions until launch; results are relative (v1 vs v2, parameter A vs B)
  more than absolute. Recalibrate the simulator from production data in the first month.
