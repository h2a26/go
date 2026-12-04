# S-02 — Maps: Valhalla Capacity, Map-Matching Accuracy and ETA Baseline

| | |
|---|---|
| Status | Planned |
| Gates | [ADR-0002](../adr/0002-maps-routing-eta-places.md) (self-hosted Valhalla, Google for places) |
| Also measures | [Maps TSD](../04-tsd/maps.md) §5.2 quality gate, §5.4 match confidence, §7 pool sizes; pricing parameters `PRC-P-15`, `PRC-P-17`; [cost model](../05-cross-cutting/cost-model.md) Valhalla and Places lines; arm64 vs x86 node pool |
| Team | 2 backend, 1 data · 5 weeks; 3 contracted test drivers for 5 days |
| Depends on | Nothing (runs from week 1); test-drive kit and per-car calibration ready by week 2 |

## 1. Questions
1. Can we build Malaysia–Singapore–Brunei tiles in CI, reproducibly, in under 2 hours?
2. Latency and vCPU cost of `/sources_to_targets` (1×50), `/route` and `/trace_attributes` — does Year 3 fit in the
   32–64 vCPU budget? Is the arm64 build as fast as x86?
3. How accurate is map-matched distance against the odometer, including tunnels and stacked roads?
4. **Calibration:** at what match confidence does the billed distance become unreliable? This sets `PRC-P-17`.
5. Are toll crossings detected correctly from matched routes (PRC-BR-09 depends on it)?
6. What is the stage-0 ETA error in the Klang Valley at peak and off-peak? This is the baseline the ETA roadmap is
   measured against; it sets the per-hour multipliers and calibrates the ETA confidence that `PRC-P-15` is compared with.
7. Is motorcycle costing usable if bike-taxi is allowed (REG-07)?
8. Places: how good are Autocomplete results for typical KL searches in Malay, English and Chinese, and what does a
   search cost in practice?

## 2. What gets built
- **Tile pipeline**: CI job (Geofabrik extract → `valhalla_build_tiles` with admin and timezone data → versioned S3
  artifact) and container images for arm64 and x86 (maps TSD §5.2).
- **Benchmark harness** (`/tools/routebench`): replays request mixes at a target rate against a Valhalla pool and
  records latency and CPU; request sets are generated from realistic KL origin-destination pairs (OSM POIs,
  LRT/MRT stations, malls, condominiums).
- **Golden routes**: ~500 KL routes with expected distance bands, including SMART Tunnel, DUKE, AKLEH, Federal
  Highway, NKVE and LDP toll plazas — they become the tile-build quality gate.
- **Test-drive kit**: Android phones running a simple GNSS logger (1 Hz with accuracy; the S-01 test app is not ready
  until week 3), a dual-frequency GNSS logger as a position reference, an OBD-II dongle, and a simple trip log
  (start, end, tolls paid from the Touch 'n Go statement).
- **Distance ground truth**: the OBD-II odometer PID where the car supports it; otherwise vehicle speed (PID 0x0D)
  integrated over time, calibrated per car on a known-distance highway stretch (kilometre markers) at the start of
  each day. The ground-truth error must be below 1% for criterion 5 to mean anything; cars that cannot reach that
  are used for ETA timing only.
- **Accuracy suite** (`/tools/matchbench`): runs `MatchTrace` logic on recorded drives and on degraded copies.

## 3. Method

### 3.1 Capacity (weeks 1–3)

| Test | Set-up | Measure |
|---|---|---|
| Matrix | 1×50 KL candidates at rising rates on one pod, c7g vs c7i of the same size | p50/p99 per call; calls/s per vCPU at p99 < 50 ms |
| Route | Quote-path routes with `depart_at` | p99; calls/s per vCPU |
| Trace | 20-min traces at 1 point / 2 s on the matching pool | p99; traces/s per vCPU |
| Mixed Year 3 at 2× | 1,200 matrix/s + 1,100 route/s on the routing pool; 100 trace/s on the matching pool (2× the Year 3 peak trip-completion rate, including the re-match of traces with gaps) | Total vCPU per pool; p99 under the mix |
| Cold start | Pod start with tiles from S3 | Time to ready (affects autoscaling) |

### 3.2 Accuracy drives (weeks 2–3)
- 50+ drives, 3 drivers × 5 days, morning peak, midday and evening peak, in rain when possible.
- Coverage: KL CBD grid, SMART Tunnel, elevated highways over surface roads (DUKE over Jalan Tun Razak, Federal
  Highway corridor), toll roads, Putrajaya/Cyberjaya, Subang, KLIA run.
- Each drive gives: GNSS trace, ground-truth distance, start/end times, tolls actually paid.
- Safety: a second person in each car runs the devices and the log; the driver never touches a phone while driving.
  Drives follow normal traffic rules; no route is driven faster or differently to suit the test.

### 3.3 Confidence calibration (week 4)
- Degrade each recorded trace in controlled ways: drop 10–70% of points, add 10–80 m noise, remove tunnel segments,
  insert a 2 km gap, simulate a spoofed straight-line jump.
- For every original and degraded trace: matched distance, `confidence` (maps TSD §5.4), and error against the
  odometer.
- Choose `PRC-P-17` as the lowest confidence where 95% of traces above it are within 3% of the odometer distance.
  Record how often real drives fall below it (that share pays the upfront fare).

### 3.4 ETA baseline (weeks 3–5)
- ~500 sampled KL routes at peak and off-peak. Ground truth: the test drives plus, if the Google ToS review
  (ADR-0002) allows reference use, a reference routing API's traffic-aware durations for the same trips.
- Metrics: median and p90 absolute percentage error, by hour band and road class; bias (Valhalla's default speeds
  are usually optimistic at KL peak).
- Fit the stage-0 per-city, per-hour multipliers (maps TSD §5.3).
- Derive the stage-0 ETA confidence per city and hour band as the observed share of trips whose actual duration is
  within ±20% of the estimate, and check it is calibrated (a band reported at 80% is within ±20% about 80% of the time
  on held-out drives). `PRC-P-15` is then applied to that confidence: bands below the threshold show a fare range
  instead of a single figure.

### 3.5 Places (week 4)
- 300 common searches (malls, condos, hospitals, LRT/MRT stations, offices, kampung names) in three languages;
  top-1 and top-3 correctness judged by two people.
- Count billable calls per search session in the prototype adapter; compare with the cost model assumption
  (0.7 sessions per trip, about $5 per 1,000).
- List the places that need pickup points or local aliases.

## 4. Pass / fail

| # | Criterion | Pass | Source |
|---|---|---|---|
| 1 | Tile build | < 2 h in CI, byte-identical rebuild from the same inputs, versioned artifact | ADR-0002 |
| 2 | Matrix 1×50 | p99 < 50 ms per call on one pod; 1,200 calls/s within the 32–64 vCPU routing budget | ADR-0002, cost model |
| 3 | Route | p99 < 40 ms | ADR-0002 |
| 4 | Trace (20 min) | p99 < 300 ms; fare finalisation p99 < 5 s end to end (NFR §2) | ADR-0002, NFR §2 |
| 5 | Matched distance vs odometer | Median error < 2%, p95 < 5% | ADR-0002 |
| 6 | Toll detection | ≥ 99% of paid tolls detected; no toll charged that was not crossed | PRC-BR-09 |
| 7 | Confidence | Calibration curve produced; `PRC-P-17` chosen by §3.3 rule; ≤ 5% of normal drives fall below it | Pricing FSD |
| 8 | ETA baseline | Stage-0 error recorded by hour band; multipliers fitted; confidence calibrated on held-out drives; bands below `PRC-P-15` identified | ADR-0002, pricing FSD |
| 9 | Motorcycle costing | Routes avoid roads closed to motorcycles where configured | ADR-0002 |
| 10 | Places | Top-3 correct ≥ 90% on the search set; cost per session within the cost model's estimate | ADR-0002, cost model |

## 5. Decision rules
- **All pass** → ADR-0002 `Accepted`; maps TSD §7 pool sizes, node architecture and the quality-gate set updated;
  `PRC-P-17` set from data; ETA confidence calibrated so `PRC-P-15` (0.6) means what it says.
- **2 fails on vCPU** → in order: matrix caching per H3 res-9 pair for 30 s, cutting candidates (`DSP-P-01`) from
  20 to 12, then evaluating OSRM's matrix for dispatch only (ADR-0002 alternative); update the cost model.
- **5 or 6 fails** → tune the matcher (GPS accuracy model, search radius, breakage distance); if still failing,
  tunnels and stacked roads get explicit handling (fall back to the planned route for gaps on known segments).
- **7: too many normal drives below the threshold** → riders pay the upfront fare more often, which is safe for
  them; the driver-side cost goes into the pricing review.
- **10 fails** → more pickup points and local aliases before launch; Places stays behind the adapter for a later
  second provider.

## 6. Outputs
- `s02-results.md`; tile pipeline and golden routes as the production quality gate; `/tools/routebench` and
  `/tools/matchbench` kept; recorded drives kept as the map-matching regression set (with driver consent).
- Updated cost model Valhalla line; arm64 or x86 decision for the `valhalla` node pool.

## 7. Risks
- 50 drives cannot cover every road; the golden set grows from production trips with high confidence after launch.
- If the ToS review rules out a reference API, the ETA baseline rests on test drives only (fewer routes, wider error
  bars) until production data arrives.
