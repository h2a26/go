# Flow rules

What each flow must guarantee and how fast it must be. The steps themselves, with every endpoint, call and event, are in
[flows](flows.md), which is drawn from the source. What happens when a part fails: [failure modes](failure-modes.md).

## 1. Booking: quote to driver
Refs: ADR-0001, 0002, 0004, 0006, 0009; NFR §2 and §3.

| Part | Target |
|---|---|
| Quote | p50 120 ms, p99 300 ms |
| Create the trip | p50 80 ms, p99 250 ms |
| Trip saved → first offer sent | p50 500 ms, p99 2 s |
| Offer sent → on the driver's screen | p50 300 ms, p99 1.5 s |

- **One driver per trip, one trip per driver.** `AssignDriver` enforces both in PostgreSQL: a conditional update, and the
  primary key of `driver_active_assignment`. Valkey only makes it fast (ADR-0009 L2).
- **Booking twice is booking once.** The same `Idempotency-Key` returns the same trip (ADR-0006).
- **The fare can be worked out again.** The trip keeps the signed quote with the versions of its rules, map and speeds.
- **The card hold runs beside the search**, so it never delays an offer. If it fails, the rider is asked for another way to pay.
- **Nobody found gives everything back:** the trip ends with `TripCancelled` (reason `NO_DRIVER_FOUND`, no fee), on which
  payments voids the hold and pricing frees the promo or voucher.

## 2. Ride, fare and money
Refs: ADR-0002 D5, 0008, 0012, 0021; REG-08, REG-10, REG-11.

| Rule | Where |
|---|---|
| The fare comes from the way driven, matched to the road, never from raw GPS. With low confidence the quoted route counts, and the trip is flagged for review | trip TSD §5.3, ADR-0002 D5 |
| The price shown is kept, unless the way, the stops or the waiting pass the published limits | Pricing FSD |
| Completing a trip waits up to 5 s for the last positions (`final_seq`), so a tunnel does not shorten the fare | trip TSD §5.3 |
| A trip is finished for the driver before its fare is: the driver is free at once, the fare follows (p50 1 s, p99 5 s) | TRP-BR-09 |
| One journal per thing that happened (`external_ref`); debits always equal credits | ADR-0012 |
| A rider is charged at most once per trip, a driver is paid at most once per day: every movement of money is an instruction with its own key, written before the call | ADR-0021, NFR §3 invariant 4 |
| A payout is earnings less unpaid commission. What a driver owes is a debt, never a stored balance | ADR-0012, REG-04 |

Ledger, card and payout work after the trip. Neither can delay a booking or the end of a trip.

## 3. Going online and offline
Refs: ADR-0001, 0004, 0020; REG-02.

- A driver goes online with approved papers, a passed face check when it is due, no open safety flag, and at least one service
  type that this car and driver hold (`VEHICLE_NOT_ELIGIBLE` otherwise).
- A driver is offered trips only while the last position is under 15 s old.
- *Go offline* during a trip is remembered and applied when the trip ends. After 5 minutes without a position, driver-supply
  takes the driver offline and says so.
- If the face-check vendor is down: random checks are skipped, a due check gets 24 hours, a new phone gets no exception (DRV-BR-10).

## 4. A lost connection while an offer is open
Refs: ADR-0001, 0004, 0009; NFR §8.

**Messages are hints, the server's state is the truth.** Every case below ends with `Sync` telling the app what is so.

| Timer | Value | Owner |
|---|---|---|
| Time to answer | 15 s from delivery, at most 20 s from the offer (DSP-BR-03). The app shows the server's remaining time | dispatch |
| Late answer still taken | 2 s, if the offer is still open | dispatch |
| Driver locked for the offer (Valkey) | 25 s: the limit, the 2 s and a margin | dispatch |
| Offer kept for a phone that is away | until the limit (20 s) | push-router |
| Quiet connection | closed after 30 s, kept alive every 15 s | device-gateway |

| Case | What happens |
|---|---|
| Signal back within 30 s | The same connection goes on, also from a new address; the offer arrives |
| Connection lost, back after 8 s | The app connects again, gets the kept offer with 12 s left, and `Sync` confirms it |
| Back after 25 s | No offer any more; the next driver has it |
| Answer given in time, arrives 2 s late | Taken |
| Answer arrives later than that | `offer_expired`; the app clears the offer |
| The same message twice | The app drops it by `msg_id` |
| Accepted, but the answer got lost | The app sends it again with the same `Idempotency-Key` and gets the first answer |
| The rider cancels while the phone is away | `OfferWithdrawn` takes the offer's place |
| A gateway stops | The apps connect to another one |

An app that is not running needs a push to wake it: that waits for the notification service.

## 5. Refund and voucher
Refs: [Payments FSD](../03-fsd/04-payments.md) PAY-BR-06 and 13 to 20; ADR-0008, 0012, 0018; REG-04.

| Decision | Why |
|---|---|
| Payments asks trip and pricing while a refund is requested | It is its own request, never the booking; neither calls payments back |
| The fare review (`ReviewFare`) repeats the final fare with the versions of that day and changes nothing | The corrected amount must be provable |
| Pricing issues a voucher from the event `Refunded` | Pricing owns vouchers; if it is away, only the voucher is late |
| A voucher is a discount, never a balance | No stored money without a licence (REG-04) |
| The ledger moves the amount from "to refund" to "vouchers open", and settles it on use or expiry | Every ringgit can be followed |
| Reasons, limits and where the money goes are parameters | A new policy needs approval, not a release |

Without an answer from trip, pricing or trust-safety nothing is approved automatically: the request waits for an agent.
Open for Finance: what an expired voucher becomes in the books.
