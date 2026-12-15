# Architecture Decision Records

Format: [MADR](https://adr.github.io/madr/). Copy [template.md](template.md). Numbers are never reused;
superseded ADRs stay with status `Superseded by ADR-NNNN`.

Status lifecycle: `Proposed` → (spike, if required) → `Accepted` | `Rejected` → later `Deprecated` / `Superseded`.

## Index

| # | Title | Status | Gate before `Accepted` |
|---|---|---|---|
| [0001](0001-device-connection-plane.md) | Device connection plane: HTTP/3 device gateway, Kafka both ways (r2) | Proposed | [Spike S-01](../spikes/s01-connection-plane.md): QUIC on MY carriers, NLB QUIC passthrough, load |
| [0002](0002-maps-routing-eta-places.md) | Maps, routing, ETA and places strategy | Proposed | [Spike S-02](../spikes/s02-maps-valhalla.md): Valhalla benchmark + ETA accuracy; Google ToS review |
| [0003](0003-event-backbone-msk.md) | Event backbone: Amazon MSK, Protobuf events, outbox | Proposed | MSK availability in ap-southeast-5 (ADR-0011) |
| [0004](0004-hot-geo-state-valkey-h3.md) | Hot geo state: ElastiCache for Valkey + H3 | Proposed | [Spike S-03](../spikes/s03-geo-state-valkey.md): hot-cell load test |
| [0005](0005-internal-rpc-grpc-buf-mesh.md) | Internal RPC: gRPC + Buf; Istio ambient mTLS + client-side LB | Proposed | LB scale-out test |
| [0006](0006-external-api-bffs.md) | External APIs: per-client BFFs on Chi, OpenAPI, CloudFront/WAF/ALB | Proposed | Viewport cache load test |
| [0007](0007-transactional-storage-aurora-postgres.md) | Transactional storage: Aurora PostgreSQL, DB-per-service, PostGIS | Proposed | Failover + constraint drills |
| [0008](0008-workflow-orchestration-temporal.md) | Workflow orchestration: Temporal for money and long-running processes | Proposed | Hosting/residency decision (REG-03) |
| [0009](0009-dispatch-v1.md) | Dispatch v1: geo-partitioned owners, sequential offers, layered locking | Proposed | [Spike S-04](../spikes/s04-dispatch-simulator.md): dispatch simulator |
| [0010](0010-rust-admission-rule.md) | Rust admission rule for hot paths | Proposed | Team review |
| [0011](0011-aws-region-and-dr.md) | AWS region strategy, accounts and DR | Proposed | Service-availability check ([S-00](../spikes/s00-region-availability.md)); REG-03 review |
| [0012](0012-ledger-double-entry.md) | Ledger: double-entry, append-only, cash-trip receivable | Proposed | Finance sign-off; REG-04/05/09 positions |
| [0013](0013-identity-and-auth.md) | Identity: phone OTP, SSO for staff, token model | Proposed | Security review |
| [0014](0014-observability-trace-context-logging.md) | Observability: W3C trace context end to end, structured logging | Proposed | End-to-end trace test passing on the local stack (D8) |
| [0015](0015-local-development-docker.md) | Local-first development on Docker Compose; AWS only for measurements | Proposed | Clone-to-traced-booking in under 30 minutes on a laptop |
| [0016](0016-repositories-and-go-layout.md) | Repositories (backend, Android, iOS) and Go code layout | Proposed | Team review; CI builds only affected services |
| [0017](0017-service-identity-and-authorisation.md) | Service identity and per-RPC authorisation, locally and on the mesh | Accepted | — (mesh half applied with AWS) |
| [0018](0018-parameter-store.md) | Parameter store: versioned sets in the owning service, four-eyes, activation events | Accepted | — |
| [0019](0019-ci-cd-and-supply-chain.md) | CI/CD and supply chain | Accepted (CI); CD Proposed | AWS deployment phase for CD |
| [0020](0020-service-types-and-vehicle-catalog.md) | Service types: registry, offer, rules and car models as configuration; behaviour classes in code; pictures served (r2) | Proposed | Owner's review of revision 2; counsel on vehicle age (S3, REG-02) |

## Cross-cutting dependencies

```mermaid
flowchart LR
  A11[0011 Region/DR] --> A03[0003 MSK]
  A11 --> A07[0007 Aurora]
  A11 --> A08[0008 Temporal]
  A01[0001 Connection plane] --> A04[0004 Valkey+H3]
  A01 --> A03
  A02[0002 Maps/ETA] --> A09[0009 Dispatch]
  A04 --> A09
  A07 --> A09
  A03 --> A09
  A07 --> A12[0012 Ledger]
  A08 --> A12
  A13[0013 Identity] --> A06[0006 BFFs]
  A13 --> A01
  A05[0005 gRPC/Buf] --> A06
  A05 --> A03
```

**Critical path to acceptance:** ADR-0011 service-availability check and REG-03 legal review unblock 0003, 0007 and 0008;
spikes S-01 to S-04 unblock 0001, 0002, 0004 and 0009, and also run the 0005, 0006 and 0007 gates
([spike programme](../spikes/README.md)).
