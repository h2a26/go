# C4 Level 2 — Containers

Deployables, data stores and how they communicate. Service responsibilities are in the
[service catalog](README.md#service-catalog).

## Container diagram

```mermaid
flowchart LR
  subgraph Apps
    RA["Rider app<br/>iOS / Android"]
    DA["Driver app<br/>iOS / Android"]
    OC["Ops console<br/>web"]
  end

  subgraph EdgeTier["Edge"]
    CF["CloudFront + WAF<br/>HTTP/3 to viewers"]
    ALB["ALB"]
    NLB["NLB<br/>QUIC passthrough + TCP 443"]
    RB["rider-bff"]
    DB["driver-bff"]
    OB["ops-bff"]
    GW["device-gateway"]
    PR["push-router"]
  end

  subgraph Domain["Domain services - gRPC over HTTP/2, Istio ambient mTLS"]
    ID["identity"]
    DS["driver-supply"]
    LOC["location<br/>geo indexer, nearby, viewport,<br/>traces, tracking fan-out"]
    MAPS["maps<br/>route, ETA, matrix, match,<br/>places, zones, pickup points"]
    PRC["pricing<br/>quotes, surge, tolls, promos"]
    DSP["dispatch"]
    TRP["trip"]
    PAY["payments"]
    LED["ledger"]
    NOT["notification"]
    TS["trust-safety"]
  end

  subgraph Stores["Data stores and platform"]
    K[("MSK")]
    VG[("valkey-geo")]
    VE[("valkey-edge")]
    PGT[("Aurora trip")]
    PGL[("Aurora ledger")]
    PGA[("Aurora accounts")]
    PGP[("Aurora platform")]
    VR["Valhalla routing pool"]
    VM["Valhalla matching pool"]
    TMP["Temporal"]
    S3[("S3: lake, documents, tiles")]
  end

  RA & DA & OC -- "HTTPS h3/h2" --> CF --> ALB --> RB & DB & OB
  RA & DA <-->|"Connect over h3/h2"| NLB <--> GW
  GW -- "pings" --> K
  K -- "device.outbound" --> PR -- "gRPC Deliver" --> GW
  GW & PR --- VE

  RB --> ID & MAPS & PRC & TRP & PAY & LOC
  DB --> ID & DS & DSP & TRP & PAY
  OB --> DS & TRP & PAY & LED & PRC & MAPS & TS

  K --> LOC
  LOC --- VG
  PRC --> MAPS & LOC
  PRC --- VG
  DSP --> LOC & MAPS & TRP
  DSP --- VG
  MAPS --> VR & VM
  MAPS --- PGP

  ID --- PGA
  DS --- PGA
  TRP --- PGT
  DSP --- PGT
  PAY --- PGL
  LED --- PGL
  PAY & LED & DS --- TMP

  TRP & DSP & PAY & LED & DS & PRC & TS -- "outbox events" --> K
  K --> TRP & DSP & PAY & LED & NOT & TS & PRC
  K --> S3
  PR --> NOT
```

Arrows into Kafka are produces; arrows out of Kafka are consumer groups. Lines to stores (`---`) are ownership.

## Communication styles

| Style | Used for | Protocol | Rules |
|---|---|---|---|
| App → BFF | Request/response (search, quote, book, trip actions, accept offer) | HTTPS via CloudFront (HTTP/3, HTTP/2 fallback), JSON per OpenAPI | Idempotency key on every mutation; deadlines from NFR budgets (ADR-0006) |
| App ↔ device gateway | Pings up; offers, trip events, tracking down | Connect protocol, Protobuf, HTTP/3 (HTTP/2 fallback) | `Sync()` on every reconnect; messages are hints, state is truth (ADR-0001) |
| Service → service | Queries and commands on the request path | gRPC over HTTP/2, mTLS (ztunnel), client-side round robin | Downward only; deadlines mandatory; retries only for idempotent methods (ADR-0005); each method has a caller allowlist by SPIFFE ID (ADR-0017) |
| Service → service, background | Configuration and repair reads (service type registry, reconciler) | gRPC, as above | Any direction; never on a request path; the caller keeps working on its last answer or a default |
| Ops → service parameters | Propose and approve parameter versions | ops-bff → each owner's `ParamsService` | Four-eyes; validated before activation; `ParamsActivated` event (ADR-0018) |
| Service → Kafka | Domain events, device-bound messages | Protobuf, CloudEvents headers | Via outbox when tied to a DB change (ADR-0003) |
| Kafka → service | Reactions, read models, fan-out | Consumer groups | At-least-once; idempotent consumers; DLQ |
| Long-running money flows | Capture, refund, payout, e-invoice, onboarding | Temporal workflows | Activities idempotent by business ID (ADR-0008) |

## Data stores

| Store | Owners | Contents | Durability | Refs |
|---|---|---|---|---|
| `valkey-geo` | location (write), dispatch/pricing (read, CAS) | Driver hot state, H3 cells, supply/demand counters, surge, quotes, viewport snapshots, active-trip traces | Ephemeral; rebuilt from Kafka replay + live pings | ADR-0004 |
| `valkey-edge` | BFFs, gateway, push-router, identity | Idempotency records, rate limits, connection registry, device inbox, OTP hashes, token deny-list | Ephemeral with replica | ADR-0001, 0006, 0013 |
| Aurora `trip` | trip, dispatch | Trips, assignments, offers, ratings, outbox | RPO 0 | ADR-0007, 0009 |
| Aurora `ledger` | ledger, payments | Journal, balances, charges, payouts, outbox | RPO 0, strictest access | ADR-0012 |
| Aurora `accounts` | identity, driver-supply | Riders, drivers, vehicles, document metadata, consents | RPO 0, P0 PII encrypted | ADR-0007, 0013 |
| Aurora `platform` | maps, pricing, notification, trust-safety | Zones, pickup points (PostGIS), fare rules, toll tables, promos, notification log, safety cases | RPO 0 | ADR-0007 |
| `param_sets` table in each owner's database | every service with parameters | Versioned parameter sets with proposer, approver and state | As its database | ADR-0018 |
| MSK | all | Telemetry, domain events, device-bound messages | RF 3, tier-0 | ADR-0003 |
| S3 | lake sinks, driver-supply, tile-builder | Iceberg tables, documents (SSE-KMS), Valhalla tile versions, trace archive | 11 nines | ADR-0002, 0003 |

**Why two Valkey clusters:** geo state takes ~50k writes/s of telemetry; edge state (idempotency, OTP, registry)
must not be starved by it, and has different failover tolerance. Separate clusters isolate the blast radius.

## Notes on a few placements

- **Quotes live in Valkey (10 min TTL), signed with Ed25519** (pricing holds the private key; trip verifies with the public key, so it can accept a booking even if pricing is briefly down). Only quotes that become trips are copied — as an
  immutable snapshot — into the trip row. That keeps ~500 quote writes/s out of Postgres while keeping fares
  reproducible (NFR §3 invariant 5).
- **Active-trip traces live in Valkey** (`trace:{trip_id}`, ~18 KB per trip) so fare finalisation can map-match in
  seconds; they are archived to S3 after the fare is final.
- **Rider tracking fan-out sits in `location`**: it already consumes every ping and learns driver → trip → rider
  from trip events, so it can emit `device.outbound.v1` messages for riders on a trip.
- **Provider webhooks** (PSP, payout rail) reach `payments` through the ALB on a separate path with a provider IP
  allowlist and signature checks; they only wake workflows, which re-read state from the provider.
- **Tolls are a pricing concern:** the map-matched route is checked against a toll-plaza table to add toll
  charges. Malaysian highway tolls are significant in Klang Valley fares; exact rules go in the pricing FSD.
