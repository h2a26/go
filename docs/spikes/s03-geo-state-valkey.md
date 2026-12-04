# S-03 — Hot Geo State: Valkey + H3 Under Hot Cells and Failover

| | |
|---|---|
| Status | Planned |
| Gates | [ADR-0004](../adr/0004-hot-geo-state-valkey-h3.md) (ElastiCache for Valkey + H3); [ADR-0006](../adr/0006-external-api-bffs.md) viewport cache load test |
| Also measures | [Location TSD](../04-tsd/location.md) §5.1–5.8 scripts and rebuild; `valkey-geo` node size in the [cost model](../05-cross-cutting/cost-model.md); [bffs TSD](../04-tsd/bffs.md) §5.4 nearby-cars edge setup |
| Team | 1 backend, 1 platform · 3 weeks |
| Depends on | S-00 item 5 (Valkey in region); its load harness is reused by S-04 |

## 1. Questions
1. At 2× Year 3 load with heavy skew (a concert crowd or the KL CBD at rush hour), do `Nearby` queries stay under
   10 ms p99, and does any shard run hot?
2. Which node type is the smallest that passes: r7g.large or r7g.xlarge (the cost model assumes xlarge at Year 3)?
3. Are the Lua scripts (`ping_update`, `state_cas`, `set_attrs`, `state_force`) fast and correct under concurrent
   writers from the indexer, driver-supply and dispatch?
4. What happens during a shard failover: how long are drivers invisible, does the reconciler restore state, and does
   any driver stay stuck in `offered`?
5. What does the H3 library cost (h3-go uses cgo) at 2× peak?
6. Does stale-hint validation stop every offer to a driver whose last ping is older than 15 s or whose state is wrong?
7. Can `location` rebuild the whole geo state after a total cache loss within the NFR (about 10 s from live pings)?
8. Does the nearby-cars path hold at 40k req/s through its own CloudFront distribution, including bursts of cache
   misses and requests for unserved cells?

## 2. What gets built
- ElastiCache for Valkey cluster in the `spike` account: 3 shards × 1 replica, Multi-AZ; tested on r7g.large and
  r7g.xlarge.
- Prototype `location-ingest` (geo indexer, state applier, reconciler) and `location-query` (`Nearby`, viewport
  builder) following the location TSD, with the real Lua scripts from `internal/driverstate`.
- **Driver motion model** (`/tools/fleetsim`, first version, later extended by S-04): drivers moving along KL roads
  (a road graph from OSM, speeds by road class), state changes (available, offered, on trip) at realistic rates,
  pings at 2 s / 4 s through Kafka.
- **Skew profiles:** uniform; rush hour (30% of drivers in 20 CBD res-9 cells); event (15,000 drivers converging on
  the Bukit Jalil area within 30 minutes).
- Contention generator: concurrent `state_cas` from simulated dispatch and `set_attrs` from simulated driver-supply.
- CloudFront distribution configured as in bffs TSD §5.4, with the CloudFront Function and KeyValueStore of served
  cells, in front of a minimal rider-bff route.

## 3. Method

| Test | Load | Measure |
|---|---|---|
| Baseline | Year 3 peak: 50k drivers, 17.5k pings/s, 600 `Nearby`/s, uniform | p50/p99 per script and query; CPU per shard |
| Headroom with skew | 2× (100k drivers, 35k pings/s ≈ 100k ops/s, 1,200 `Nearby`/s), rush-hour and event profiles | Same; hottest shard CPU; slot distribution of hot keys |
| Script contention | 2× load plus 500 `state_cas`/s and 50 `set_attrs`/s on the same drivers | Lost or reordered updates (must be 0); script p99 |
| Shard failover | Trigger failover on each shard in turn under 2× load | Time drivers are invisible; reconciler actions; drivers in `offered` beyond TTL (must be 0) |
| Stale hints | 1 h soak with 2% of drivers going silent and 1% with forced wrong state | Offers that would go to stale or wrong-state drivers (must be 0) |
| Total loss | Flush the cluster at Year 3 peak | Time until `Nearby` returns ≥ 95% of drivers; reconciler queue drained |
| h3-go cost | CPU profile of the indexer at 2× | Share of CPU in H3 calls; compare with a pure-Go H3 port if > 5% |
| Viewport at the edge | 40k req/s across 3,000 cells for 30 min; 5k req/s of unserved cells; cache-miss storm (all cells expire together). Clients spread across several AWS regions and many IPs, following CloudFront's load-testing guidance; anything that looks like a DDoS test is cleared with AWS first under the penetration-testing policy | Edge 404 share for unserved cells; origin req/s; origin p99; CloudFront hit ratio |

## 4. Pass / fail

| # | Criterion | Pass | Source |
|---|---|---|---|
| 1 | Nearby at 2× with 30% of drivers in 20 cells | p99 < 10 ms; no shard above 60% CPU | ADR-0004 |
| 2 | Scripts | p99 < 2 ms each; 0 lost or reordered updates under contention | Location TSD §5.1, §5.4 |
| 3 | Shard failover | Queries recover < 30 s; 0 drivers stuck in `offered` after TTL | ADR-0004 |
| 4 | h3-go | < 5% of indexer CPU at 2× | ADR-0004 |
| 5 | Stale hints | 0 offers to drivers with `ts` > 15 s or wrong state in a 1 h soak | ADR-0004 |
| 6 | Total loss | ≥ 95% of drivers back in `Nearby` within 10 s; all state restored within 2 min | NFR §4, location TSD §5.8 |
| 7 | Viewport edge | Hit ratio > 95%; origin < 2k req/s; origin p99 < 80 ms; unserved cells answered at the edge | ADR-0006, bffs TSD §5.4 |
| 8 | Node size | The smallest node type that passes 1–6 is recorded with its cost | Cost model |

## 5. Decision rules
- **All pass** → ADR-0004 and ADR-0006's viewport gate `Accepted`; node size into the cost model and location TSD.
- **1 fails on one hot shard** → first, client-side reads from replicas for `Nearby` (the ADR-0004 mitigation);
  if one cell set is still too hot, split the hot cell sets by tier (`c9:{h3_res9}:{tier}`, so the parts hash to
  different slots) and merge in `Nearby`; re-run.
- **3 or 6 fail** → fix reconciler logic; a stuck `offered` driver is a correctness bug and blocks acceptance.
- **4 fails** → use a pure-Go H3 port in the indexer hot path; keep h3-go elsewhere.
- **7 fails on origin load** → longer TTL (5 s) for low-demand cells; Origin Shield in a closer location.

## 6. Outputs
- `s03-results.md`; `/tools/fleetsim` (motion model and skew profiles) handed to S-04.
- Node type and shard count for `valkey-geo`; script latency budgets for the dispatch TSD.
