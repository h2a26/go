# FSD — Trip Lifecycle (`TRP`)

| | |
|---|---|
| Status | Draft |
| Owner service | `trip` |
| Related | [flow rules §1](../02-hla/flow-rules.md#1-booking-quote-to-driver), [flow rules §2](../02-hla/flow-rules.md#2-ride-fare-and-money), [Pricing](02-pricing.md), [Dispatch](03-dispatch.md), ADR-0009 |

## 1. State machine

```mermaid
stateDiagram-v2
  [*] --> SEARCHING: rider books a valid quote
  SEARCHING --> DRIVER_ASSIGNED: driver accepts offer
  SEARCHING --> NO_DRIVER_FOUND: search time limit reached
  SEARCHING --> CANCELLED_BY_RIDER: rider cancels
  DRIVER_ASSIGNED --> DRIVER_ARRIVED: driver marks arrived inside pickup geofence
  DRIVER_ASSIGNED --> SEARCHING: driver cancels, re-dispatch with priority
  DRIVER_ASSIGNED --> CANCELLED_BY_RIDER: rider cancels
  DRIVER_ARRIVED --> ON_TRIP: driver starts trip
  DRIVER_ARRIVED --> NO_SHOW: driver cancels after no-show wait
  DRIVER_ARRIVED --> CANCELLED_BY_RIDER: rider cancels
  DRIVER_ARRIVED --> SEARCHING: driver cancels for another reason
  ON_TRIP --> COMPLETED_PENDING_FARE: driver completes trip
  COMPLETED_PENDING_FARE --> COMPLETED: fare finalised
  SEARCHING --> CANCELLED_BY_OPS: ops action
  DRIVER_ASSIGNED --> CANCELLED_BY_OPS: ops action
  DRIVER_ARRIVED --> CANCELLED_BY_OPS: ops action
  ON_TRIP --> CANCELLED_BY_OPS: safety or ops action
  COMPLETED --> [*]
  NO_DRIVER_FOUND --> [*]
  CANCELLED_BY_RIDER --> [*]
  NO_SHOW --> [*]
  CANCELLED_BY_OPS --> [*]
```

Payment status is a **separate** field (see [Payments](04-payments.md)) so payment problems never block trip state.

## 2. Functional requirements

| ID | Requirement | Priority |
|---|---|---|
| TRP-FR-01 | Create a trip only from a valid, unexpired, signed quote owned by the rider; store an immutable quote snapshot | MVP |
| TRP-FR-02 | Reject a booking if the rider has an active trip, a blocking outstanding balance (PAY-BR-05) or is blocked; carried cancellation fees do not block (PAY-BR-13) | MVP |
| TRP-FR-03 | Every state change is a conditional update on the current state and version; illegal transitions are rejected | MVP |
| TRP-FR-04 | `DRIVER_ARRIVED` only when the driver's latest fresh position is within `TRP-P-01` of the pickup point | MVP |
| TRP-FR-05 | Waiting-time clock starts at `DRIVER_ARRIVED` and stops at `ON_TRIP` | MVP |
| TRP-FR-06 | Rider can change destination during `DRIVER_ASSIGNED`, `DRIVER_ARRIVED` or `ON_TRIP`; a new fare is quoted and must be confirmed by the rider | MVP |
| TRP-FR-07 | `CompleteTrip` includes `final_seq`; trip waits up to 5 s for points up to it before map matching | MVP |
| TRP-FR-08 | Fare finalisation per [Pricing](02-pricing.md) PRC-BR-04; result stored with all inputs | MVP |
| TRP-FR-09 | Ratings (1–5 + reason tags + comment) by rider and driver within `TRP-P-07` after completion | MVP |
| TRP-FR-10 | Rider and driver see a reason-coded cancellation flow; reason stored | MVP |
| TRP-FR-11 | Multi-stop trips (up to 2 stops) | Later |
| TRP-FR-12 | Scheduled trips | Later |

## 3. Cancellations, waiting and no-show

| ID | Rule | Default |
|---|---|---|
| TRP-BR-01 | Rider cancels while `SEARCHING` | Free |
| TRP-BR-02 | Rider cancels within `TRP-P-02` of assignment | Free |
| TRP-BR-03 | Rider cancels after `TRP-P-02` | Cancellation fee `PRC-P-10` (to driver, minus commission); cash riders pay it on their next trip (PAY-BR-13) |
| TRP-BR-04 | Rider cancel is **always free** if the driver's arrival slipped by more than `TRP-P-03` against the arrival time at assignment, also when they have arrived by now, or the driver moved away from pickup for more than 2 min | Free, driver flagged for review |
| TRP-BR-05 | Waiting fee starts after `TRP-P-04` grace at pickup | `PRC-P-11` per minute, shown live to the rider |
| TRP-BR-06 | Driver may cancel as **no-show** after `TRP-P-05` from arrival if the rider has not started the trip; the app requires the driver to have called or messaged first | No-show fee = `PRC-P-10` to driver minus commission |
| TRP-BR-07 | Driver cancels for any other reason after accepting | Rider not charged; trip goes back to `SEARCHING` with priority (DSP-BR-07); counts in driver cancellation rate (DRV-BR-06). The driver can take other jobs at once, and the rider stops seeing that driver's car |
| TRP-BR-12 | Rider cancels because **the driver asked them to** (reason `DRIVER_ASKED`), after assignment and before the trip starts. Decided by the owner 2026-12-09 | Free at once, without proof; nothing is paid to the driver; driver flagged for review. A rider with more than `TRP-P-09` such claims is flagged too, and still pays nothing until the review decides otherwise |
| TRP-BR-08 | Search stops after `TRP-P-06` | `NO_DRIVER_FOUND`, free: the card hold, a promo or voucher and a carried fee are given back. The rider is offered a retry or another type |

## 4. Fare-pending state (resolves HLA failure-mode gap F8)

| ID | Rule |
|---|---|
| TRP-BR-09 | After `CompleteTrip`, the trip is `COMPLETED_PENDING_FARE`. Rider sees "Upfront fare RM X — finalising"; driver sees estimated earnings. |
| TRP-BR-10 | If the fare cannot be finalised within `TRP-P-08` (e.g. map matching unavailable), finalise at the **upfront fare** plus waiting fee and quoted tolls, and flag the trip for later review. The rider is never charged more on review; the driver may be topped up. |
| TRP-BR-11 | Trips caught in a **region failover** ([DR doc](../05-cross-cutting/dr-resilience.md) §5.3): not yet assigned or not started → cancelled with no fee for either side; on trip → completed at the upfront fare and flagged for review (as TRP-BR-10); fare pending → finalised from stored inputs, or the upfront fare if the trace was lost. |
| TRP-BR-13 | **A trip keeps the rules it was booked with** (owner, 2027-01-02): free cancelling, free waiting, the no-show time, and the fees for cancelling, a no-show and a minute of waiting. A change of any of them counts for trips booked after it. Exceptions: the search limit, the arrival distance and the time a fare may be pending change no price, so they count at once. |

## 5. Parameters

| ID | Name | Default | Scope |
|---|---|---|---|
| TRP-P-01 | Arrival geofence radius | 150 m (airports and malls may override per pickup point) | per zone / pickup point |
| TRP-P-02 | Free rider cancellation window after assignment | 2 min | per city |
| TRP-P-03 | ETA growth that makes rider cancel free | 5 min | per city |
| TRP-P-04 | Waiting grace at pickup | 3 min, also at airports (owner, 2027-01-02) | everywhere, with exceptions by city, service type or pickup zone; none set |
| TRP-P-05 | No-show wait before driver may cancel | 5 min after arrival; never before the free waiting ends | as TRP-P-04 |
| TRP-P-06 | Search time limit | 3 min | per city, tier |
| TRP-P-07 | Rating window | 72 h | global |
| TRP-P-08 | Maximum fare-pending time | 15 min | global |
| TRP-P-09 | `DRIVER_ASKED` claims before the rider is reviewed (TRP-BR-12) | 3 in 30 days | global |

**The business can change these values at any time, without a release** (owner, 2027-01-02): one member of staff proposes,
another approves, at once or for a set time (trip TSD §8). A change counts for trips booked after it. A trip keeps the
rules and the fees it was booked with (TRP-BR-13), so nobody's clock moves while they wait.

Exceptions by city, type or zone exist for `TRP-P-04` and `TRP-P-05`. Every other value is one for the whole system today;
"per city" and "per zone" are the goal (trip TSD §12). `TRP-P-06` is also in dispatch's parameters: change both together.

## 6. Acceptance criteria (examples)

- **Given** a trip `DRIVER_ASSIGNED` for 90 s, **when** the rider cancels, **then** no fee is charged and the driver's lock is released.
- **Given** a trip `DRIVER_ASSIGNED` for 5 min, **when** the rider cancels with the reason `DRIVER_ASKED`, **then** no fee is charged, the driver is not credited, and the trip is flagged for review (TRP-BR-12).
- **Given** free waiting of 3 min and a driver who waits at the pickup, **when** the business changes it to 1 min, **then** this rider still waits free for 3 min, and the next booking has 1 min (TRP-BR-13).
- **Given** a driver 400 m from pickup, **when** the driver taps *Arrived*, **then** the request is refused with "Not at pickup yet".
- **Given** two concurrent `AssignDriver` calls for one trip, **then** exactly one succeeds (ADR-0009 L2).
- **Given** map matching is down for 16 min after completion, **then** the trip completes at the upfront fare and is flagged.

## 7. Open questions
1. Should cancellation fees differ by tier, and is any share kept by the platform? (Finance)
2. Do airports need a longer no-show wait (now a setting: an exception for the zone, trip TSD §8) and a paid parking component
   (not built)? (Ops, REG-14)
