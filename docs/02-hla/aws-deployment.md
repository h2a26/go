# AWS Deployment Topology

| | |
|---|---|
| Status | Draft — depends on the ADR-0011 service-availability check for ap-southeast-5 |
| Refs | ADR-0001, 0003, 0004, 0005, 0006, 0007, 0008, 0011; NFR §1, §4 |

## 1. Accounts (AWS Organizations + Control Tower)

| Account | Contents |
|---|---|
| `management` | Organizations, billing, SCPs |
| `security` | GuardDuty, Security Hub, IAM Access Analyzer delegated admin |
| `log-archive` | CloudTrail org trail, VPC flow logs, ALB/NLB/CloudFront logs (immutable, Object Lock) |
| `shared-services` | ECR (replicated to DR region), CI runners, tile-builder, artifact buckets |
| `network` | Transit Gateway, Route 53 hosted zones, egress inspection if required |
| `prod`, `staging`, `dev` | Workloads, one EKS cluster + data stores each |
| `prod-dr` | Pilot-light resources in ap-southeast-1 (ADR-0011) |

SCPs: allow only ap-southeast-5 and ap-southeast-1; deny disabling CloudTrail/GuardDuty; deny unencrypted storage.

## 2. Production in ap-southeast-5

```mermaid
flowchart TB
  Users(["Phones and ops browsers"])
  R53["Route 53"]
  CF["CloudFront + WAF<br/>HTTP/3"]
  Users --> R53
  Users --> CF

  subgraph VPC["prod VPC - 3 AZs"]
    subgraph Public["Public subnets"]
      ALB["ALB<br/>BFF origin, CloudFront-only"]
      NLB["NLB<br/>UDP 443 QUIC passthrough<br/>TCP 443 HTTP/2 fallback"]
      NAT["NAT GW x3"]
    end
    subgraph Private["Private subnets"]
      subgraph EKS["EKS cluster - Istio ambient, Karpenter"]
        NPE["Pool: edge<br/>device-gateway, push-router<br/>network-optimised Graviton"]
        NPG["Pool: general<br/>BFFs and domain services<br/>Graviton"]
        NPV["Pool: valhalla<br/>routing and matching pools<br/>compute-optimised"]
        NPS["Pool: system<br/>Istio, OTel collectors,<br/>ArgoCD, Temporal workers"]
      end
    end
    subgraph DataSubnets["Data subnets"]
      MSK[("MSK<br/>3 brokers, 1 per AZ")]
      VKG[("valkey-geo<br/>3 shards x 1 replica")]
      VKE[("valkey-edge<br/>3 shards x 1 replica")]
      AUR[("Aurora PostgreSQL<br/>trip, ledger, accounts, platform<br/>writer + reader per cluster")]
      PROXY["RDS Proxy<br/>trip, ledger"]
    end
    VPCE["VPC endpoints<br/>S3, ECR, KMS, STS,<br/>Secrets Manager, CloudWatch"]
  end

  S3[("S3: lake Iceberg, documents,<br/>tiles, trace archive")]
  TMP["Temporal Cloud<br/>or self-hosted on EKS"]
  EXT["Third parties<br/>Google, PSP, SMS, FCM/APNs, KYC, LHDN"]

  R53 --> NLB
  CF --> ALB --> NPG
  NLB --> NPE
  NPE & NPG --> MSK & VKG & VKE
  NPG --> PROXY --> AUR
  NPG --> AUR
  NPG & NPV --> VPCE --> S3
  NPG --> NAT --> EXT
  NPG --> TMP
```

### EKS node pools (Karpenter)

| Pool | Workloads | Instance shape (to size in spikes) | Notes |
|---|---|---|---|
| `edge` | device-gateway, push-router | Network-optimised Graviton | QUIC is CPU-heavy per byte (ADR-0001); pods get `AWS_LBC_QUIC_SERVER_ID` from the AWS Load Balancer Controller |
| `general` | 3 BFFs, 11 domain services, traffic-builder | General-purpose Graviton | Go cross-compiles to arm64; topology spread across 3 AZs; PodDisruptionBudgets |
| `valhalla` | routing pool, matching pool | Compute-optimised; arm64 if Valhalla image validated in S-02, else x86 | Tile version baked into the image or synced from S3 at start |
| `system` | Istio ztunnel/istiod, OTel, ArgoCD, Temporal workers | General-purpose | Never scaled to zero |

### Edge specifics
- **CloudFront** → ALB only; the ALB security group accepts only the CloudFront origin-facing prefix list, plus a
  secret origin header. HTTP/3 enabled for viewers. `nearby-vehicles` has its own distribution without WAF, cached ~3 s by H3 cell, with
  a CloudFront Function admitting only served cells (ADR-0006, bffs TSD §5.4).
- **NLB** listeners: `UDP 443` with QUIC passthrough (connection-ID routing to gateway pods) and `TCP 443` for HTTP/2
  fallback; TLS terminates in the gateway pods (cert-manager). Deregistration delay tuned with gateway drain.
- **Egress** to third parties via NAT gateways per AZ; stable egress IPs given to PSP/bank allowlists.

### Data tier
| Component | Configuration | Failure behaviour |
|---|---|---|
| MSK | 3 brokers across 3 AZs, RF 3, `min.insync.replicas=2`, tiered storage, IAM auth, TLS | Survives one AZ; tier-0 |
| valkey-geo / valkey-edge | Cluster mode, 3 shards × 1 replica, Multi-AZ auto-failover, no persistence | Shard failover < 30 s; geo state rebuilt by pings/replay |
| Aurora × 4 | Writer + ≥ 1 reader in different AZs, I/O-Optimized, PITR 35 days, per-cluster KMS key | Failover < 60 s; RDS Proxy shortens client impact |
| S3 | Versioning, SSE-KMS, Object Lock for audit buckets, replication to DR | — |

## 3. Delivery and operations
- **Terraform** for AWS resources (per account/env state, plan on PR, apply from CI).
- **ArgoCD** (GitOps) for Kubernetes manifests; progressive delivery (canary) for booking-path services.
- **Images** built once, signed, promoted dev → staging → prod; ECR replicated to the DR region.
- **Observability:** OpenTelemetry collectors → Amazon Managed Prometheus/Grafana (or self-hosted if unavailable in
  region, ADR-0011) + tracing backend; logs to CloudWatch/S3 with PII scrubbing at the collector.
- **Secrets:** Secrets Manager + External Secrets Operator; KMS keys per data domain; multi-Region keys for every
  domain with field-level encryption, so the DR region can decrypt (DR doc §2).
- **Cluster hardening:** Bottlerocket nodes; Pod Security Standards `restricted`; images signed with cosign and
  verified at admission (Kyverno); GuardDuty EKS Runtime Monitoring; per-service IAM roles (threat model B2, B5).

## 4. Disaster recovery (ap-southeast-1)

| Stage | Replicated continuously | Created on failover |
|---|---|---|
| Launch — pilot light | Aurora Global Database **headless** secondaries (`trip`, `ledger`, `accounts`, `platform`; storage only, writer added on failover), S3 replication, ECR images, Valhalla tiles | Aurora writers, EKS node pools, MSK, Valkey, NLB/CloudFront origin switch |
| Year 1 — warm standby | Above + minimal EKS running all services, MSK with domain-topic replication | Scale-up only |

Not replicated by design: telemetry topics and Valkey (rebuilt from live pings). The runbook, recovery mode and
rehearsals are in the [DR doc](../05-cross-cutting/dr-resilience.md). Region failover is a human
decision with a runbook (ADR-0011). Cross-border replication is subject to the REG-03 review.

## 5. Environments

| Env | Purpose | Shape |
|---|---|---|
| `dev` | Integration of feature branches | Single-AZ data stores, smallest sizes, synthetic drivers |
| `staging` | Release candidate, load and chaos tests | Prod topology at reduced size, 3 AZs, synthetic KL fleet simulator |
| `prod` | Production | As above |
