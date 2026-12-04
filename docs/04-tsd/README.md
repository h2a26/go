# Technical Specifications (TSD / Low-Level Architecture)

| | |
|---|---|
| Status | Draft — all 12 service TSDs written; Phase 5 cross-cutting docs drafted; Phase 6 spike plans written, to be run |
| Last updated | 2026-12-03 |
| Inputs | [ADRs](../adr/README.md), [HLA](../02-hla/README.md), [FSD](../03-fsd/README.md), [NFRs](../01-requirements/nfr.md) |

A TSD says **how** one service meets its FSD rules and NFRs: API, data model, events, concurrency, failure
handling, capacity and tests. Shared patterns live once in [service conventions](00-service-conventions.md); a TSD
only records where a service differs or adds detail.

## Order of work

Riskiest first: the booking path and the device connection plane, where correctness and latency are decided.

| # | TSD | Services | Status |
|---|---|---|---|
| 0 | [Service conventions](00-service-conventions.md) | all | Draft |
| 1 | [Trip](trip.md) | `trip` | Draft |
| 2 | [Dispatch](dispatch.md) | `dispatch` | Draft |
| 3 | [Location](location.md) | `location` | Draft |
| 4 | [Device gateway and push router](device-gateway-push-router.md) | `device-gateway`, `push-router` | Draft |
| 5 | [Pricing](pricing.md) | `pricing` | Draft |
| 6 | [Maps](maps.md) | `maps`, Valhalla pools, `tile-builder`, `traffic-builder` | Draft |
| 7 | [Payments and ledger](payments-ledger.md) | `payments`, `ledger` | Draft |
| 8 | [Identity](identity.md) | `identity` (incl. HLA gap F14) | Draft |
| 9 | [Driver supply](driver-supply.md) | `driver-supply` | Draft |
| 10 | [BFFs](bffs.md) | `rider-bff`, `driver-bff`, `ops-bff` | Draft |
| 11 | [Notification](notification.md) | `notification` | Draft |
| 12 | [Trust & safety](trust-safety.md) | `trust-safety` | Draft |

## TSD template (sections every service TSD has)

1. Responsibilities and non-responsibilities
2. API (gRPC / Connect / REST) with key messages
3. Data model (DDL sketch) and Valkey keys
4. Events produced and consumed
5. Key algorithms and concurrency (with the invariant each protects)
6. Failure modes and degradation
7. SLOs, capacity and scaling
8. Configuration (FSD parameters it owns)
9. Observability (metrics, traces, logs, alerts)
10. Security and privacy
11. Testing strategy specific to the service
12. Open questions
