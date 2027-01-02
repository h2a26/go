# FSD — Pricing (`PRC`)

| | |
|---|---|
| Status | Draft — all amounts are illustrative placeholders |
| Owner services | `pricing` (rules, quotes, surge, tolls, promos), `maps` (route, ETA, matching) |
| Related | ADR-0002, ADR-0004, [Trip lifecycle](01-trip-lifecycle.md), [Payments](04-payments.md), REG-09, REG-10, REG-11 |

## 1. Fare formula

```
trip_fare     = max(minimum_fare, base + per_km × distance_km + per_min × duration_min)
surged_fare   = trip_fare × surge_multiplier
rider_total   = surged_fare + booking_fee + tolls + surcharges + waiting_fee − promo_discount + carried_fees
driver_gross  = surged_fare + tolls + waiting_fee (+ top-up, PRC-BR-05)
commission    = surged_fare × commission_rate
driver_net    = driver_gross − commission
```

- `carried_fees` are a cash rider's earlier cancellation or no-show fees (PAY-BR-13): shown as their own line, not surged,
  not discounted, no commission, and not part of `driver_gross` (they belong to the earlier trip's driver).
- Booking fee, tolls and surcharges are **not** surged. Promo discounts are platform-funded; the driver earns on the
  undiscounted fare (ADR-0012).
- Tax treatment (SST on booking fee or commission) follows REG-09 and is added as separate line items once confirmed.

## 2. Functional requirements

| ID | Requirement | Priority |
|---|---|---|
| PRC-FR-01 | Quote all available tiers for a pickup/dropoff in one call, each with upfront fare, pickup ETA, trip ETA and surge flag | MVP |
| PRC-FR-02 | Quotes are signed, valid for `PRC-P-01`, and record route, tile version, speed-tile version, surge, rules version, promo | MVP |
| PRC-FR-03 | Show a full fare breakdown before booking and on the receipt | MVP |
| PRC-FR-04 | When ETA uncertainty is high (stage-0 traffic or degraded routing), show a fare **range** and charge no more than its upper bound | MVP |
| PRC-FR-05 | Compute surge per H3 res-7 cell and tier on a schedule (PRC-BR-06) | MVP |
| PRC-FR-06 | Add tolls for toll plazas on the route; quote uses the planned route, final fare uses the matched route | MVP |
| PRC-FR-07 | Apply at most one promo per trip; validate eligibility at quote and at booking | MVP |
| PRC-FR-08 | Airport and special-zone surcharges per zone | MVP |
| PRC-FR-09 | Fare rules, surge caps and fees are versioned config with an effective time | MVP |
| PRC-FR-10 | Fixed-price corporate or flat-rate routes | Later |

## 3. Business rules

| ID | Rule |
|---|---|
| PRC-BR-01 | **Upfront fare is guaranteed.** The rider pays the quoted fare unless one of PRC-BR-02 applies. |
| PRC-BR-02 | The fare is recalculated only when (a) the rider changes the destination or adds a stop (re-quote from that point, rider confirms), (b) waiting fee accrues (TRP-BR-05), or (c) the rider asks for a route with extra tolls. |
| PRC-BR-03 | If the matched route is much **shorter** than quoted (< 70% of quoted distance, e.g. trip ended early at rider request), the fare is recalculated on actuals with the upfront fare as the ceiling. |
| PRC-BR-04 | Final fare = upfront fare adjusted only by PRC-BR-02/03, computed from the map-matched trace (ADR-0002 D5). Low matching confidence → upfront fare, trip flagged. |
| PRC-BR-05 | **Driver protection:** if actual duration > `PRC-P-12` × quoted duration for reasons not caused by the driver (no unexplained route deviation), the driver receives a time top-up at `per_min` for the excess, paid by the platform (`expense:driver_topup`). The rider's price does not change. |
| PRC-BR-06 | **Surge** every `PRC-P-05`: ratio = demand ÷ available supply in the cell over the last `PRC-P-06`, where demand = booking requests + quote sessions with intent. Multiplier steps of 0.1, smoothed (max change ±0.2 per interval), floor 1.0, cap `PRC-P-07`. |
| PRC-BR-07 | Surge is frozen in the quote. The rider sees the multiplier, or "fares are higher due to demand", **before** booking. |
| PRC-BR-08 | Surge is not applied during declared emergencies (floods, public-transport breakdowns) when ops switch on an emergency cap (`PRC-P-08`). [REG-10] |
| PRC-BR-09 | Tolls are charged at cost. If the matched route used a toll the planned route didn't because of driver choice, the toll is not charged to the rider (driver flagged if repeated). |
| PRC-BR-10 | Cancellation and no-show fees: `PRC-P-10`; waiting fee `PRC-P-11` per minute after grace. |
| PRC-BR-11 | Promos: percentage (with cap) or fixed amount; eligibility by rider segment, city, tier, time window, first-trip; budget cap per campaign; one use per rider unless configured; abuse limits per device, phone and payment method. |
| PRC-BR-12 | Rounding: rider total rounded to nearest RM 0.10 at the end; components keep sen precision. |

## 4. Parameters (illustrative)

| ID | Name | Just Go | 6 Seats | Scope |
|---|---|---|---|---|
| PRC-P-01 | Quote validity | 10 min | 10 min | global |
| PRC-P-02 | Base / per km / per min | RM 2.00 / RM 0.65 / RM 0.20 | RM 3.00 / RM 0.95 / RM 0.30 | per city, tier |
| PRC-P-02a | Plus: base / per km / per min, minimum fare | RM 2.50 / RM 0.80 / RM 0.25, RM 6.50. Everything else, also cancelling and waiting, as Just Go (SVC S5) | — | per city, tier |
| PRC-P-03 | Minimum fare | RM 5.00 | RM 8.00 | per city, tier |
| PRC-P-04 | Booking fee / commission rate | RM 1.00 / 20% | RM 1.00 / 20% | per city, tier |
| PRC-P-05 | Surge interval | 60 s | 60 s | global |
| PRC-P-06 | Surge demand/supply window | 5 min | 5 min | per city |
| PRC-P-07 | Surge cap | 2.0× | 2.0× | per city, tier [REG-10] |
| PRC-P-08 | Emergency surge cap | 1.0× | 1.0× | per city |
| PRC-P-09 | Airport surcharge | per zone config | per zone config | per zone [REG-14] |
| PRC-P-10 | Cancellation / no-show fee | RM 5.00 | RM 7.00 | per city, tier |
| PRC-P-11 | Waiting fee per minute | RM 0.30 | RM 0.45 | per city, tier |
| PRC-P-12 | Duration ratio that triggers driver top-up | 1.5 | 1.5 | per city |
| PRC-P-13 | Surge demand weight of a distinct quoting rider (bookings weigh 1.0) | 0.3 | 0.3 | per city |
| PRC-P-14 | Surge demand weight of a no-driver-found search | 1.0 | 1.0 | per city |
| PRC-P-15 | ETA confidence below which quotes are shown as a range | 0.6 | 0.6 | global |
| PRC-P-16 | Distance ratio above which a long trip is treated as driver deviation (no top-up) | 1.2 | 1.2 | per city |
| PRC-P-17 | Map-match confidence below which the final fare stays at the upfront fare (PRC-BR-04) | 0.7 | 0.7 | global |

## 5. Worked example (Just Go, illustrative)

Quote: 10.0 km, 20 min, surge 1.2, one toll RM 2.00.
`trip_fare = max(5.00, 2.00 + 6.50 + 4.00) = 12.50` → `surged = 15.00` → rider total = 15.00 + 1.00 + 2.00 = **RM 18.00**.
Commission 20% × 15.00 = 3.00 → driver net = 15.00 + 2.00 − 3.00 = **RM 14.00**.
Heavy rain makes the trip 34 min (1.7×): rider still pays RM 18.00; driver gets a top-up of 14 min × 0.20 = **RM 2.80**.

## 6. Acceptance criteria (examples)
- **Given** a quote with surge 1.4 booked after surge drops to 1.0, **then** the trip is charged at 1.4 (frozen) and the rider saw 1.4 before booking.
- **Given** a destination change mid-trip, **then** a new fare is shown and applied only after the rider confirms.
- **Given** emergency cap on in a city, **then** all new quotes there have multiplier 1.0.

## 7. Open questions
1. Real fare tables, commission and booking fee per tier and city (Finance/Product).
2. Do regulators require surge caps or fare disclosures? [REG-10]
3. SST position on booking fee and commission [REG-09].
4. Toll-rate data source and update process (Ops).
