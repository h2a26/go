# ADR-0011: AWS region strategy, account structure and disaster recovery

| | |
|---|---|
| Status | **Proposed** — blocked on service-availability check and REG-03 review |
| Date | 2026-12-02 |
| Deciders | Principal Architect, Platform lead, Legal (REG-03) |
| Related | ADR-0003, ADR-0004, ADR-0007, ADR-0008, NFR §1 and §4, REG-03 |

## Context and problem statement

All users are in Malaysia. AWS **ap-southeast-5 (Malaysia)** gives the lowest latency and the simplest data-residency
story. As a newer region, it may not offer every managed service on day one. NFR §4 requires RPO 0 for AZ loss and
RPO ≤ 5 min / RTO 4 h for region loss.

## Decision drivers
1. Latency to Malaysian users; data residency under PDPA (REG-03).
2. Availability of required managed services in the region.
3. Recoverable from AZ loss automatically, from region loss within NFR targets.
4. Security and blast-radius isolation between environments.

## Decision

### Primary region: ap-southeast-5, 3 AZs
Every booking-path component runs across 3 AZs (EKS node groups, Aurora, Valkey, MSK, NLB/ALB).

### Service-availability gate (Phase 0 task, before any ADR becomes Accepted)
Confirm in ap-southeast-5: EKS, Aurora PostgreSQL (incl. Global Database, I/O-Optimized), ElastiCache for Valkey,
MSK provisioned (tiered storage), NLB/ALB, **NLB QUIC passthrough** (ADR-0001), CloudFront HTTP/3, KMS, Secrets Manager, S3, Athena, RDS Proxy, AWS WAF, Amazon Managed
Prometheus/Grafana, MSK Connect/Replicator. For any gap:
1. Self-host on EKS if stateless or low-risk (e.g. Prometheus/Grafana), or
2. Use the service in **ap-southeast-1 (Singapore) only for non-PII data**, documented, or
3. Fall back to the alternative named in the relevant ADR (e.g. Confluent Cloud in ADR-0003).

### DR region: ap-southeast-1 (Singapore), subject to REG-03
| Stage | DR posture | What runs in DR |
|---|---|---|
| Launch | **Pilot light** | Aurora Global Database secondaries (`ledger`, `trip`, `accounts`, `platform`; headless, storage only — [cost model](../05-cross-cutting/cost-model.md) §3), S3 replication (documents, lake), Valhalla tile artifacts, container images (ECR replication), Terraform ready to scale EKS |
| Year 1 | **Warm standby** | Above + minimal EKS running all services at low replica count, MSK with replication for domain topics, DNS failover rehearsed quarterly |

- Valkey is **not** replicated (rebuilt from pings, ADR-0004). Telemetry topics are not replicated; domain topics are.
- Region failover is a **human decision** (runbook), not automatic, to avoid split-brain on money.
- If REG-03 forbids routine replication of PII outside Malaysia, DR for `accounts`/`ledger` becomes encrypted
  backups with keys held in Malaysia, and region-loss RTO is renegotiated.

### Accounts and network
- **AWS Organizations + Control Tower**: `management`, `security` (GuardDuty, Security Hub, audit), `log-archive`,
  `shared-services` (ECR, CI runners), `network`, and `dev`, `staging`, `prod` workload accounts.
- SCPs: deny regions other than ap-southeast-5/ap-southeast-1; deny disabling CloudTrail/GuardDuty; enforce encryption.
- One VPC per workload account, private subnets per AZ, NAT per AZ, VPC endpoints for AWS APIs, no public nodes.
- **Terraform** for all infrastructure; **ArgoCD** (GitOps) for in-cluster workloads; Karpenter for node autoscaling.

## Consequences
**Positive** — lowest latency; data stays in Malaysia by default; AZ failures are non-events; DR posture grows with the business.
**Negative / risks** — newer-region service gaps may force self-hosting; cross-border DR depends on legal review;
pilot light at launch means region loss is a multi-hour event (accepted for launch).

## Validation
- Service-availability checklist completed and attached to this ADR.
- AZ-loss game day (block one AZ's subnets) under load: booking path SLO maintained.
- DR rehearsal: restore `trip` and `ledger` in ap-southeast-1 within RTO; reconcile ledger to zero difference.
