# Technical Specifications (TSD / Low-Level Architecture)

| | |
|---|---|
| Status | Draft — all 12 service TSDs written; 11 built locally and kept to as-built in their §12 (trust-safety's in §13); notification not built |
| Last updated | 2026-12-18 |
| Inputs | [ADRs](../adr/README.md), [HLA](../02-hla/README.md), [FSD](../03-fsd/README.md), [NFRs](../01-requirements/nfr.md) |

A TSD says **how** one service meets its FSD rules and NFRs: API, data model, events, concurrency, failure
handling, capacity and tests. Shared patterns live once in [service conventions](00-service-conventions.md); a TSD
only records where a service differs or adds detail.

## Order of work

Riskiest first: the booking path and the device connection plane, where correctness and latency are decided.

| # | TSD | Services | Status (2026-12-18) |
|---|---|---|---|
| 0 | [Service conventions](00-service-conventions.md) | all | Draft; the platform kit is built |
| 1 | [Trip](trip.md) | `trip` | Draft; built locally (§12) |
| 2 | [Dispatch](dispatch.md) | `dispatch` | Draft; built locally (§12) |
| 3 | [Location](location.md) | `location` | Draft; built locally (§12) |
| 4 | [Device gateway and push router](device-gateway-push-router.md) | `device-gateway`, `push-router` | Draft; built locally (§12) |
| 5 | [Pricing](pricing.md) | `pricing` | Draft; built locally (§12) |
| 6 | [Maps](maps.md) | `maps`, Valhalla pools, `tile-builder`, `traffic-builder` | Draft; `maps` built locally (§12); the builders not |
| 7 | [Payments and ledger](payments-ledger.md) | `payments`, `ledger` | Draft; built locally: phase 1, slice A, and the engine on simulated rails, slices E1–E4 (§12) |
| 8 | [Identity](identity.md) | `identity` (incl. HLA gap F14) | Draft; built locally (§12) |
| 9 | [Driver supply](driver-supply.md) | `driver-supply` | Draft; built locally (§12) |
| 10 | [BFFs](bffs.md) | `rider-bff`, `driver-bff`, `ops-bff` | Draft; built locally (§12) |
| 11 | [Notification](notification.md) | `notification` | Draft; not built (stand-ins in push-router and identity); readiness in §13 |
| 12 | [Trust & safety](trust-safety.md) | `trust-safety` | Draft; T1 (cases and SOS), T2 (evidence and retention), T3 (ride check), T4 (reports and blocks), T5a (integrity) and T5b (cross-service fraud) built locally, §13.3, §13.5, §13.7, §13.9, §13.11, §13.13; `ts-pay` (chargeback signals) is next now that payments emits them |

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
12. Implementation status: what is built, deviations from the sections above, what is not built (kept current with
    the code; the FSD index and `status.md` summarise it)
12. Open questions
