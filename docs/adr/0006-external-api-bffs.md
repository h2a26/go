# ADR-0006: External APIs — per-client BFFs on Chi, OpenAPI spec-first, AWS edge

| | |
|---|---|
| Status | **Proposed** |
| Date | 2026-12-02 |
| Deciders | Principal Architect, Mobile lead, Platform lead |
| Related | ADR-0001 (device connection plane), ADR-0004 (viewport), ADR-0005, ADR-0013 (identity), capacity §3.3, NFR §2, §6 |

## Context and problem statement

Three client families — rider app, driver app, ops console — need request/response APIs. Peak edge load is
dominated by the viewport endpoint (~20k req/s with adaptive polling, mostly cacheable); quotes ~500/s; bookings ~50/s.
Mobile apps live in the field for months, so APIs must evolve without breaking old app versions.

## Decision drivers
1. Decouple mobile contracts from internal service shapes.
2. Latency and cost at 20–40k req/s.
3. Safe retries over flaky networks (idempotency).
4. Strong edge security (WAF, rate limits, bot/fraud controls).

## Considered options

| Option | Verdict |
|---|---|
| **Hand-written BFFs per client (Go + Chi), OpenAPI spec-first, behind CloudFront + WAF + ALB** | **Chosen** |
| Single public API for all clients | Becomes a lowest-common-denominator API; ops and driver concerns leak into rider API |
| grpc-gateway / Connect exposing internal protos | Couples app releases to internal refactors |
| GraphQL | Flexible, but caching, cost control and N+1 at our edge load add risk without clear benefit for 3 known clients |
| Amazon API Gateway (REST/HTTP) | Per-request pricing at 20–40k req/s is expensive; ALB + WAF covers what we need |

## Decision

### Services
- `rider-bff`, `driver-bff`, `ops-bff`: stateless Go services using **Chi** on `net/http`.
- BFFs **orchestrate and shape**; they own no business data. Business rules stay in domain services (gRPC, ADR-0005).

### Contracts
- **OpenAPI 3.x spec-first**, one spec per BFF in the repo; Go server interfaces generated with **oapi-codegen**
  (strict server, chi adapter); mobile clients generated from the same spec.
- Versioning: `/v1/...`; only additive changes within a major. Breaking changes → new endpoint/version, old kept
  until app adoption telemetry shows < 1% usage.
- Every request carries `X-App-Version` and `X-Platform`; BFF enforces a per-platform **minimum supported version**
  (forced-upgrade response) configurable without deploys.
- *Added 2026-12-20:* **the minimum version stops new work, never a trip under way.** An outdated app is refused when
  it signs in, asks for a quote, books, goes online or accepts an offer. It can still refresh its session, follow,
  finish or cancel a trip, go offline and sign out (`Policy.TripInProgress`, [BFF TSD](../04-tsd/bffs.md) §3).

### Edge topology
`Client → CloudFront (+ AWS WAF, Shield Standard) → ALB (multi-AZ) → BFF pods (EKS)`
- CloudFront caches `GET /v1/nearby-vehicles?cell={h3_res8}&tier=…` for ~3 s (capacity §3.3). Clients send the
  **cell ID, not raw coordinates**, so the cache key is shared and precise location isn't logged at the edge.
- *Refined by the [cost model](../05-cross-cutting/cost-model.md) §2:* this one path has its **own CloudFront
  distribution without WAF**, because CloudFront and WAF both charge per request and this path is ~90% of them.
  A CloudFront Function admits only served cells and valid tiers (BFF TSD §5.4). Every other path keeps the
  `CloudFront + WAF → ALB` topology above.
- **HTTP/3 on for viewers** in CloudFront. Apps use Cronet (Android) and URLSession (iOS), which negotiate HTTP/3
  automatically and fall back to HTTP/2 where UDP is blocked. CloudFront to ALB stays on HTTP/1.1 or HTTP/2 over the
  AWS network, which isn't lossy, so it doesn't need QUIC.
- Long-lived device connections use their own NLB path with QUIC passthrough (ADR-0001), not this stack.

### Cross-cutting middleware (shared library)
- **AuthN**: verify JWT access tokens locally via JWKS (ADR-0013); no per-request call to Identity.
- **Idempotency**: `Idempotency-Key` header required on all mutating endpoints; key + request hash + response stored
  (Valkey 24 h, Postgres for payment-related endpoints); replays return the original response; same key with a
  different body → `422`. *Refined in the [BFF TSD](../04-tsd/bffs.md) §5.2: the key is passed down as the domain
  `request_id`, and money and booking services keep it in their own idempotency table, so BFFs stay stateless.*
- **Rate limiting**: per user, per device, per IP, token-bucket in Valkey; stricter on OTP and booking endpoints.
- **Request deadlines** set at the BFF from the NFR budget and propagated downstream.
- Errors: RFC 9457 Problem Details JSON with stable `type` codes the apps can switch on.
- Observability: OpenTelemetry server spans; `traceparent` accepted from apps for end-to-end traces.

## Consequences
**Positive** — each app gets an API shaped for its screens; internal refactors don't ship to phones; cheap edge at scale.
**Negative / risks** — three BFFs to maintain (mitigated by shared middleware); spec discipline needed (CI fails if
generated code is stale or spec is invalid).

## Validation
- Load: 2× viewport peak (40k req/s, the same as every rider polling every 5 s) with CloudFront cache hit ratio
  > 95% and origin p99 < 80 ms.
- Retry drill: replay 1,000 booking requests with the same idempotency keys → exactly one trip each.
- Old-app drill: app at min-version − 1 receives the forced-upgrade response, not a crash, and an app
  that becomes outdated during a trip finishes it.
