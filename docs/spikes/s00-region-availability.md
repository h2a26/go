# S-00 — Region Service Availability (ap-southeast-5)

| | |
|---|---|
| Status | Planned |
| Gates | [ADR-0011](../adr/0011-aws-region-and-dr.md) service-availability check; indirectly ADR-0003, 0007, 0008 and the venue for S-01 and S-03 |
| Owner | Platform lead |
| Length | 1 week |

## 1. Question
Does AWS Asia Pacific (Malaysia), ap-southeast-5, offer every managed service and feature the design assumes? For
each gap, which fallback from ADR-0011 applies?

## 2. Method
For each item: check the AWS Regional Services List, then **prove it** by creating the smallest resource in the
`spike` account with Terraform (a feature is available only when it can be created and used, not when a page says
so). Record the date, the evidence (Terraform apply log or API response) and the price per unit in this region.

## 3. Checklist

| # | Service or feature | Used by | Proof | Fallback if missing |
|---|---|---|---|---|
| 1 | EKS on a currently supported Kubernetes version (standard support, not extended), Karpenter, Pod Identity | All | Cluster + node pool on Graviton | — (blocker: re-plan region) |
| 2 | **NLB UDP listener with QUIC passthrough** and connection-ID routing via the AWS Load Balancer Controller | ADR-0001 | NLB with `QUIC` listener reaching a test pod | ADR-0001 Option B (MQTT over TCP) or HTTP/2-only gateway; decided in S-01 |
| 3 | CloudFront HTTP/3, AWS WAF, CloudFront Functions + KeyValueStore, Origin Shield | ADR-0006, bffs TSD | Distribution with an ALB origin in the region | CloudFront is global; check Origin Shield location options only |
| 4 | Aurora PostgreSQL (I/O-Optimized, Global Database with headless secondary, RDS Proxy), PostGIS | ADR-0007 | Cluster with PostGIS; global cluster to ap-southeast-1 | Single-region Aurora + cross-region snapshot copy; RTO renegotiated |
| 5 | ElastiCache for Valkey, cluster mode, Multi-AZ, r7g and m7g nodes | ADR-0004 | 3-shard cluster | Redis OSS engine on ElastiCache (same API) |
| 6 | MSK provisioned with tiered storage, IAM auth, MSK Connect, MSK Replicator | ADR-0003 | 3-broker cluster; S3 sink connector | Self-managed Kafka on EKS (Strimzi) or Confluent Cloud (ADR-0003) |
| 7 | Amazon Managed Prometheus, Amazon Managed Grafana | Observability | Workspace with remote write | Self-hosted Prometheus + Thanos, Grafana on EKS |
| 8 | AWS Verified Access | Threat model §6 | Endpoint in front of an internal ALB | Pomerium on EKS |
| 9 | AWS Backup with vault lock, cross-account copy | DR doc §3 | Locked vault in a test backup account | Snapshot copy with SCP protection |
| 10 | KMS multi-Region keys (replica in ap-southeast-1), Secrets Manager replication | DR doc §2 | Key and replica | Separate keys + re-encryption runbook |
| 11 | AWS FIS (AZ power-interruption scenario) | Test strategy §6 | Experiment template | Chaos Mesh + manual subnet blocking |
| 12 | GuardDuty (EKS runtime), Security Hub, Config, CloudTrail Lake | Threat model | Enabled in the account | — (required) |
| 13 | Athena, Glue Data Catalog, S3 Object Lock, Firehose | Lake, audit, logs | Table query; locked bucket | Lake processing in ap-southeast-1 for non-PII data only (ADR-0011) |
| 14 | Temporal Cloud region options (not AWS) | ADR-0008 | Provider's region list and contract terms | Self-hosted Temporal on EKS with Aurora |
| 15 | Instance types: c7g/m7g/r7g (Graviton 3), network-optimised Graviton (c7gn) | Node pools | Launch one of each | Nearest available family; adjust cost model |
| 16 | Amazon SES (sending, configuration sets, bounce and complaint events) | Notification TSD email channel | Verified test domain; send and receive a bounce event | SES in ap-southeast-1 or another email provider behind the notification adapter; email addresses are personal data, so this goes into the REG-03 transfer list |
| 17 | ECR with cross-region replication to ap-southeast-1 | Image supply, DR doc | Push an image; replica appears | Push to both regions from CI |
| 18 | ACM public certificates in the region (for ALB and NLB TLS) | Edge, gateway | Certificate issued and attached to an ALB | — (required; CloudFront uses us-east-1 certificates anyway) |

## 4. Pass / fail
- **Pass:** items 1, 2, 4, 5, 6, 12 and 18 available; others available or with an accepted fallback.
- **Fail:** item 1 or 18 missing (region not viable), or more than two of items 2, 4, 5, 6 missing. ADR-0011 is then
  reopened (primary in ap-southeast-1 with a Malaysian data-residency plan from counsel).

## 5. Outputs
- Completed checklist with evidence, attached to ADR-0011.
- Region price sheet replacing the "+10% allowance" in the [cost model](../05-cross-cutting/cost-model.md) §1.
- Decision on where S-01 and S-03 run (ap-southeast-5 if items 2 and 5 pass).
