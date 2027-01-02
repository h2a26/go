# High-Level Architecture (HLA)

| | |
|---|---|
| Status | Draft |
| Last updated | 2027-01-02 |
| Inputs | [Business scope](../00-business/business-scope.md), [NFRs](../01-requirements/nfr.md), [capacity model](../01-requirements/capacity-model.md), [ADRs 0001–0020](../adr/README.md) |

Rule: every element here traces to an ADR or an NFR. If you can't name one, the element needs an ADR first.

## Contents

| View | What it answers |
|---|---|
| [C4 L1 — System context](c4-context.md) | Who and what the platform talks to |
| [C4 L2 — Containers](c4-containers.md) | Which deployables exist, what they store, how they talk |
| [System map](system-map.md) | **Generated from the source:** who calls whom, every event with its readers, every job |
| [Flows](flows.md) | **Generated from the source:** 17 complete flows, step by step, each with a row on a live dashboard |
| [Endpoints](endpoints.md) | **Generated from the source:** every endpoint of the apps and the console with the calls behind it |
| [Flow rules](flow-rules.md) | What each flow must guarantee and how fast; lost connections |
| [Context map](context-map.md) | Who owns which part of the business and which data; the rules for calls |
| [AWS deployment](aws-deployment.md) | Accounts, network, EKS node pools, managed services, DR |
| [Failure modes](failure-modes.md) | What each flow does when a dependency fails |

## Architecture at a glance

The picture with every part and store is in [containers](c4-containers.md); who calls whom today is in the
[system map](system-map.md).

## Service catalog

15 of the 16 deployables are built and run end to end on the local Docker stack (`make e2e`);
notification is designed (TSD) but not built. The stores below are the AWS targets: locally the
four Aurora clusters are four databases in one Postgres container with the same schemas, MSK is Kafka, ElastiCache is
Valkey, and Istio's mesh certificates are files from `tools/devca` ([ADR-0015](../adr/0015-local-development-docker.md)).

**Edge (5 deployables)**

| Service | Responsibility | State | ADRs |
|---|---|---|---|
| `rider-bff` | Rider REST API: auth, search, quotes, booking, trip view, payments setup | None (Valkey for idempotency, rate limits) | 0006, 0013 |
| `driver-bff` | Driver REST API: onboarding, go online/offline, offer accept/decline, trip actions, earnings | None | 0006, 0013 |
| `ops-bff` | Ops console API: driver review, trip lookup, refunds, zones and pricing config | None | 0006, 0013 |
| `device-gateway` | Holds app connections (HTTP/3, HTTP/2 fallback); pings → Kafka; delivers downstream frames | Live connections only; registry in Valkey | 0001 |
| `push-router` | Consumes `device.outbound.v1`; routes each message to the gateway pod holding the device; short inbox; will ask `notification` for a wake-up push when the device is offline (logged today) | Valkey inbox | 0001 |

**Domain (11 deployables)**

| Service | Bounded context | Owns | Store | ADRs |
|---|---|---|---|---|
| `identity` | Identity | Accounts, OTP, sessions, refresh tokens, JWKS | Aurora `accounts`, Valkey | 0013 |
| `driver-supply` | Driver Supply | Driver profiles, documents, vehicles, eligibility, online/offline, service-type rules, vehicle model catalog, held types | Aurora `accounts`, S3 (documents) | 0007, 0013 |
| `location` | Location | Hot geo index, nearby queries, viewport snapshots, active-trip traces, rider tracking fan-out | Valkey (geo), S3 (trace archive) | 0004 |
| `maps` | Maps Platform | Routing/ETA/matrix/map-matching facade, ETA correction, place search, zones, pickup points | Aurora `platform` (PostGIS), Valhalla, Photon | 0002, 0022 |
| `pricing` | Pricing | Quotes, fare rules, surge, tolls, promos, the service type registry and catalog (ADR-0020) | Valkey (quotes, surge), Aurora `platform` (rules) | 0002, 0004 |
| `dispatch` | Dispatch | Jobs queue per region, offers, matching | Aurora `trip` (`dispatch` schema), Valkey (driver CAS) | 0009 |
| `trip` | Trip | Trip lifecycle, assignments, cancellations, the final fare | Aurora `trip` | 0007, 0009 |
| `payments` | Payments | Payment methods (tokens only), charges, refunds, payouts, checkouts, disputes, reconciliation | Aurora `ledger` (`payments` schema), Temporal | 0008, 0012 |
| `ledger` | Ledger | Chart of accounts, journal, balances, day and month close | Aurora `ledger` (`ledger` schema) | 0012 |
| `notification` | Engagement | Not built. Push (FCM/APNs), SMS, WhatsApp, email, masked calls/chat | Aurora `platform` | — (ADR to add if vendors drive design) |
| `trust-safety` | Trust & Safety | SOS, cases and evidence, ride check, share-trip links, reports, risk flags, fake positions, blocks | Aurora `platform`, Kafka consumers | 0002 D5, 0013 |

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

**Jobs outside the services:** `traffic-builder` (map-matched speeds → Valhalla speed tiles, ADR-0002 D4), `tile-builder`
(weekly OSM → Valhalla tiles in CI): both planned. The jobs inside the services are in the [system map](system-map.md#3-jobs).

## Key architectural rules

1. **Phones talk to two front doors only:** CloudFront (REST via BFFs) and the NLB (device gateway). Nothing else is public.
2. **Kafka is the only path between the device edge and the backend** (ADR-0001 r2); domain events leave services only via the outbox (ADR-0003).
3. **Each service owns its data**; no cross-service database access (ADR-0007). Cross-context reads go through gRPC or events.
4. **Synchronous calls only on the request path, and only downwards** (BFF → domain → platform). No cycles; see the [context map](context-map.md).
   Background reads with a fallback (the service type registry poll, the location reconciler) are off the request path
   and never block a request.
5. **Money moves only by an instruction that is written first, under its own key** (ADR-0021), and every movement is posted in
   the ledger (ADR-0012). Card holds, captures and refunds run as Temporal workflows (ADR-0008); payouts as daily jobs.
6. **Correctness lives in Postgres constraints**, speed lives in Valkey (ADR-0004, ADR-0009).
