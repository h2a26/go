# Non-Functional Requirements

| | |
|---|---|
| Status | Draft |
| Last updated | 2026-12-15 |

Targets apply at the Year 3 design point in the [capacity model](capacity-model.md). Latencies are measured
server-side at the BFF/gateway unless stated otherwise.

## 1. Availability

| Path | SLO (monthly) | Error budget | Notes |
|---|---|---|---|
| **Booking path** (quote → book → dispatch → assignment) | 99.95% | ~22 min | Revenue-critical; multi-AZ, no single-AZ dependency |
| **Active trip path** (tracking, start/end, fare finalisation) | 99.95% | ~22 min | Must degrade gracefully: trip completes even if tracking is degraded |
| Payments capture | 99.9% | ~44 min | Async with retries; a PSP outage must not block trip completion |
| Driver onboarding, ops console, reports | 99.5% | ~3.6 h | |

**Degradation rules (must hold during partial outages):**
- Valhalla down → dispatch falls back to straight-line distance × city speed factor; quotes show "estimated" range.
- Places provider down → saved places, recent places and pickup-point DB still work.
- PSP down → trips complete; charge retried later; rider can be switched to cash for subsequent trips.
- Kafka is **tier-0** for the booking path (ADR-0001 r2, ADR-0003). If it degrades, apps keep buffering location
  points (no trace loss), drivers with pings older than 15 s drop out of dispatch, and a break-glass flag lets the
  device gateway write pings straight to Valkey. The flag is rehearsed in quarterly game days.

## 2. Latency

| Operation | p50 | p99 |
|---|---|---|
| Quote (incl. route + ETA + price) | 120 ms | 300 ms |
| Nearby drivers query (internal, k-ring) | 2 ms | 10 ms |
| Viewport snapshot (edge cache hit) | 20 ms | 80 ms |
| Book trip (accepted, before dispatch) | 80 ms | 250 ms |
| Dispatch decision (request → first offer sent) | 500 ms | 2 s |
| Offer delivery to driver device (server → device, good network) | 300 ms | 1.5 s |
| **Location freshness** (device GPS fix → visible in geo index) | 1 s | 3 s |
| Trip-tracking update to rider device | 1 s | 3 s |
| Fare finalisation after trip end (incl. map matching) | 1 s | 5 s |

## 3. Correctness invariants (non-negotiable, tested continuously)

1. A driver has **at most one active assignment** at any time (no double booking).
2. A trip state transition is applied **exactly once**; illegal transitions are rejected.
3. Every ledger transaction **balances to zero**; ledger entries are append-only.
4. A rider is charged **at most once** per trip (idempotent capture keyed by trip ID).
5. The billed fare is derived from the **immutable quote** + map-matched actuals per published rules, and is reproducible from stored inputs.
6. Location pings are processed in per-driver order; out-of-order/old pings (by sequence number) never overwrite newer state.

How the local build checks each one (2026-12-15). These are tests on the local stack, run by `make test` and
`make test-integration`; the continuous checks in production (alarms on a broken invariant) are not built.

| # | Checked by |
|---|---|
| 1 | Driver state compare-and-set in `internal/driverstate`; `TestConcurrentAcceptsAssignOnce` (dispatch) |
| 2 | `TestStateMachineProperties` (trip, property-based); `TestCreateTripRetriesBookOnce` |
| 3 | `TestPostingIsIdempotentBalancedAndOrderFree`, `TestEntriesAreInsertOnlyAndBalanced` (ledger); the ledger identity property in pricing |
| 4 | `TestCardTripIsHeldThenCaptured` (one authorisation, one capture); `TestFailedCaptureBlocksUntilPaid` |
| 5 | Every quote records its parameter version (`pricing@/vN`, [ADR-0018](../adr/0018-parameter-store.md)) and `FinalizeFare` reads that version back, so a fare can be recomputed from stored inputs; pricing integration tests |
| 6 | `TestPingReplayNeverMovesBackwards` (`internal/driverstate`) |

## 4. Durability and recovery

| Data | RPO | RTO |
|---|---|---|
| Ledger, payments, trips | 0 (synchronous multi-AZ) | 15 min (AZ loss: < 1 min failover) |
| Driver/rider accounts | 0 | 15 min |
| Hot location state (Valkey) | Rebuildable from live pings within ~10 s | 1 min |
| Analytics/data lake | 1 h | 24 h |
| **Region loss** (ap-southeast-5) | Ledger/trips ≤ 5 min (cross-region replica) | 4 h (warm standby in ap-southeast-1, subject to REG-03) |

## 5. Scalability

- All stateless services scale horizontally; no service requires vertical scaling to reach the headroom target.
- Geo-partitioned components (dispatch, surge) scale by adding regions/partitions without code change.
- Adding a city is configuration (zones, tiers, pricing, Valhalla tiles already national) — not a deployment.

## 6. Security and privacy

- mTLS service-to-service; TLS 1.2+ at the edge; short-lived JWTs (≤ 15 min) with refresh rotation. During a
  declared identity outage, verifiers may accept expired tokens for a bounded grace period on non-sensitive operations
  only ([identity TSD](../04-tsd/identity.md) §5.8).
- PII classification: **P0** (IC numbers, documents, bank accounts) field-level encrypted with KMS; **P1** (phone, name, precise location history) access-logged; **P2** (aggregates) open internally.
- Rider and driver phone numbers masked in calls/chat.
- Precise location history retained ≤ policy period (to be set with REG-03), then aggregated/deleted.
- All ops-console actions audited (who, what, before/after, reason).
- OWASP ASVS L2 for external APIs; STRIDE threat model per service in the [threat model](../05-cross-cutting/threat-model.md).

## 7. Observability and operability

Decided in [ADR-0014](../adr/0014-observability-trace-context-logging.md); these are the requirements it must meet.

**Traceability (end to end)**

| # | Requirement | Target |
|---|---|---|
| OBS-1 | Every inbound HTTP request, device call, gRPC call, Kafka record, device push frame and Temporal workflow carries a W3C `traceparent` | 100%; a hop that drops it fails the end-to-end trace test |
| OBS-2 | The booking flow (rider books → dispatch → offer → driver accepts → rider notified) is one trace | Every sampled booking trace contains rider-bff, trip, outbox relay, dispatch, push-router, device-gateway and driver-bff spans |
| OBS-3 | A whole trip can be followed after the fact | Every log line about a trip carries `trip_id`; the trip event log stores the `trace_id` of each transition |
| OBS-4 | Clients can quote a trace | Every API response carries the trace ID (`traceresponse` header; `trace_id` in every error body) |

**Logging**

| # | Requirement | Target |
|---|---|---|
| OBS-5 | Structured JSON logs with a fixed schema: `ts`, `level`, `msg`, `service`, `version`, `env`, `trace_id`, `span_id`, plus domain IDs | 100% of lines written while handling a request or event carry `trace_id` and `span_id` |
| OBS-6 | Logs are searchable by `trace_id`, `trip_id`, `driver_id`, `rider_id` and `request_id` | Within 60 s of being written (p99) in AWS; 5 s locally |
| OBS-7 | Retention | Logs 14 days searchable, 1 year archived; traces 14 days; audit per policy (separate pipeline) |
| OBS-8 | No PII in logs or traces (names, phone numbers, emails, IC numbers, tokens, OTPs, card data, chat text, exact coordinates) | 0 hits in the daily log scan |
| OBS-9 | Errors are logged once, where handled, with the wrapped error chain | Enforced by review and linters (ADR-0014 D5) |

**Operations**
- OpenTelemetry traces, metrics and logs from the first commit of every service, locally included
  ([ADR-0015](../adr/0015-local-development-docker.md)).
- Every service publishes SLIs matching this document; alerting on error-budget burn rate, not raw thresholds.
- Zero-downtime deploys; progressive delivery (canary) for booking-path services.
- Feature flags per city and tier.

## 8. Mobile constraints

- Apps must survive 30 s connectivity loss (tunnels, lifts, basements) without losing an active offer or trip state.
- Driver app battery: ≤ 8%/hour on a mid-range Android device while online (validated in ADR-0001 spike).
- Mobile data: ≤ 5 MB/hour for an online driver excluding map tiles.

## 9. Cost

- Infrastructure cost target: tracked as **cost per completed trip** — ≤ RM 0.08 at launch, ≤ RM 0.03 at Year 1,
  ≤ RM 0.02 at Year 3; vendor APIs (excluding payment fees) ≤ RM 0.15 / 0.12 / 0.10 ([cost model](../05-cross-cutting/cost-model.md) §6).
- Third-party maps (Places, SDK) tracked per trip and alerted on anomalies.
