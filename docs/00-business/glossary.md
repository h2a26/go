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
