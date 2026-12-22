# High-Level Architecture (HLA)

| | |
|---|---|
| Status | Draft |
| Last updated | 2026-12-15 |
| Inputs | [Business scope](../00-business/business-scope.md), [NFRs](../01-requirements/nfr.md), [capacity model](../01-requirements/capacity-model.md), [ADRs 0001–0020](../adr/README.md) |

Rule: every element here traces to an ADR or an NFR. If you can't name one, the element needs an ADR first.

## Contents

| View | What it answers |
|---|---|
| [C4 L1 — System context](c4-context.md) | Who and what the platform talks to |
| [C4 L2 — Containers](c4-containers.md) | Which deployables exist, what they store, how they talk |
| [Context map and event catalog](context-map.md) | Bounded contexts, data ownership, sync vs. async dependencies, Kafka topics |
| [AWS deployment](aws-deployment.md) | Accounts, network, EKS node pools, managed services, DR |
| [Flow 1 — Request to assignment](flows/01-request-to-assignment.md) | Quote → book → dispatch → offer → accept |
| [Flow 2 — Trip to payout](flows/02-trip-to-payout.md) | Pickup → trip → end → map-match → fare → payment → ledger → payout |
| [Flow 3 — Driver goes online](flows/03-driver-goes-online.md) | Login → connect → eligibility → available → pings |
| [Flow 4 — Connection loss mid-offer](flows/04-connection-loss-mid-offer.md) | Tunnel during an offer: replay, sync, expiry |
| [Flow 5 — Refund and voucher](flows/05-refund-and-voucher.md) | Refund request, fare review, approval, money back by card or voucher, ledger, driver recovery; carried fees and write-offs (payments phase 2, slice A) |
| [Failure modes](failure-modes.md) | What each flow does when a dependency fails |

## Architecture at a glance

```mermaid
flowchart TB
  subgraph Clients
    RA["Rider app"]
    DA["Driver app"]
    OC["Ops console"]
  end
  subgraph Edge["Edge - AWS"]
    CF["CloudFront + WAF<br/>HTTP/3"]
    NLB["NLB<br/>QUIC passthrough + TCP"]
    BFF["rider-bff / driver-bff / ops-bff"]
    GW["device-gateway"]
    PR["push-router"]
  end
  subgraph Core["Domain services - Go, gRPC"]
    ID["identity"]
    DS["driver-supply"]
    LOC["location"]
    MAPS["maps"]
    PRC["pricing"]
    DSP["dispatch"]
    TRP["trip"]
    PAY["payments"]
    LED["ledger"]
    NOT["notification"]
    TS["trust-safety"]
  end
  subgraph Data["Data and platform"]
    K[("MSK Kafka")]
    VK[("Valkey")]
    PG[("Aurora PostgreSQL x4")]
    VAL["Valhalla pools"]
    TMP["Temporal"]
    S3[("S3 lake - Iceberg")]
  end
  RA & DA & OC --> CF --> BFF
  RA & DA <--> NLB <--> GW
  GW --> K
  K --> PR --> GW
  BFF --> Core
  Core --> K
  Core --> VK & PG
  MAPS --> VAL
  PAY & LED --> TMP
  K --> S3
```

## Service catalog

As of 2026-12-15, 14 of the 16 deployables are built and run end to end on the local Docker stack (`make e2e`);
notification and trust-safety are designed (TSDs) but not built. The stores below are the AWS targets: locally the
four Aurora clusters are four databases in one Postgres container with the same schemas, MSK is Kafka, ElastiCache is
Valkey, and Istio's mesh certificates are files from `tools/devca` ([ADR-0015](../adr/0015-local-development-docker.md)).

**Edge (5 deployables)**

| Service | Responsibility | State | ADRs |
|---|---|---|---|
| `rider-bff` | Rider REST API: auth, search, quotes, booking, trip view, payments setup | None (Valkey for idempotency, rate limits) | 0006, 0013 |
| `driver-bff` | Driver REST API: onboarding, go online/offline, offer accept/decline, trip actions, earnings | None | 0006, 0013 |
| `ops-bff` | Ops console API: driver review, trip lookup, refunds, zones and pricing config | None | 0006, 0013 |
| `device-gateway` | Holds app connections (HTTP/3, HTTP/2 fallback); pings → Kafka; delivers downstream frames | Live connections only; registry in Valkey | 0001 |
| `push-router` | Consumes `device.outbound.v1`; routes each message to the gateway pod holding the device; short inbox; asks `notification` for an FCM/APNs wake-up when the device is offline | Valkey inbox | 0001 |

**Domain (11 deployables)**

| Service | Bounded context | Owns | Store | ADRs |
|---|---|---|---|---|
| `identity` | Identity | Accounts, OTP, sessions, refresh tokens, JWKS | Aurora `accounts`, Valkey | 0013 |
| `driver-supply` | Driver Supply | Driver profiles, documents, vehicles, eligibility, online/offline, service-type rules, vehicle model catalog, held types | Aurora `accounts`, S3 (documents) | 0007, 0013 |
| `location` | Location | Hot geo index, nearby queries, viewport snapshots, active-trip traces, rider tracking fan-out | Valkey (geo), S3 (trace archive) | 0004 |
| `maps` | Maps Platform | Routing/ETA/matrix/map-matching facade, ETA correction, place search, zones, pickup points | Aurora `platform` (PostGIS), Valhalla, Photon | 0002, 0022 |
| `pricing` | Pricing | Quotes, fare rules, surge, tolls, promos, the service type registry and catalog (ADR-0020) | Valkey (quotes, surge), Aurora `platform` (rules) | 0002, 0004 |
| `dispatch` | Dispatch | Jobs queue per region, offers, matching | Aurora `trip` (`dispatch` schema), Valkey (driver CAS) | 0009 |
| `trip` | Trip | Trip lifecycle, assignments, cancellations, ratings | Aurora `trip` | 0007, 0009 |
| `payments` | Payments | Payment methods (tokens only), charges, refunds, payouts, e-invoices | Aurora `ledger` (`payments` schema), Temporal | 0008, 0012 |
| `ledger` | Ledger | Accounts, journal, balances, reconciliation | Aurora `ledger` (`ledger` schema) | 0012 |
| `notification` | Engagement | Push (FCM/APNs), SMS, WhatsApp, email, masked calls/chat | Aurora `platform` | — (ADR to add if vendors drive design) |
| `trust-safety` | Trust & Safety | SOS, share-trip links, fraud signals, GPS-spoofing detection, blocks | Aurora `platform`, Kafka consumers | 0002 D5, 0013 |

**Platform components (not our code):** MSK, ElastiCache for Valkey (`valkey-geo`, `valkey-edge`), Aurora PostgreSQL
(`trip`, `ledger`, `accounts`, `platform`), Valhalla (routing pool, map-matching pool), Temporal, MSK Connect → S3
Iceberg, Athena, OpenTelemetry collectors, Istio ambient.

**Platform kit in every service (built):**
- **Parameter sets** ([ADR-0018](../adr/0018-parameter-store.md)): business values live in the owning service's
  database as versioned sets, changed through ops-bff with four-eyes approval, validated before activation and
  announced on `platform.params.activated.v1`; decisions record the version they used.
- **Service identity and call allowlists** ([ADR-0017](../adr/0017-service-identity-and-authorisation.md)): every
  gRPC call is mTLS with a SPIFFE identity; each method accepts only the callers in `internal/rpcpolicy`, from which
  the mesh authorization policy is generated; event consumers accept only the producers listed per topic.
- **CI** ([ADR-0019](../adr/0019-ci-cd-and-supply-chain.md)): lint, generated-code and contract checks, unit tests,
  vulnerability and secret scans on every change; integration tests on the Compose stack; e2e nightly; images built
  for the services a push changed. Deployment (CD) waits for the AWS phase.

**Background jobs:** `traffic-builder` (map-matched speeds → Valhalla speed tiles, ADR-0002 D4), `tile-builder`
(weekly OSM → Valhalla tiles in CI), reconciliation and payout schedules (Temporal).

## Key architectural rules

1. **Phones talk to two front doors only:** CloudFront (REST via BFFs) and the NLB (device gateway). Nothing else is public.
2. **Kafka is the only path between the device edge and the backend** (ADR-0001 r2); domain events leave services only via the outbox (ADR-0003).
3. **Each service owns its data**; no cross-service database access (ADR-0007). Cross-context reads go through gRPC or events.
4. **Synchronous calls only on the request path, and only downwards** (BFF → domain → platform). No cycles; see the [context map](context-map.md).
   Background reads with a fallback (the service type registry poll, the location reconciler) are off the request path
   and never block a request.
5. **Money moves only through Temporal workflows and ledger postings** (ADR-0008, ADR-0012).
6. **Correctness lives in Postgres constraints**, speed lives in Valkey (ADR-0004, ADR-0009).
