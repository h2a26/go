# ADR-0003: Event backbone — Amazon MSK, Protobuf events, transactional outbox

| | |
|---|---|
| Status | **Proposed** |
| Date | 2026-12-02 |
| Deciders | Principal Architect, Platform lead |
| Related | ADR-0001 (telemetry ingest), ADR-0005 (Buf), ADR-0007 (Postgres), ADR-0011 (region), capacity §3.1, NFR §1 |

## Context and problem statement

Services need asynchronous, ordered, replayable event streams for: location telemetry (~17.5k pings/s peak),
domain events (trip, dispatch, payment, driver lifecycle — tens to hundreds per second), and feeding the data lake.
State changes in Postgres and the events announcing them must never disagree (no "trip completed in DB but event lost").

## Decision drivers

1. Ordering per aggregate (trip, driver) and replay for new consumers.
2. Atomicity between DB writes and event publication.
3. Low ops burden; AWS-native where reasonable.
4. One schema system shared with gRPC APIs.
5. Availability in ap-southeast-5 (ADR-0011).

## Considered options

| Option | Notes | Verdict |
|---|---|---|
| **Amazon MSK provisioned** | Managed Kafka, tiered storage, predictable cost at steady throughput | **Chosen** |
| MSK Serverless | Simple, but partition/throughput quotas and per-partition-hour pricing suit spiky small loads, not steady telemetry | Rejected for core; possible for low-volume dev envs |
| Confluent Cloud | Best tooling, but region availability/data residency in Malaysia to verify; higher cost | Fallback if MSK unavailable in region |
| Self-hosted Kafka / Redpanda on EKS | Full control, but stateful ops on a small team | Rejected |
| Kinesis Data Streams | Fine for telemetry, weaker ecosystem (consumer groups, connectors, replay semantics) | Rejected |

## Decision

### Cluster
- MSK provisioned, **3 brokers across 3 AZs** at launch (scale brokers, not clusters), KRaft mode where supported,
  **tiered storage** for long retention cheaply, TLS + IAM auth, encryption at rest with KMS.
- Separate clusters per environment; **one prod cluster** until a measured reason to split (telemetry vs. domain).

### Topics and naming
`<domain>.<entity>.<event-or-stream>.v<major>` — e.g. `location.driver.ping.v1`, `trip.trip.lifecycle.v1`,
`dispatch.offer.lifecycle.v1`, `payment.charge.lifecycle.v1`, `supply.driver.status.v1`.

| Topic class | Key | Partitions (start) | Retention |
|---|---|---|---|
| Telemetry (`location.*`) | `driver_id` | 48 | 3 days (then lake only) |
| Domain events | aggregate ID (`trip_id`, `driver_id`, `payment_id`) | 12–24 | 7 days hot + tiered 90 days |
| Device-bound messages (`device.outbound.v1`, ADR-0001) | recipient `user_id` | 24 | 1 day |
| Delivery acks (`device.delivery.acked.v1`) | `user_id` | 12 | 1 day |
| Decision logs (`dispatch.decision.logged.v1`) | `job_id` | 12 | 3 days (then lake) |
| Parameter activations (`platform.params.activated.v1`) | parameter set | 3 | 7 days |
| Commands/requests (e.g. dispatch requests, ADR-0009) | partition routing key | per ADR | 1 day |
| DLQ per consumer group | original key | 3 | 14 days |

All topics are also sunk to S3 (Apache Iceberg) for unlimited history (data platform).

### Schemas
- Event payloads are **Protobuf**, defined in the same Buf-managed repo as gRPC APIs (ADR-0005), `buf breaking` enforced.
- Envelope metadata in **Kafka headers using CloudEvents attribute names** (`ce_id`, `ce_type`, `ce_source`,
  `ce_time`, `ce_specversion`) plus `traceparent` for OpenTelemetry. Consumers dispatch on `ce_type`.
- No separate schema-registry service at launch: Buf is the registry. Re-evaluate if non-Go consumers proliferate.

### Transactional outbox (domain events)
- Each service writes events to an `outbox` table **in the same transaction** as its state change.
- A shared Go **outbox relay** library (per service, leader-elected) polls with `FOR UPDATE SKIP LOCKED`, publishes,
  marks sent. The relay is woken by Postgres `LISTEN/NOTIFY` on commit, with polling as a safety net, so added
  latency is ~10 ms. This matters for dispatch offers, which reach devices through the outbox (ADR-0001).
- Debezium/MSK Connect CDC is the upgrade path if polling overhead becomes material; not needed at our volumes.
- Telemetry does **not** use the outbox (no DB involved) — the device gateway produces directly (ADR-0001).

### Kafka is tier-0
Kafka is the only path between the device edge and the backend in both directions (ADR-0001 r2), so the booking
path depends on it like it depends on Aurora: 3 AZs, replication factor 3, `min.insync.replicas=2`, and a
break-glass direct-to-Valkey flag for pings rehearsed in game days.

### Delivery semantics
- **At-least-once** everywhere. Every consumer is idempotent: natural idempotency (upsert by version/sequence) or a
  `processed_events(consumer, event_id)` table updated in the consumer's own transaction.
- Kafka transactions / exactly-once are **not** relied upon across service boundaries.
- Go client: **franz-go** (performance, full protocol support, active maintenance). Producers: `acks=all`, idempotent producer on.
- Poison messages → DLQ after bounded retries with backoff; DLQ depth alerts.

## Consequences

**Positive** — DB and events never diverge; replay builds new read models and ML features; one schema toolchain.
**Negative / risks** — MSK in ap-southeast-5 must be confirmed (ADR-0011); at-least-once pushes idempotency work
onto every consumer (made a code-review checklist item); outbox tables need pruning jobs.

## Validation
- Load test: 2× telemetry peak (35k msgs/s) with consumer lag < 2 s p99.
- Chaos: broker loss during load → no acknowledged message lost, producer recovery < 30 s.
- Outbox: kill relay mid-batch → no lost events, duplicates absorbed by consumers.
