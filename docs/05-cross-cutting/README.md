# Cross-Cutting Concerns (Phase 5)

| | |
|---|---|
| Status | **Deferred** — drafts kept for reference; revisited after the booking path runs on the local stack |
| Last updated | 2026-12-04 |
| Inputs | [NFRs](../01-requirements/nfr.md), [capacity model](../01-requirements/capacity-model.md), [ADRs](../adr/README.md), [HLA](../02-hla/README.md), [TSDs](../04-tsd/README.md) |

> **Deferred (2026-12-04).** Work now concentrates on the core documents (ADRs, business, requirements, HLA, FSDs,
> TSDs) and on building the services locally ([ADR-0015](../adr/0015-local-development-docker.md)). These drafts are
> not maintained meanwhile. Decisions from them that the build needs already live in core documents: ownership
> checks in [conventions §5.1](../04-tsd/00-service-conventions.md), trace propagation and logging in
> [ADR-0014](../adr/0014-observability-trace-context-logging.md) and [NFR §7](../01-requirements/nfr.md). **Where a
> document here disagrees with a core document, the core document wins.**

Concerns that span every service. Service-specific detail stays in each TSD; these documents set the shared rules
and check that the TSDs add up.

| Document | What it answers |
|---|---|
| [Threat model](threat-model.md) | Assets, attackers, STRIDE per trust boundary and per service, breach response |
| [Observability, SLOs and on-call](observability.md) | Telemetry pipeline, SLO catalogue from the NFRs, alerting, invariant monitors, incidents |
| [Disaster recovery and resilience](dr-resilience.md) | Recovery per data store, AZ and region loss, backups, change safety, game days |
| [Cost model](cost-model.md) | Monthly cost by stage, cost per trip, vendor costs, levers and targets |
| [Test strategy](test-strategy.md) | Test levels, invariant tests, fleet simulator, performance, fault injection, release gates |

## Decisions taken in this phase

| Decision | Where | Changed elsewhere |
|---|---|---|
| Ops console behind an IdP-aware proxy (AWS Verified Access; Pomerium fallback), no VPN | Threat model §6 | bffs TSD §10, open question 1 closed |
| Domain services verify the user token and check resource ownership (IDOR protection) | Threat model TM-07 | Conventions §5.1 |
| Daily ledger hash chain in S3 Object Lock | Threat model §6 | — |
| Shield Advanced deferred to Year 1 | Threat model §6 | — |
| Extra fraud rule: repeated book-and-cancel with the same driver | Threat model TM-10 | trust-safety TSD §5.4 |
| Burn-rate alerting only for SLOs; runbook required for every alert | Observability §3 | — |
| Production synthetic trips through a `SYNTHETIC` tier and payment method | Observability §8 | dispatch, pricing and payments TSDs, "not built" |
| Locked backup vault in a separate account; monthly automated restore tests | DR §3 | — |
| Region-failover runbook, recovery mode and outbox replay | DR §5 | Trip FSD TRP-BR-11 |
| Headless Aurora secondaries in the DR region at launch | Cost model §3 | ADR-0011, AWS deployment §4 |
| Cost targets per completed trip | Cost model §6 | NFR §9 |
| Nearby cars: adaptive polling (5 s, then 15 s) and its own CloudFront distribution without WAF | Cost model §2 | Capacity A9 and §3.3, RID-FR-07, ADR-0006, bffs TSD §5.4, AWS deployment, threat model TM-08/TM-15 |

## Proposed, waiting for a decision
- **Temporal Cloud vs self-hosted** at Year 1, once real action counts are known (cost model §3).
