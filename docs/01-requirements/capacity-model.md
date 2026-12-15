# Capacity Model

| | |
|---|---|
| Status | Draft — numbers are planning estimates; Phase 6 spikes replace assumptions with measurements |
| Last updated | 2026-12-15 |

Every service design (TSD) must show it meets the **Year 3 design point** with headroom (≥ 2× peak).

As of 2026-12-15 nothing here is measured: the backend runs only on the local stack, and the spikes that would
measure it (S-00 to S-04, [spikes](../spikes/README.md)) need AWS and have not run. The figures stay planning
estimates.

## 1. Growth curve

| Stage | Geography | Peak online drivers | Trips/day | Peak app-open riders |
|---|---|---|---|---|
| Launch (Y0) | Klang Valley | 5,000 | 50,000 | 20,000 |
| Year 1 | Klang Valley | 20,000 | 300,000 | 80,000 |
| **Year 3 design point** | ~5 cities | **50,000** | **1,000,000** | **200,000** |
| Headroom target | — | 100,000 | 2,000,000 | 400,000 |

## 2. Assumptions

| ID | Assumption | Value |
|---|---|---|
| A1 | Busiest hour share of daily trips | 9% |
| A2 | Peak-minute burst over busiest-hour average | 2× |
| A3 | Quotes per booking | 5–10 |
| A4 | Share of online drivers on a trip at peak | 40% |
| A5 | Ping interval: available / on trip | 4 s / 2 s |
| A6 | Ping size (protobuf, before batching) | ~100 B |
| A7 | Mean online drivers across the day vs. peak | 40% |
| A8 | Offers per completed trip | 1.5–3 |
| A9 | Rider home-screen viewport poll interval | Adaptive: 5 s for the first 60 s the map is in front, then 15 s; none in the background or while the booking sheet is open (~10 s effective at peak; [cost model](../05-cross-cutting/cost-model.md) §2) |
| A10 | Average trip duration / distance | 20 min / 10 km |
| A11 | Ledger entries per trip (all legs) | ~6 |

## 3. Derived load at the Year 3 design point

### 3.1 Telemetry (device → backend)
- On-trip drivers: 50k × 40% = 20k → 20k / 2 s = **10k pings/s**
- Available drivers: 30k / 4 s = **7.5k pings/s**
- **Peak ≈ 17.5k pings/s ≈ 1.75 MB/s** raw. Each fix is sent as it happens over HTTP/3 (ADR-0001); batching is only used for backlog after a disconnect.
- Daily: 50k × 40% mean × 86,400 s / ~3 s ≈ **0.6 billion pings/day** (~60 GB/day raw).
- Kafka (RF=3, 3-day retention): ~0.5 TB on disk for the location topic. Small for MSK.

> Correction to the planning note: earlier estimate of 1.5–2B msgs/day assumed peak all day. 0.6B/day is the
> realistic figure. The conclusion stands: per-message-priced managed IoT brokers are uneconomic at this volume (ADR-0001).

### 3.2 Device push (backend → device)
- Trip tracking to riders: 20k active trips × 1 update / 2 s = **10k msgs/s**
- Offers: ~50 trips/s × up to 3 = **~150 offers/s** (latency-critical, low volume)
- Concurrent long-lived connections: 50k drivers + ~20k riders on a trip = **~70k** (design for 150k)

### 3.3 Rider APIs
- Bookings: 1M × 9% / 3,600 s = 25/s busiest-hour avg → **~50/s peak minute**
- Quotes: **250–500/s**
- **Viewport "cars near me": 200k app-open riders / ~10 s effective = ~20k req/s** — the single highest-QPS
  endpoint (40k req/s if every rider polled every 5 s; the 2× headroom covers that).
  Served from cached per-res-8-cell snapshots (CDN/edge cache with ~3 s TTL keyed by cell ID), so origin
  load is bounded by *distinct active cells* (~a few thousand), not by riders.

### 3.4 Geo index (Valkey + H3)
- Writes: 17.5k pings/s × ~3 ops (hash update, ZADD, occasional cell move) ≈ **50k ops/s**
- Reads: (quotes + dispatch) ~600/s × k-ring of 7–19 cells ≈ **10–15k ops/s** + snapshot rebuilds
- Memory: 50k drivers × ~200 B + indexes ≈ **< 100 MB**. Sized by ops/s and AZ redundancy, not memory.

### 3.5 Maps platform (Valhalla)
- Matrix calls: quotes (1 × ~10 candidate drivers) + dispatch (1 × 20–50) ≈ **~600 matrix calls/s peak**
- Route calls (quote path + trip): ~550/s
- Map-matching: 1 trace per completed trip at trip end ≈ 25/s avg, plus continuous segment-speed matching for the traffic model (batch/stream)
- Core count: unknown until spike — budget **32–64 vCPU** for the routing pool, separate pool for map matching.

### 3.6 Storage
| Data | Volume | Store |
|---|---|---|
| Trips (row) | ~2 KB × 1M = 2 GB/day | Aurora PostgreSQL, partitioned monthly, archived to S3 after 13 months |
| Ledger entries | 6M/day, ~70/s peak | Aurora PostgreSQL (dedicated cluster), append-only |
| Map-matched traces | ~18 KB × 1M = 18 GB/day | S3 (Parquet/Iceberg), not Postgres |
| Raw location history | ~60 GB/day raw → ~10 GB/day compressed | S3 Iceberg via Kafka sink |
| Driver documents | ~5 MB × new drivers | S3 with SSE-KMS, PII bucket |

## 4. What this tells us

1. **No component is throughput-bound** at the Year 3 design point. A modest MSK cluster, a 3-shard Valkey
   cluster and a few Aurora clusters carry the load.
2. **The real scaling risks are:** the viewport endpoint (solved by caching per cell), long-lived connection
   count and churn (ADR-0001), Valhalla matrix CPU (spike), and hot H3 cells in KL CBD.
3. **Latency budgets matter more than throughput** — see [NFRs](nfr.md).
