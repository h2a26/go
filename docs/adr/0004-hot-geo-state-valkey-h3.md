# ADR-0004: Hot geo state — ElastiCache for Valkey + H3

| | |
|---|---|
| Status | **Proposed** — data model decided; hot-cell behaviour confirmed by spike S-03 |
| Date | 2026-12-02 |
| Deciders | Principal Architect, Dispatch lead |
| Related | ADR-0001, ADR-0009 (dispatch), capacity §3.3–3.4, NFR §2, NFR §3 invariants 1 and 6 |

## Context and problem statement

Dispatch, quotes, surge and the rider home screen all ask "which drivers are where, right now?". Load at the
Year 3 design point: ~50k ops/s writes, ~15k ops/s reads, < 100 MB of data (capacity §3.4). Nearby-driver
query budget: p99 < 10 ms (NFR §2). The data is ephemeral — it is fully rebuilt by the next ping within seconds.

## Decision drivers
1. Sub-10 ms p99 k-ring queries; location freshness p99 < 3 s.
2. Correct driver state under concurrency (no double offer).
3. Survive AZ loss; rebuild quickly after full loss.
4. Simple to operate; licence-safe.
5. A clear path to in-process indexing if network hops become the bottleneck.

## Considered options

| Option | Verdict |
|---|---|
| **ElastiCache for Valkey, cluster mode, H3 cell sets** | **Chosen** |
| Redis `GEOADD`/`GEOSEARCH` | Works for radius queries but gives no hierarchical aggregation for surge/viewport; we would need H3 anyway. Rejected |
| MemoryDB | Durable (multi-AZ transaction log) — durability is not needed for data refreshed every 2–4 s; higher write latency and cost. Rejected |
| PostGIS for live positions | Write amplification and vacuum churn at 17.5k updates/s. Rejected for hot state (kept for zones/pickup points) |
| In-process index only | Fastest, but every consumer would rebuild its own; no shared state for BFFs. Evolution step, not the start |

## Decision

### Cluster
ElastiCache for **Valkey**, cluster mode, **3 shards × 1 replica**, spread across 3 AZs, automatic failover.
**No persistence** (no AOF/RDB needed). After total loss, state self-heals from live pings within one ping interval (≤ 4 s).

### Data model (H3 resolutions per glossary)

| Key | Type | Content | TTL |
|---|---|---|---|
| `drv:{driver_id}` | Hash | `lat, lng, acc, heading, speed, ts, seq, cell9, state, state_ver, tier_mask, city` | 60 s (refreshed by each ping) |
| `c9:{h3_res9}` | Sorted set | member = `driver_id`, score = last-seen epoch ms | 120 s |
| `sd7:{h3_res7}:{minute}` | Hash | supply/demand counters per tier | 30 min |
| `vp8:{h3_res8}` | String (protobuf blob) | Viewport snapshot (jittered positions) | 3 s |

**Rule: the cell sets are a hint; `drv:{id}` is the truth.** Readers take candidates from `c9:*` sets and validate
each against its hash (`cell9` matches, `ts` fresh < 15 s, `state == available`, tier matches). This removes any
need for cross-key atomicity when a driver changes cell (`ZADD` new + `ZREM` old live on different hash slots).
Stale set members are pruned by score (`ZREMRANGEBYSCORE`) on read and by a sweeper.

### Writes (geo indexer, ADR-0001)
The **geo indexer** is a Kafka consumer group on `location.driver.ping.v1` (partitioned by `driver_id`, so
each driver's pings arrive in order). Because Kafka holds the history, Valkey can also be rebuilt by replaying the
last few minutes of the topic. One Lua script per ping on `drv:{id}` only: reject if `seq ≤ stored seq` (NFR invariant 6), update fields, return
old `cell9`. Then pipeline `ZADD c9:new` and, if the cell changed, `ZREM c9:old`.

### Driver state transitions
`state` + `state_ver` on `drv:{id}` changed only via a **compare-and-set Lua script** (`available → offered` requires
expected `state_ver`). This is the *fast* lock that prevents concurrent offers; the *authoritative* guarantee is the
Postgres assignment constraint (ADR-0009). Offer lock carries a TTL = offer expiry + grace, so a crashed dispatcher
never strands a driver.

### Reads
- **Nearby search:** compute k-ring (k=1, expand to k=2..4 until N candidates or radius limit), pipeline `ZRANGE`
  per cell grouped by shard, then `HMGET` the candidate hashes. Expected p99 < 5 ms in-VPC.
- **Viewport:** read `vp8:{cell}`; on miss, one builder (single-flight lock `SET NX`, 2 s) builds and caches it.
  Fronted by CloudFront keyed by cell ID (capacity §3.3).

### Hash-slot strategy
No hash tags for `c9:*` — spread hot CBD cells across shards. If spike S-03 shows hot-shard pressure, apply
client-side read replicas for viewport/surge reads before considering re-partitioning.

### H3 library
`uber/h3-go` v4 (cgo). Benchmark cgo overhead for `LatLngToCell` at 35k/s and `GridDisk` at 1k/s in S-03; a pure-Go
port is acceptable only if results are bit-identical on a test corpus.
*Update 2026-12-04:* since v4.6.0 (2026-11-19) `uber/h3-go` is itself a pure-Go implementation of the H3 core
library, maintained by Uber, so there is no cgo cost and no separate port. The location service uses v4.6.0. S-03
check 4 still profiles H3's share of indexer CPU, now against pure Go.

### Evolution path (when needed)
Dispatch keeps an **in-process H3 index per owned partition** (ADR-0009), fed from `location.driver.ping.v1`,
with Valkey as shared state for other readers and for state CAS. Trigger: k-ring read p99 > 10 ms or dispatch
CPU dominated by Valkey round-trips.

## Consequences
**Positive** — simple, fast, cheap; no durability tax; one model serves dispatch, quotes, surge and viewport.
**Negative / risks** — two-step state (Valkey fast lock + Postgres truth) must be reasoned about carefully in the
dispatch TSD; failover of a shard briefly loses its slice (accepted: rebuilt by next pings).

## Validation — spike S-03
| Criterion | Pass |
|---|---|
| 2× peak writes (100k ops/s) + reads, with 30% of drivers in 20 CBD cells | Nearby search p99 < 10 ms, no shard > 60% CPU |
| Shard failover during load | Queries recover < 30 s; no driver stuck in `offered` after TTL |
| h3-go cgo cost | < 5% of geo indexer CPU at 2× peak |
| Stale-hint validation | 0 offers sent to drivers whose `ts` > 15 s or wrong state in a 1 h soak |
