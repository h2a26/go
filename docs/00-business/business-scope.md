# Business Scope

| | |
|---|---|
| Status | Draft |
| Owner | Founding team / Principal Architect |
| Last updated | 2026-12-15 |

## 1. Vision

A Malaysia-first mobility platform that matches riders with nearby drivers in seconds, quotes honest
upfront fares that hold up in KL traffic, and pays drivers correctly and quickly. Built so that food and
parcel delivery can be added later on the same dispatch, pricing, location and payments core.

## 2. Personas

| Persona | Primary goals | Key pain points we must solve |
|---|---|---|
| **Rider** (commuter, student, tourist, corporate) | Fast pickup, predictable fare, safety | Wrong pickup pin at condos/malls, ETA that slips, surge surprise |
| **Driver** (full-time, part-time, ex-taxi) | Steady earnings, fair job allocation, fast payouts | Unfair dispatch, long unpaid pickups, payout delays, app drops in tunnels |
| **Operations / CS agent** | Resolve disputes, manage supply, onboard drivers | No trip evidence (trace), manual document checks |
| **Finance** | Reconcile PSP settlements, pay drivers, issue invoices | Mismatched ledgers, manual payout files |
| **Regulator / authority** | Compliance reporting, licensed drivers and vehicles | — (see [regulatory register](regulatory-register.md)) |
| **Corporate client** *(year 2)* | Central billing for staff rides | — |

## 3. Scope

### 3.1 MVP (launch: Klang Valley)

**Rider app**
- Phone-number sign-up with OTP (SMS + WhatsApp)
- Place search (autocomplete), saved places, curated pickup points
- Upfront fare quote per product tier; surge shown explicitly before booking
- Book, track driver in real time, in-app call/chat masking, cancel with clear fee rules
- Pay: cash, card, FPX, DuitNow QR / e-wallets via payment gateway
- Ratings, receipts (e-invoice where required), trip history
- Safety: SOS, share-my-trip link, driver/vehicle verification display

**Driver app**
- Onboarding with document upload (MyKad, driving licence, PSV(e-hailing), vehicle EVP, insurance)
- Go online/offline, receive offers, accept/decline, navigation in the app or by hand-off (ADR-0022)
- Trip flow: arrived, start, end; waiting-time capture
- Earnings view, daily/weekly payouts to bank account, earnings statements

**Ops console**
- Driver onboarding review and approval workflow
- Live map of supply/demand, trip lookup with map-matched trace
- Refunds/adjustments (ledger-backed, audited), zone/geofence and pricing configuration

**Service types at launch:** Just Go (4 seats), Standard | 6 Seats, Standard | Plus ([SVC](../03-fsd/09-service-types.md)). Bike-taxi only if legally permitted in the
launch area (see register item REG-07). Airport pickup queues if a concession is obtained. No metered taxis in Just Go at
launch (owner's decision S4, 2026-12-15). Every part of a service type, its names, rules, fares and the cities that
offer it, is configuration that ops change with a second approver and no release (decision S1); a type that needs new
behaviour, such as a bike or pooling, needs engineering first.

### 3.2 Explicitly out of scope for MVP

- Stored-value wallet / top-up balance (needs BNM e-money approval — see REG-04)
- Food delivery, parcel delivery, grocery (platform core is designed for them; product not built)
- Scheduled rides, multi-stop, ride-pooling/shared rides
- Corporate accounts, loyalty/subscriptions
- Markets outside Malaysia

### 3.3 Three-year horizon

| Year | Geography | Product additions |
|---|---|---|
| 0–1 | Klang Valley | Rides MVP; scheduled rides; promos engine |
| 1–2 | + Penang, Johor Bahru, Ipoh, Kota Kinabalu/Kuching (Sabah/Sarawak licensing differs) | Corporate accounts, multi-stop, parcel delivery (re-uses dispatch & pricing) |
| 2–3 | National | Food delivery, pooling, possibly wallet via licensed partner |

## 4. Business model

| Revenue line | Mechanism | Ledger implication |
|---|---|---|
| Commission | % of fare retained from driver earnings | Split at trip settlement: rider charge → driver payable + platform revenue |
| Platform/booking fee | Flat fee per trip charged to rider | Separate revenue account, may carry SST (REG-09) |
| Surge | Multiplier on fare when demand > supply | Same split rules; surge revenue reported separately for regulator/analytics |
| Cancellation / no-show fees | Charged to rider or driver per policy | Transfer to the harmed party minus platform share |
| Promos (cost) | Platform-funded discounts | Marketing expense account; driver earnings computed on undiscounted fare |

**Cash trips:** driver collects cash, so the platform's commission becomes a *receivable from the driver*,
netted against future card earnings or collected via top-up of a driver commission balance. This is a
core ledger requirement on day one.

## 5. Launch success metrics (north-star and guardrails)

| Metric | Target at 6 months |
|---|---|
| Completed trips / day | 50k |
| Request → driver assigned (p50 / p90) | < 15 s / < 45 s |
| Fulfilment rate (completed / requested) | > 85% |
| Pickup ETA error (actual − quoted, p50) | < 90 s |
| Rider cancellation after assignment | < 10% |
| Driver payout lead time | T+1 business day |
| Fare dispute rate | < 0.5% of trips |

## 6. Key assumptions to validate

1. Drivers will multi-app; dispatch fairness and payout speed are the levers to win supply.
2. Upfront fares built on self-hosted routing are accurate enough once a traffic model exists (ADR-0002).
3. A payment gateway can support marketplace-style split settlement and bulk payouts in MYR (REG-05).
4. Operator licence timeline does not block a Klang Valley launch (REG-01).
