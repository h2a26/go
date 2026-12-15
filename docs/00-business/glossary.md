# Glossary

Use these terms exactly in all documents, APIs, event names and code.

## Domain

| Term | Definition |
|---|---|
| **Job** | Vertical-agnostic unit of work that dispatch assigns to a driver. A *ride* is a job; later a *delivery* is a job. |
| **Trip** | The ride-hailing job's lifecycle from booking to completion/cancellation. Source of truth is the Trip service. |
| **Quote** | Immutable, priced offer to the rider for a route and product tier, valid for a short TTL. A trip references exactly one quote. |
| **Service type** | What the rider chooses: Just Go, Standard \| 6 Seats, Standard \| Plus. Offered per city, with rules a car and driver must meet ([SVC](../03-fsd/09-service-types.md)). Called `tier` in code and APIs. |
| **Vehicle model catalog** | The list of car models we know (make, model, body, segment, seats, picture). Service types name models from it. |
| **Offer** | A dispatch proposal sent to one driver for one job, with an expiry (e.g. 15 s). |
| **Assignment** | An accepted offer; binds driver to job. At most one active assignment per driver per job type. |
| **Driver state** | `offline` → `available` → `offered` → `en_route_pickup` → `arrived` → `on_trip` → `available`. |
| **Pickup point** | Curated, named location where pickups are permitted/recommended (condo guardhouse, mall entrance). |
| **Surge** | Price multiplier for a zone and time window when demand exceeds supply. |
| **Zone** | Polygon (or H3 cell set) with rules: city, airport, no-pickup, surge region. |
| **Waiting time** | Time between driver `arrived` and trip `started`, chargeable after a grace period. |
| **No-show** | Rider absent after grace period; driver may cancel with a fee. |
| **Outstanding balance** | Money a rider owes the platform. *Carried* when it is a cash rider's cancellation or no-show fee added to the next trip; *blocking* when a charge failed after retries or carried fees exceed the limit (PAY-BR-05, PAY-BR-13). |
| **Fare review** | Automatic recalculation of a disputed fare from stored inputs with the disputed item corrected; the basis for refund decisions (PAY-BR-14). |
| **Refund recovery** | Taking a driver-caused refund back from the driver's earnings, with notice and appeal (PAY-BR-15). |
| **Ledger** | Double-entry, append-only record of all money movement. Balances are derived, never edited. |
| **Payout** | Transfer of a driver's settled earnings to their bank account. |
| **Service type registry** | The list of every service type that exists: its ID, `tier_mask` bit, behaviour class and family. A parameter set owned by pricing; bits are never reused ([ADR-0020](../adr/0020-service-types-and-vehicle-catalog.md)). |
| **Behaviour class** | What a service type does, built in code: at launch only `car`, a point-to-point car ride. A new type of an existing class is configuration; a new class (bike, pooling, delivery) is engineering. |
| **Held service type** | A service type a driver may serve now: their active vehicle passes its car rules and they pass its driver rules. A driver may switch a held type off where the city allows it. |
| **Picture key** | The name of a car picture set (a model, or a body fallback such as `generic-sedan`), drawn by the apps per colour; listed in `design/cars/models.json`. |
| **Commission receivable** | What a driver owes the platform for cash trips. |

## Geospatial & maps

| Term | Definition |
|---|---|
| **H3** | Uber's hierarchical hexagonal grid. Res 7 ≈ 1.2 km edge (surge/supply aggregates), res 8 ≈ 0.46 km (viewport snapshots), res 9 ≈ 0.17 km (driver index). |
| **k-ring** | Set of H3 cells within k steps of a cell; used to expand nearby-driver search. |
| **ETA** | Estimated time of arrival. *Pickup ETA*: driver → rider. *Trip ETA*: pickup → destination. |
| **ETA matrix** | Many-to-many travel-time table from Valhalla `sources_to_targets`. |
| **Map matching** | Snapping a noisy GPS trace to road segments (Valhalla Meili, HMM). Used for billing distance and traffic speeds. |
| **Speed tiles** | Per-road-segment historical/live speed data fed into Valhalla to make ETAs traffic-aware. |
| **Viewport snapshot** | Cached, jittered list of nearby cars for the rider home screen, per res-8 cell, refreshed every few seconds. |

## Platform & engineering

| Term | Definition |
|---|---|
| **BFF** | Backend-for-frontend; client-specific REST API (rider, driver, ops) in Go/Chi. |
| **Device connection plane** | Long-lived bidirectional connection between apps and backend for telemetry up and push down (ADR-0001). |
| **Device gateway** | Go service holding app connections over HTTP/3 (HTTP/2 fallback); thin adapter between phones and Kafka (ADR-0001). |
| **Push router** | Consumes `device.outbound.v1` and delivers each message to the gateway pod holding the recipient's connection. |
| **State sync** | On reconnect the app fetches authoritative current state (`Sync()`); missed messages are hints, state is truth. |
| **HTTP/3 / QUIC** | HTTP over QUIC (UDP). Used phone ↔ edge for connection migration and loss recovery; not used inside the VPC. |
| **Connection migration** | QUIC feature that keeps a connection alive when the phone's IP changes (cell handoff, Wi-Fi ↔ 4G). |
| **Location ping** | One GPS sample: lat, lng, accuracy, heading, speed, client timestamp, sequence number. |
| **Outbox** | Pattern where a service writes domain events to an outbox table in the same DB transaction as its state change; a relay publishes them to Kafka. |
| **Idempotency key** | Client-supplied key that makes retries of a mutating request safe. Required on all mutating APIs. |
| **Single writer** | Exactly one process owns mutation of a given entity/region at a time (e.g. dispatch per region). |
| **Saga** | Long-running, compensating multi-step workflow (payments, payouts), orchestrated by Temporal. |
| **Parameter set** | A named, versioned group of business values (fares, rules, limits) a service owns. Changed through ops-bff by proposal and approval, validated before it activates; every decision records the version it used ([ADR-0018](../adr/0018-parameter-store.md)). |
| **Four-eyes** | A change that needs a second staff member to approve it; the proposer cannot approve their own. |
| **Service identity** | The workload identity (SPIFFE ID) a service proves with its mesh certificate; each service accepts calls only from the identities on its **caller allowlist** ([ADR-0017](../adr/0017-service-identity-and-authorisation.md)). |
| **SLO** | Service level objective; see [NFRs](../01-requirements/nfr.md). |

## Malaysia-specific

| Term | Definition |
|---|---|
| **APAD** | Agensi Pengangkutan Awam Darat — Land Public Transport Agency (Peninsular Malaysia). |
| **JPJ** | Jabatan Pengangkutan Jalan — Road Transport Department (licences). |
| **PSV (e-hailing)** | Public service vehicle licence class for e-hailing drivers. |
| **EVP** | E-hailing vehicle permit. |
| **MyKad** | Malaysian national identity card; the IC number is sensitive PII. |
| **PDPA** | Personal Data Protection Act 2010. |
| **BNM** | Bank Negara Malaysia (central bank). |
| **LHDN / MyInvois** | Inland Revenue Board / its e-invoicing system. |
| **SST** | Sales and Service Tax. |
| **FPX** | Financial Process Exchange — online banking payments. |
| **DuitNow** | National real-time payments (transfers, QR); candidate rail for driver payouts. |
| **PERKESO** | Social Security Organisation (SOCSO). |
| **Klang Valley** | Kuala Lumpur + surrounding Selangor/Putrajaya metro; launch market. |
