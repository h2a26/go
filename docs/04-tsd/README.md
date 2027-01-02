# Technical Specifications (TSD / Low-Level Architecture)

| | |
|---|---|
| Status | Draft — all 12 service TSDs written; 11 built locally, with their state in §12 (trust-safety's in §13); notification not built |
| Last updated | 2027-01-02 |
| Inputs | [ADRs](../adr/README.md), [HLA](../02-hla/README.md), [FSD](../03-fsd/README.md), [NFRs](../01-requirements/nfr.md) |

A TSD says **how** one service meets its FSD rules and NFRs: API, data model, events, concurrency, failure
handling, capacity and tests. Which service calls which, and who reads which event, is in the generated
[system map](../02-hla/system-map.md), not here. Shared patterns live once in [service conventions](00-service-conventions.md); a TSD
only records where a service differs or adds detail.

## Order of work

Riskiest first: the booking path and the device connection plane, where correctness and latency are decided.

| # | TSD | Services | Status |
|---|---|---|---|
| 0 | [Service conventions](00-service-conventions.md) | all | Built (`internal/`) |
| 1 | [Trip](trip.md) | `trip` | Built, runs locally |
| 2 | [Dispatch](dispatch.md) | `dispatch` | Built, runs locally |
| 3 | [Location](location.md) | `location` | Built, runs locally |
| 4 | [Device gateway and push router](device-gateway-push-router.md) | `device-gateway`, `push-router` | Built, runs locally |
| 5 | [Pricing](pricing.md) | `pricing` | Built, runs locally |
| 6 | [Maps](maps.md) | `maps`, Valhalla pools, `tile-builder`, `traffic-builder` | `maps` built, runs locally; the builders are scripts |
| 7 | [Payments and ledger](payments-ledger.md) | `payments`, `ledger` | Built, runs locally on simulated rails |
| 8 | [Identity](identity.md) | `identity` (incl. HLA gap F14) | Built, runs locally |
| 9 | [Driver supply](driver-supply.md) | `driver-supply` | Built, runs locally |
| 10 | [BFFs](bffs.md) | `rider-bff`, `driver-bff`, `ops-bff` | Built, runs locally |
| 11 | [Notification](notification.md) | `notification` | **Not built**: a design. push-router and identity hold stand-ins |
| 12 | [Trust & safety](trust-safety.md) | `trust-safety` | Built, runs locally; what waits for notification and ratings is in its §13.1 |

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
12. Built and not built, and what is worth knowing about how it was done (kept current with the code). No diary: what
    changed and when is in git
13. Open questions
