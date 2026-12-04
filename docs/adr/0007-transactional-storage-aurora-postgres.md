# ADR-0007: Transactional storage — Aurora PostgreSQL, database-per-service, PostGIS

| | |
|---|---|
| Status | **Proposed** |
| Date | 2026-12-02 |
| Deciders | Principal Architect, service leads |
| Related | ADR-0003 (outbox), ADR-0009 (assignment constraint), ADR-0012 (ledger), capacity §3.6, NFR §3–4 |

## Context and problem statement

Trips, assignments, accounts, driver documents metadata, pricing config, zones and the ledger need ACID
transactions, strong consistency and RPO 0 (NFR §4). Volumes are modest: ~2 GB/day of trip rows, ~70 ledger
entries/s at peak (capacity §3.6). Several correctness invariants (NFR §3) are best enforced by database constraints.

## Decision drivers
1. Strong consistency and constraints for invariants (one active assignment per driver; balanced ledger).
2. RPO 0 across AZs; fast failover.
3. Geospatial queries for zones, geofences, pickup points.
4. Team familiarity, tooling, and ad-hoc query ability for ops.
5. Clear ownership boundaries between services.

## Considered options

| Option | Verdict |
|---|---|
| **Aurora PostgreSQL (I/O-Optimized), DB-per-service, PostGIS** | **Chosen** |
| RDS PostgreSQL Multi-AZ | Cheaper, but slower failover and fewer replica options; acceptable for dev/staging |
| DynamoDB for trips | Scales beyond our needs, but constraints, joins and ops queries are harder; scale isn't our problem |
| Distributed SQL (Aurora DSQL, CockroachDB, YugabyteDB) | Multi-region writes not required; region availability and operational maturity to verify. Reconsider for multi-country |

## Decision

### Topology by criticality

| Cluster | Owners (schemas) | Why separate |
|---|---|---|
| `ledger` | payments, ledger | Money; strictest access, change control and audit; isolated blast radius |
| `trip` | trip, dispatch assignments | Booking-path hot writes; independent scaling and failover |
| `accounts` | identity, driver-supply, rider profiles | P0 PII; separate KMS key and access policy |
| `platform` | pricing config, zones/pickup points (PostGIS), notifications, promos | Lower criticality, shared cluster, schema-per-service |

- Each cluster: writer + ≥ 1 reader in different AZs. Readers serve ops queries and read models only.
- **Rule:** a service connects only to its own schema with its own DB role. No cross-service joins or reads —
  integrate via gRPC or events. Enforced by DB grants.

### Data access in Go
- **pgx v5** driver and pool; **sqlc** to generate type-safe queries from SQL; no ORM.
- Migrations: versioned SQL via **Atlas** (or goose), run as a pre-deploy job; backward-compatible expand/contract migrations only.
- Optimistic concurrency with a `version` column on aggregates; conditional updates (`WHERE version = $n`).
- Invariants as constraints where possible, e.g. partial unique index for one active assignment per driver (ADR-0009).

### Large tables
- `trips`, `trip_events`, `ledger_entries`, `outbox`: **range-partitioned by month** (pg_partman); partitions older than
  13 months detached and archived to S3 (Iceberg) for analytics/compliance.
- Location history and traces are **not** stored in Postgres (S3 via Kafka, ADR-0003).

### Operations
- **RDS Proxy** in front of the `trip` and `ledger` clusters to shorten failover impact and cap connections.
- Backups: continuous (PITR 35 days) + daily snapshot copy to the DR region (ADR-0011).
- Encryption at rest with per-cluster KMS keys; IAM DB auth for humans; break-glass access audited.

## Consequences
**Positive** — constraints enforce correctness; familiar tooling; PostGIS covers geo-config needs; clear ownership.
**Negative / risks** — multiple clusters cost more than one (accepted for isolation of money and PII); cross-service
reporting must go through the lake, not SQL joins.

## Validation
- Failover drill under booking load: writes resume < 60 s; no acknowledged booking lost.
- Constraint test: concurrent assignment attempts for one driver → exactly one succeeds.
- Migration drill: expand/contract migration on a 100M-row partitioned table without booking-path impact.
