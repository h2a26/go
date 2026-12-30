# ADR-0015: Local-first development on Docker Compose; AWS only for measurements

| | |
|---|---|
| Status | Proposed |
| Date | 2026-12-04 |
| Deciders | Principal Architect, platform lead |
| Related | [ADR-0003](0003-event-backbone-msk.md), [ADR-0004](0004-hot-geo-state-valkey-h3.md), [ADR-0007](0007-transactional-storage-aurora-postgres.md), [ADR-0008](0008-workflow-orchestration-temporal.md), [ADR-0011](0011-aws-region-and-dr.md), [ADR-0014](0014-observability-trace-context-logging.md), [spike programme](../spikes/README.md), [conventions](../04-tsd/00-service-conventions.md) |

## Context and problem statement

The services in the [service catalog](../02-hla/README.md#service-catalog) depend on managed AWS services: Aurora
PostgreSQL, ElastiCache for Valkey, MSK, Temporal (self-hosted on EKS or Temporal Cloud), S3, KMS and Secrets
Manager. Building and testing against real AWS from the first line of code means paying for clusters that sit idle
most of the day (an MSK cluster, three Aurora clusters and two ElastiCache clusters cost money whether or not anyone
is using them), needs the AWS account set-up and the ADR-0011 region check first, and makes every developer depend
on network access to `ap-southeast-5`.

Most of what the code must get right (state machines, the outbox, idempotency, Kafka consumers, Valkey scripts, the
trace and log pipeline of ADR-0014) behaves the same on open-source equivalents of the managed services. What does
not (NLB QUIC passthrough, MSK IAM, Aurora failover timing, ElastiCache shard sizing) is exactly what the spikes
measure, over a few weeks.

## Decision drivers

- **No AWS charges until a measurement needs AWS.**
- **Same protocols as production:** code talks to PostgreSQL, Kafka, Valkey and Temporal through the same client
  libraries and wire protocols it will use against the managed services; only endpoints and credentials change.
- **One command to start everything** on a developer laptop (macOS or Linux, 16 GB RAM), and the same stack in CI.
- **Observability included:** traces, logs and metrics are visible locally from day one (ADR-0014).

## Considered options

1. **Docker Compose stack of open-source equivalents, services run on the host or in containers** (chosen).
2. **Develop directly against a shared AWS dev account.**
3. **Local Kubernetes (kind/k3d) with Helm charts** mirroring EKS.
4. **LocalStack** emulating AWS APIs.

Option 2 costs money from day one and makes development depend on the region check. Option 3 gives deployment
parity but costs more laptop memory and slows the edit-run loop; Kubernetes manifests are only needed when services
first deploy to EKS. Option 4 emulates AWS control APIs, which we do not call from application code except S3, KMS
and Secrets Manager; MSK, Aurora and ElastiCache are reached through their open protocols anyway.

## Decision

### D1. Local stand-ins

| Production (AWS) | Local (Docker) | Pinned image | Notes |
|---|---|---|---|
| Aurora PostgreSQL clusters `accounts`, `platform`, `trip`, `ledger` | One PostgreSQL + PostGIS container with four databases | `postgres:17.11-trixie` + PostGIS 3.7.0, built from `deploy/local/postgres/Dockerfile` (native arm64 and amd64; the official `postgis/postgis` images are amd64-only) | One role and schema per service, as in ADR-0007; Aurora-only features are not used |
| MSK (Kafka, IAM auth) | Apache Kafka in KRaft mode, one broker, plaintext | `apache/kafka:4.1.2` | Topics created by an init job from the topic list; auto-create off, as in MSK |
| ElastiCache for Valkey (`valkey-geo`, `valkey-edge`) | One Valkey container | `valkey/valkey:8.1.11` | Scripts and keys use hash tags as in production; integration tests also run against a 3-shard cluster (a Compose profile, added with the location service) to catch cross-slot errors |
| Temporal | Temporal dev server (SQLite) with its UI | `temporalio/temporal:1.10.0` (`server start-dev`) | Same SDK and namespaces |
| OTel collector, Tempo, Prometheus, CloudWatch/Managed Grafana | Grafana LGTM (collector, Loki, Tempo, Prometheus, Grafana) | `grafana/otel-lgtm:0.40.0` | Trace ↔ log links by `trace_id` (ADR-0014 D6) |
| Valhalla | Valhalla container with Klang Valley tiles | Pinned when the maps service is built | Needs the OSM extract download; until then dispatch uses its haversine fallback (ADR-0002 D6) |
| S3, KMS, Secrets Manager | Not emulated; driver-supply has a stand-in with the same signed URLs ([TSD §5.8](../04-tsd/driver-supply.md)) | — | Added (an S3-compatible container; envelope encryption with a local key) when the first service needs them; secrets come from `.env` files that never hold real credentials |
| PSPs, SMS/WhatsApp, FCM/APNs | Fakes behind each adapter (in the service or `tools/`) | — | Never call real vendors from a laptop |

### D2. Layout and commands
- The stack lives in `deploy/local/` (`compose.yaml`, init scripts, collector and Grafana settings).
- `make up` starts the infrastructure, `make down` stops it, `make reset` deletes its volumes; services run with
  `go run` on the host against `localhost` ports, or in the `services` Compose profile as containers.
- Every service reads its configuration from environment variables only (twelve-factor); the defaults point at
  the local stack, so a service starts with no flags. AWS endpoints, IAM and TLS settings are set by the deployment,
  never by code paths that only exist in production.

### D3. What local development cannot show
These stay with the spikes on AWS, which run in short, scheduled windows so the account is not left running:
NLB QUIC passthrough and carrier behaviour (S-01), managed-service latency and sizing (S-02, S-03), Aurora and MSK
failover behaviour and MSK IAM (S-04 chaos), region availability (S-00). Each spike tears its environment down at
the end of the window (infrastructure as code, so it can be recreated).

### D4. Build order this enables
1. Platform kit (`internal/`: observability, gRPC, Kafka, outbox, Postgres) and the local stack.
2. Booking-path services built and tested end to end locally against fakes for vendors: identity, driver-supply,
   location, pricing, trip, dispatch, device-gateway and push-router, then the BFFs.
3. The spikes run the same services on AWS to measure what D3 lists.

## Consequences

**Positive**
- No AWS bill while building; the spikes' AWS time shrinks to measurement windows.
- Every developer and CI job has a full, disposable environment, including traces and logs.
- Code cannot quietly depend on AWS-only behaviour, which keeps the ADR-0011 fallbacks (self-managed Kafka,
  PostgreSQL) open.

**Negative / risks**
- Differences between Kafka and MSK, PostgreSQL and Aurora, and single-node and clustered Valkey can hide bugs.
  Mitigation: integration tests against cluster-mode Valkey, a staging environment on AWS before launch, and the
  spikes' failover drills.
- MSK IAM, TLS and Aurora IAM authentication are exercised only on AWS; their configuration is tested in the
  spikes' environment before any service depends on it.
- The laptop stack needs about 4–6 GB of memory; the `services` profile is optional for smaller machines.

## Validation
- A new developer goes from clone to a booking flowing through the local stack, with its trace visible in Grafana,
  in under 30 minutes using only the README.
- CI runs the integration and end-to-end trace tests (ADR-0014 D8) against the same Compose stack.
- Review trigger: a production incident caused by a local/managed difference that a test against the stand-in
  could not have caught.
