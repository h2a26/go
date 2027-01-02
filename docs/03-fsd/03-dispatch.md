# FSD — Dispatch (`DSP`)

| | |
|---|---|
| Status | Draft |
| Owner services | `dispatch`, `location` |
| Related | ADR-0004, ADR-0009, [flow rules §1](../02-hla/flow-rules.md#1-booking-quote-to-driver), [flow rules §4](../02-hla/flow-rules.md#4-a-lost-connection-while-an-offer-is-open), [Driver](06-driver.md), REG-12, REG-14 |

## 1. Goals, in priority order
1. **Never** double-assign a driver or a trip.
2. Get the rider a driver quickly: low time-to-assign and low pickup ETA.
3. Be fair and explainable to drivers.
4. Work the same for future job types (delivery) — dispatch sees a *job*, not a *ride*.

## 2. Functional requirements

| ID | Requirement | Priority |
|---|---|---|
| DSP-FR-01 | Find candidates by k-ring around the pickup, expanding until `DSP-P-01` candidates or the tier's radius/ETA cap | MVP |
| DSP-FR-02 | Filter candidates: tier and vehicle eligible, `available`, last ping < 15 s, not mutually blocked with the rider, zone rules satisfied | MVP |
| DSP-FR-03 | Rank by score (DSP-BR-02) using pickup ETA from the routing matrix | MVP |
| DSP-FR-04 | Offer to one driver at a time with an expiry (DSP-BR-03); show pickup area, pickup ETA, trip distance, estimated earnings, payment type (cash or cashless), surge | MVP |
| DSP-FR-05 | On decline/timeout move to the next candidate; refresh the candidate list every 3 attempts or 20 s | MVP |
| DSP-FR-06 | Log every decision: candidates, filters failed, scores, offers and outcomes, for explanation and tuning | MVP |
| DSP-FR-07 | Airport/hub virtual queue: FIFO among drivers in the holding geofence, per tier | MVP if concession [REG-14] |
| DSP-FR-08 | Batched matching in dense areas (ADR-0009 v2) | Later |
| DSP-FR-09 | Destination filter ("heading home") with limited uses per day | Later |
| DSP-FR-10 | Delivery jobs using the same engine | Later |

## 3. Business rules

| ID | Rule |
|---|---|
| DSP-BR-01 | Candidate search limits per tier: maximum pickup ETA `DSP-P-02`, maximum radius `DSP-P-03`. |
| DSP-BR-02 | Score = pickup ETA (s) + heading penalty − idle bonus (min(idle time, cap) × weight). Lowest wins. Weights per city (`DSP-P-04`). No rider or driver demographic attributes are used. [REG-12] |
| DSP-BR-03 | **Offer countdown: 15 s from delivery to the device, hard cap 20 s from creation** (`DSP-P-05`, `DSP-P-06`). The app shows server-provided remaining time. An accept is honoured up to 2 s after expiry if the offer is still open (`DSP-P-07`). Resolves HLA gap F7. |
| DSP-BR-04 | Declines and timeouts have **no penalty** at launch. Acceptance rate is shown to the driver and can be an incentive condition (DRV-BR-05). |
| DSP-BR-05 | A driver who times out on `DSP-P-08` offers in a row is set to `offline` automatically ("Are you still there?"). |
| DSP-BR-06 | Mutual blocks: if either side rated the other 1 star, they are never matched again. |
| DSP-BR-07 | Re-dispatch after a driver cancellation gets priority: the job jumps the region queue and excludes the cancelling driver. |
| DSP-BR-08 | Cash trips are offered only to drivers who accept cash and are under their commission-debt limit (PAY-BR-09). |
| DSP-BR-09 | Airport queue: a driver leaving the holding geofence for more than `DSP-P-09` loses their place; short trips from the airport (< `DSP-P-10`) give the driver a priority re-entry. [REG-14] |
| DSP-BR-10 | Demand that ends in `NO_DRIVER_FOUND` is recorded as unmet demand for surge and supply planning. |

## 4. What the driver sees in an offer

| Field | Shown | Why |
|---|---|---|
| Pickup area, by name and on a map, and pickup ETA | Yes | Decide whether to accept |
| Trip distance and estimated duration | Yes | Transparency |
| Destination area, by name and on a map (not exact address) | Yes | Transparency without exposing rider address before accept |
| Estimated earnings (driver net) and surge | Yes | Transparency, REG-06 |
| Payment type (cash / cashless) | Yes | Driver preference |
| Rider name, phone, exact pickup | After accept only | Privacy |

## 5. Parameters

| ID | Name | Default | Scope |
|---|---|---|---|
| DSP-P-01 | Target candidates | 20 | per city |
| DSP-P-02 | Max pickup ETA | 12 min Just Go and Plus, 15 min 6 Seats | per city, tier |
| DSP-P-03 | Max search radius | 6 km | per city, tier |
| DSP-P-04 | Score weights (heading, idle, idle cap) | tuned in S-04 | per city |
| DSP-P-05 | Offer countdown from delivery | 15 s | per city |
| DSP-P-06 | Hard cap from creation | 20 s | global |
| DSP-P-07 | Accept grace | 2 s | global |
| DSP-P-08 | Consecutive timeouts before auto-offline | 3 | global |
| DSP-P-09 | Airport holding-area exit tolerance | 5 min | per zone |
| DSP-P-10 | Short-trip threshold for airport re-entry | 8 km | per zone |

The Valkey offer lock TTL is therefore **25 s** (hard cap + grace + margin), as reflected in ADR-0009 and
[flow rules §4](../02-hla/flow-rules.md#4-a-lost-connection-while-an-offer-is-open).

## 6. Metrics Product will watch
Time to assign (p50/p90), fulfilment rate, pickup ETA (quoted vs. actual), offer acceptance rate, offers per trip,
driver idle-time distribution (fairness), cancellations after assignment.

## 7. Acceptance criteria (examples)
- **Given** an offer delivered 6 s after creation, **then** the driver sees 14 s remaining (capped by 20 s from creation).
- **Given** three consecutive timeouts, **then** the driver goes offline and gets a notification.
- **Given** a rider and driver who rated each other 1 star, **then** the driver is never a candidate for that rider.

## 8. Open questions
1. Should acceptance rate ever affect dispatch priority? (Product; risk of perceived unfairness)
2. Airport concession rules and queue design with the airport operator. [REG-14]
