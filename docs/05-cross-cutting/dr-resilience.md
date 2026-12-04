# Disaster Recovery and Resilience

| | |
|---|---|
| Status | **Deferred** (see [Phase 5 index](README.md)). Draft — DR region and PII replication subject to REG-03; MSK and Valkey creation times to measure in the first rehearsal |
| Last updated | 2026-12-03 |
| Inputs | [NFR §1, §4](../01-requirements/nfr.md), [ADR-0011](../adr/0011-aws-region-and-dr.md), [AWS deployment](../02-hla/aws-deployment.md), [failure modes](../02-hla/failure-modes.md), [conventions §4](../04-tsd/00-service-conventions.md) |

## 1. Failure domains and targets

| Domain | Example | Target | Mechanism |
|---|---|---|---|
| Pod or node | Crash, OOM, node drain | No user impact | ≥ 3 replicas, PDBs, retries on idempotent RPCs, Kafka rebalance |
| Dependency | PSP, Valhalla, Places, SMS down | Degrade, never block trips | Failure modes F1–F18 and TSD §6 tables |
| Availability zone | Power or network loss in one AZ | Booking SLO held, RPO 0 | 3 AZs, static capacity (§4) |
| Region | ap-southeast-5 unavailable | RPO ≤ 5 min, RTO 4 h (NFR §4) | Human-decided failover to ap-southeast-1 (§5) |
| Account compromise | Stolen admin credentials delete data | No permanent loss | Locked backup vault in another account (§3) |
| Bad change | Deploy, config or migration breaks prod | Detect < 5 min, roll back < 10 min | Canary analysis, versioned params, expand-contract migrations (§7) |

## 2. Recovery per data store

| Store | RPO | RTO | AZ loss | Region loss | Corruption or deletion |
|---|---|---|---|---|---|
| Aurora `trip`, `ledger`, `accounts`, `platform` | 0 in region; ≤ 5 min cross-region | < 1 min (AZ); 4 h (region) | Writer failover < 60 s | Promote Global Database secondary | PITR 35 days; snapshots in the backup account |
| MSK domain topics | Rebuilt from outbox | With the services | RF 3, `min.insync.replicas=2` | Launch: recreated, then outbox replay (§5.3). Year 1: MSK Replicator | Outbox keeps 3 days of events |
| MSK telemetry topics | Not recovered | — | As above | Not replicated; apps resend buffered pings | — |
| `valkey-geo`, `valkey-edge` | Not recovered | 1 min | Replica in another AZ | Recreated empty; rebuilt from pings within ~10 s; sessions and idempotency records lost (domain `request_id` still protects money and booking) | — |
| S3 (documents, traces, lake, audit) | Minutes (replication) | Immediate | Regional service | Cross-region replication | Versioning; Object Lock for audit |
| Temporal | Temporal Cloud: provider's multi-AZ; self-hosted: its Aurora | 15 min | Provider | Temporal Cloud multi-region namespace if offered in an allowed region; else workflows restarted from service state (§5.4) | Workflow history in the backup |
| Secrets and keys | — | — | Regional services | Secrets replicated to DR; KMS multi-Region keys for every domain with field-level encryption (identity, driver-supply, payments, notification) | KMS key deletion window 30 days, alarm on scheduling |
| Valhalla tiles, images, Terraform state | — | — | — | Tiles and ECR images replicated; state bucket replicated | Versioned |

## 3. Backups
- **AWS Backup** in a dedicated `backup` account with **vault lock** (compliance mode): daily Aurora snapshots kept
  35 days, monthly kept 12 months; S3 audit and ledger exports kept per retention policy. No identity in the
  workload accounts can delete them (TM-33).
- Aurora deletion protection on; SCP denies `DeleteDBCluster` and snapshot sharing outside the organisation.
- **Restore tests:** a monthly automated restore of each cluster's latest snapshot into an isolated account, then
  checks: row counts against the source's metrics, ledger balances to zero, a sample of fares re-computed.
  A restore that fails or exceeds its RTO is a SEV3.

## 4. Availability-zone loss (F15)
- **Static stability:** each AZ runs enough capacity for 50% of the **current** load, so the cluster sits at about
  67% utilisation and two AZs can carry everything without launching nodes. Karpenter scales with the daily curve but
  keeps that ratio; scaling up during an AZ event is a bonus, not the plan.
- Gateways lose a third of connections; apps reconnect to surviving pods within seconds (ADR-0001).
- Aurora writers fail over in under 60 s; RDS Proxy holds connections; BFFs return retryable errors meanwhile.
- MSK keeps 2 of 3 brokers in sync; producers with `acks=all` keep working.
- Valkey replicas in other AZs are promoted in under 30 s; the location reconciler restores state (F3).
- Cross-AZ traffic is not avoided at the cost of correctness; it is reduced where cheap (rack-aware Kafka consumers).

## 5. Region loss (F16)

### 5.1 Decision
Failover is a **human decision** (ADR-0011), taken by the incident commander with the CTO when:
- the booking path has been down for 30 minutes across all AZs, and AWS gives no recovery time within the next hour, or
- AWS confirms a regional event expected to last more than 2 hours.

Failing over too early risks two writers for money; failing over too late breaks the 4 h RTO. The 30-minute point
leaves 3.5 hours for the runbook below.

### 5.2 Runbook (launch, pilot light)

| # | Step | Owner | Target time |
|---|---|---|---|
| 1 | Declare; status page; freeze deploys; turn on the in-app "service interrupted" banner (a static file on CloudFront whose S3 origin is replicated to the DR region) | Incident commander | 0:00–0:10 |
| 2 | Promote Aurora Global Database secondaries (`trip`, `ledger`, `accounts`, `platform`); add writer instances to the headless clusters | Platform | 0:10–0:40 |
| 3 | `terraform apply` the DR stack: EKS node pools, MSK, both Valkey clusters, NLB, ALB | Platform | 0:10–1:30 (in parallel with 2) |
| 4 | ArgoCD syncs all services with `region=dr` config; services start in **recovery mode** (§5.3) | Platform | 1:30–2:00 |
| 5 | Outbox replay and reconciliation (§5.3); payments in recovery mode | Money, Marketplace | 2:00–3:00 |
| 6 | Smoke tests with synthetic users; switch Route 53 (gateway) and the CloudFront origin to DR | Edge | 3:00–3:30 |
| 7 | Open bookings city by city, largest first; watch SLOs | Incident commander | 3:30–4:00 |

At Year 1 (warm standby) steps 3–4 shrink to scaling existing deployments, and the target becomes 1 hour.

### 5.3 Recovery mode and data reconciliation
- **Outbox replay:** each service republishes outbox rows created in the last 60 minutes before the failure,
  published or not. The promoted database may be a few seconds behind, so some events were already consumed in the
  lost region and some never were; consumers are idempotent (F18), so replaying both is safe. Only domain topics
  are replayed: `device.outbound.v1` messages are stale by now, and apps catch up through `Sync()` on reconnect.
- **Trips in flight at failure**, decided from the promoted `trip` database:

| Last known state | Outcome |
|---|---|
| Searching or offered | Cancelled with no fee; rider told to book again |
| Driver assigned, not started | Cancelled with no fee for either side |
| On trip | Completed with the **upfront fare** and a review flag (like TRP-BR-10); the driver confirms the drop-off on reconnect |
| Completed, fare pending | Fare finalised from stored inputs; if the trace is lost, upfront fare (PRC-BR-04) |

  This is rule TRP-BR-11 in the [trip FSD](../03-fsd/01-trip-lifecycle.md).
- **Payments recovery mode:** no captures, refunds or payouts until reconciliation finishes. For every charge in
  the 2 hours before the failure (and any still open), query the PSP by idempotency key and correct local state; then post any missing ledger entries.
  Payout batches restart only after the ledger watermark passes the failure time.
- **Kafka gap:** telemetry from the last minutes is lost; traces for trips in flight are incomplete, so their fares
  follow the table above.

### 5.4 Temporal
With Temporal Cloud in a region we may use, workflows continue after failover of the namespace. If Temporal is
lost with the region, each workflow type has a restart rule from service state: captures restart from charges in
`AUTHORISED` or `CAPTURE_PENDING`; payouts restart from batches not marked `PAID` (the bank-rail idempotency key
stops double payouts); e-invoices restart from `PENDING` rows.

### 5.5 Failback
Not urgent and never automatic. Rebuild the primary region as the new standby (Global Database in reverse), rehearse,
and switch back in a planned low-traffic window (Tuesday 03:00 MYT) with the same runbook.

### 5.6 REG-03 dependency
If PDPA rules forbid routine replication of personal data to Singapore, `accounts` and the PII parts of `ledger`
switch to encrypted backups with keys held in Malaysia, and the region-loss RTO for sign-in and payouts is
renegotiated (ADR-0011). The `trip` cluster holds only IDs, coordinates and money amounts, so whether its
replication counts as a personal-data transfer (coordinates are P1) is part of the same legal review.

## 6. Resilience patterns (service level)

| Pattern | Rule | Where defined |
|---|---|---|
| Timeouts | Every call has a deadline from the route budget; no call without one | Conventions §5 |
| Retries | Only idempotent calls; at most 2 retries with jitter; retry budget ≤ 10% of calls per client | `internal/grpcx` |
| Circuit breakers | Per dependency; open at 50% errors over 20 requests; half-open probes | `internal/grpcx`, vendor adapters |
| Bulkheads | Separate worker pools per lane (notification), per consumer group, per Valhalla pool | TSDs |
| Load shedding | Under overload, BFFs shed by priority: (1) nearby cars, autocomplete, history; (2) quotes beyond 10/min per user; never trip actions, offers, SOS, payments webhooks | bffs TSD, Istio local rate limits |
| Static stability | Capacity for one-AZ loss always provisioned; no control-plane call needed to survive | §4 |
| Graceful degradation | Defined per dependency in F1–F18 | [Failure modes](../02-hla/failure-modes.md) |

## 7. Change safety
- **Canary** for booking-path services with Argo Rollouts: 5% → 25% → 100% over 30 minutes, automatic rollback
  when the canary's SLIs are worse than the baseline's.
- **Parameter changes** (`internal/params`) roll out per city: the smallest city first, then the rest after 30 minutes.
- **Database migrations** follow expand → deploy → contract; a destructive step waits one release.
- **Kill switches** in AppConfig for new features; the incident flags (identity grace, Kafka break-glass, emergency
  surge cap, payments recovery mode) are tested in game days.
- Deploy freeze during declared SEV1/2 and on the busiest nights (eve of public holidays) unless it is the fix.

## 8. Game days and rehearsals

| Exercise | Environment | Frequency | Pass criteria |
|---|---|---|---|
| AZ loss (AWS FIS AZ power interruption scenario) | Staging monthly; prod quarterly from Year 1 | Monthly / quarterly | Booking SLO held; no invariant breach |
| Kafka break-glass (F5) | Staging; prod in a quiet window | Quarterly (NFR §1) | Dispatch keeps working on direct Valkey pings |
| Identity outage and grace (F14) | Staging | Quarterly | No forced sign-outs; sensitive endpoints refused |
| Region failover | DR rehearsal: restore the replicated data into an isolated network in the `prod-dr` account (data never leaves production accounts), run the runbook, then destroy it | Twice a year | RTO ≤ 4 h (launch), ≤ 1 h (Year 1); ledger reconciles to zero |
| Restore from backup | Isolated account | Monthly (automated) | §3 checks pass |
| SOS with trust-safety down | Staging | Quarterly | Fallback pages on-call within 60 s |

The full fault-injection catalogue (F1–F18) is in the [test strategy](test-strategy.md) §6.

## 9. Open questions
1. Whether Temporal Cloud offers a multi-region namespace in an allowed region (ADR-0008); otherwise §5.4 applies.
2. Measured creation time for MSK in ap-southeast-1 (often 20–40 minutes) — if too slow, keep a minimal MSK cluster
   running in DR from launch.
