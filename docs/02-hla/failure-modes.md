# Failure-Mode Walkthrough

Verification step for the HLA: every flow must have defined behaviour when a dependency fails. Each row becomes a
chaos or game-day test in staging (Phase 5 test strategy).

| # | Failure | Detection | Behaviour | User impact | Recovery | Refs |
|---|---|---|---|---|---|---|
| F1 | Driver loses connection mid-offer | No ack in 2 s | Inbox + FCM/APNs wake-up; replay on reconnect; `Sync()` | Offer kept until expiry; otherwise next driver | Automatic | [Flow 4](flows/04-connection-loss-mid-offer.md), ADR-0001 |
| F2 | Dispatch pod crashes with jobs in flight | Kafka group rebalance | New owner rebuilds open jobs from Trip (`SEARCHING`); in-flight offer locks expire by TTL; `AcceptOffer` works on any pod (DB-validated) | Up to ~10–15 s extra wait for jobs in that region | Automatic | ADR-0009 §5 |
| F3 | `valkey-geo` shard failover | Client errors, ElastiCache event | Nearby queries for that shard retry; drivers on it are invisible < 30 s; **state reconciler** in `location` restores missing `drv:{id}.state` from Trip (active assignment) and driver-supply (online intent) | Slightly longer dispatch; no double booking (Postgres L2) | Automatic | ADR-0004, ADR-0009 L2 |
| F4 | One MSK broker lost | Broker metrics | Leaders move; producers retry (idempotent); no acknowledged loss | None visible | Automatic | ADR-0003 |
| F5 | MSK fully unavailable | Produce errors, freshness SLO burn | Apps buffer pings; drivers drop out of dispatch after 15 s stale; break-glass flag sends pings straight to Valkey; device-bound messages wait | New bookings degrade; active trips continue (trip actions use BFF → Trip DB) | Incident; replay on recovery | ADR-0001, ADR-0003, NFR §1 |
| F6 | Geo indexer consumer lag | Lag metric, freshness SLO | Autoscale consumers up to partition count (48); stale drivers excluded | Fewer candidates for a short time | Automatic | ADR-0004 |
| F7 | Push-router lag | Delivery latency p99 > 1.5 s | Autoscale; offers keep server-side expiry, so late delivery shortens driver's decision time | Missed offers increase | Automatic + alert | ADR-0001 |
| F8 | Valhalla routing pool down | Health checks, error rate | Dispatch ranks by haversine × city speed factor; quotes returned as ranges flagged "estimated"; fare finalisation queued | Less accurate ETAs; fares finalised later | Automatic | ADR-0002 D6, NFR §1 |
| F9 | Place search (Photon) down | Adapter error rate | Saved/recent places, pickup-point DB, drop-a-pin | Search quality drops | Automatic | ADR-0022 D3 |
| F10 | PSP timeout or outage | Temporal activity failures | Trips complete; capture retried with idempotency key; after the retry schedule a rider with a failed charge must settle it before booking again (PAY-BR-05) | Delayed charge; never double charge | Automatic retries | ADR-0008, NFR §3 inv. 4 |
| F11 | Aurora `trip` writer failover | Connection errors | BFF returns retryable error; app retries with same idempotency key; RDS Proxy shortens impact | Booking fails for < 60 s, then succeeds exactly once | Automatic | ADR-0007 |
| F12 | Ledger consumer down | Lag on `trip.trip.lifecycle.v1` | Postings queue in Kafka; payout workflow waits for ledger watermark to pass cut-off | None for trips; payouts may slip | Automatic | ADR-0012 |
| F13 | Temporal unavailable | Worker/connection errors | Captures, payouts, e-invoices pause; workflows resume where they stopped | Delays only | Automatic on recovery | ADR-0008 |
| F14 | Identity service down | Refresh error rate | Tokens verified locally (JWKS mirrored in S3); apps keep sessions on `UNAVAILABLE`; alarm turns on incident grace so expired tokens are accepted for non-sensitive operations up to 2 h | No sign-outs; new sign-ins and sensitive changes unavailable | Automatic grace + incident | ADR-0013, [identity TSD](../04-tsd/identity.md) §5.8 |
| F15 | One AZ lost | AWS health, multi-service alarms | All tiers multi-AZ; each AZ sized for 50% of peak so two AZs carry 100%; gateway clients reconnect to surviving pods | Brief reconnects; booking SLO held | Automatic | ADR-0011, NFR §1 |
| F16 | Region lost | Multi-signal | Human decision to fail over per runbook | Multi-hour outage at launch (pilot light) | Runbook | ADR-0011, NFR §4 |
| F17 | UDP blocked on a network | QUIC handshake failure | App falls back to HTTP/2 over TCP | None visible | Automatic | ADR-0001 |
| F18 | Duplicate events (at-least-once) | — (by design) | Consumers idempotent by event ID or business key; ledger by `external_ref` | None | — | ADR-0003, ADR-0012 |
| F19 | Pricing unreachable by the readers of the service type registry | RPC errors on the 30 s poll (warning log) | driver-supply and location keep the last registry read, or the launch registry at a cold start; a type added meanwhile is skipped | None for existing types; a new type starts a little late | Automatic on the next poll | ADR-0020 r2, SVC-BR-09 |
| F20 | A bad parameter version is proposed | Validator at propose and approve | Refused before it activates; a stored version naming a type unknown to the registry still loads and the type is skipped | None | Fix the proposal | ADR-0018, ADR-0020 r2 |
| F21 | Pricing or trip unreachable during a refund request | RPC error in `RequestRefund` | The request is stored and goes to the agent queue instead of the automatic fare review | The rider waits for an agent | Agent decides; automatic path back when pricing is | [Flow 5](flows/05-refund-and-voucher.md), PAY-BR-14 |
| F22 | PSP refund fails or times out | Workflow activity error | Retried by the refund workflow with the same key `refund:{id}`; at most one refund reaches the card | Refund arrives later | Automatic; agent alert after the retries | [Flow 5](flows/05-refund-and-voucher.md), PAY-BR-03 |

## Gaps found by this walkthrough (to resolve in TSDs)

1. ~~**State reconciler (F3)**~~ — **resolved** in the [location TSD](../04-tsd/location.md) §5.5: drivers sit in `unknown` (never dispatched) until state is restored from trip and driver-supply.
2. ~~**Identity outage (F14)**~~ — **resolved** in the [identity TSD](../04-tsd/identity.md) §5.8: identity at 99.95%, apps
   keep sessions on `UNAVAILABLE`, and an AppConfig flag lets verifiers accept expired tokens for non-sensitive
   operations for up to 2 h.
3. ~~**Offer expiry vs. late delivery (F7)**~~ — **resolved** in [DSP-BR-03](../03-fsd/03-dispatch.md): 15 s from delivery, hard cap 20 s from creation.
4. ~~**Fare finalisation backlog (F8)**~~ — **resolved** in [TRP-BR-09/10](../03-fsd/01-trip-lifecycle.md): up to 15 min pending, then upfront fare and a review flag.
