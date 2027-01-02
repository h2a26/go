# TSD — Pricing (`pricing`)

| | |
|---|---|
| Status | Built, runs locally; what is missing is in §12 |
| FSD | [Pricing](../03-fsd/02-pricing.md), [Trip lifecycle](../03-fsd/01-trip-lifecycle.md) (fees), [Rider](../03-fsd/05-rider.md) (promos), [Payments](../03-fsd/04-payments.md) (fare review, refund vouchers: PAY-BR-14, 18) |
| ADRs | 0002, 0004, 0007 |
| Stores | `valkey-geo` (quotes, surge, demand counters, voucher cache); Aurora `platform`, schema `pricing` (rules, tolls, promos, refund vouchers) |

## 1. Responsibilities
**Does:** quotes for every tier (upfront fare or range, pickup ETA, trip ETA), quote signing and single-use claim,
surge per H3 res-7 cell and tier, toll charges, airport surcharge, promos and promo budgets, final fare
calculation, fee schedules (cancellation, no-show, waiting), driver top-up calculation.
**Does not:** route or match traces (maps), count supply (location's supply sampler), store trips or final fares
(trip), move money (payments, ledger).

`FinalizeFare` is a **pure calculation**: same inputs and parameter version → same output, always. That is what makes
NFR §3 invariant 5 testable.

## 2. API (`rh.pricing.v1.PricingService`, gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `CreateQuotes(rider_id, session_id, pickup, pickup_point_id?, dropoff, tiers[], promo_code?)` | rider-bff | One route, one matrix call, all tiers (§5.1); p99 < 200 ms inside pricing. Returns one `QuoteOffer{quote, signed_quote}` per tier; a code that does not apply prices every tier without it and sets `promo_rejected_reason` |
| `ClaimQuote(quote_id, request_id, rider_id, signed_quote?)` | trip (CreateTrip) | Verifies the quote and reserves its promo (§5.3); idempotent by `request_id`. Returns the signed quote. Single use is enforced by trip (`trip_quotes`). `signed_quote` is the client's copy, used when the stored one is gone (§6) |
| `GetQuoteKeys(include_retired)` | trip | Ed25519 public keys by `kid`: active ones for booking, all historical ones for audit |
| `FinalizeFare(quote_snapshot, actuals, billable_waiting_s, changes[], params_version?)` | trip finaliser | Pure; §5.5. Trip applies its own grace (TRP-P-04) before passing waiting time. `params_version` set only when replaying a dispute |
| `ReviewFare(quote_snapshot, actuals, billable_waiting_s, params_version, correction, arrival_verified)` | payments (refund fare review) | Pure, writes nothing: the `FinalizeFare` computation at the recorded parameter version with one input corrected (§5.7). Returns the original and corrected fare lines |
| `ListVouchers(rider_id)` | rider-bff | The rider's refund vouchers: amount left, expiry, state (PAY-BR-18) |
| `CancelVoucher(refund_id, rider_id)` | payments | Cancels a refund's voucher, issued, unused and unexpired, so payments sends the refund by bank transfer (PAY-BR-31; `VOUCHER_NOT_CONVERTIBLE`); one already cancelled answers the same |
| `GetFeeSchedule(city, tier, params_version?)` | trip | Cancellation, no-show and waiting fees; §5.6 |
| `GetSurgeMap(city, tier)` | driver-bff (DRV-FR-12), ops-bff (the live map) | Res-7 cells with multiplier ≥ 1.1; edge-cached 30 s |
| `CheckPromo(rider_id, code, city)` | nobody yet: the app learns it from a new quote with the code | Eligibility check when a rider types a code |
| `GetServiceTypeRegistry()` | driver-supply, location | The service type registry (`SVC-P-11`, ADR-0020 r2): every type's ID, mask bit, behaviour class, family and retired flag, with the set version. Read at start and every 30 s by each pod; the BFFs get families through `GetCatalog` |
| `GetCatalog(city or point, language)` | rider-bff, driver-bff | Service types the city offers, in order, with names, promise, seats and picture keys (SVC-FR-01, ADR-0020); from set `pricing.catalog`, edge-cached per city and version; a point outside the area → `OUT_OF_SERVICE_AREA` |

`ErrorInfo.reason`: `NO_ROUTE`, `OUT_OF_SERVICE_AREA`, `TIER_NOT_OFFERED`, `QUOTE_EXPIRED`, `QUOTE_INVALID`,
`QUOTE_RIDER_MISMATCH`, `PROMO_INVALID`, `PROMO_NO_LONGER_VALID`, `PROMO_BUDGET_EXHAUSTED`.

### Key messages (abridged)
```protobuf
message Quote {
  string quote_id = 1;  string kid = 2;          // signing key id
  string rider_id = 3;  string city = 4;  string tier = 5;
  LatLng pickup = 6;    LatLng dropoff = 7;  string pickup_point_id = 8;
  RouteSummary route = 9;                        // distance_m, duration_s, polyline, toll plazas on route
  int32 pickup_eta_s = 10;
  FareLines fare = 11;                           // base, distance, time, surge, booking fee, tolls, surcharges, promo
  int64 total_minor = 12;                        // rider total (RM 0.10 rounded)
  int64 total_low_minor = 13;  int64 total_high_minor = 14;  bool is_range = 15;  // PRC-FR-04
  double surge_multiplier = 16;  string surge_version = 17;
  string params_version = 18;  string tile_version = 19;  string speed_version = 20;  string eta_model_version = 21;
  string promo_campaign_id = 22;  int64 promo_discount_minor = 23;
  int64 created_at_ms = 24;  int64 expires_at_ms = 25;   // epoch ms: deterministic bytes for the signature
  repeated CarriedItem carried = 26;             // earlier cash cancellation fees collected on this trip (PAY-BR-13)
  int64 carried_minor = 27;                      // included in total_minor, never surged, discounted or commissioned
  int32 dispatch_region_id = 28;                 // dispatch partition for the pickup (trip copies it to the job)
  bool no_supply = 29;                           // no driver of this tier nearby: "no cars nearby", still bookable
  PromoTerms promo = 30;                         // the campaign's terms, so FinalizeFare recomputes without a lookup
  int64 est_driver_net_minor = 31;               // the offer's worth to the driver (DSP-FR-04)
  string voucher_id = 32;  int64 voucher_minor = 33;  // refund voucher applied (PAY-BR-18): after promo, at most this much
  string voucher_refund_id = 34;                 // the refund the voucher pays, for the ledger's voucher liability
  repeated string pickup_zone_ids = 35;          // maps zones of the pickup: trip's waiting rules (TRP-P-04, 05)
}
message CarriedItem { string from_trip_id = 1; string kind = 2; int64 amount_minor = 3; }
message SignedQuote { bytes quote = 1; bytes signature = 2; }   // Ed25519 over the serialised Quote bytes

message Actuals {
  int32 matched_distance_m = 1;  int32 matched_duration_s = 2;  double match_confidence = 3;
  repeated TollCrossing tolls = 4;  string tile_version = 5;
}
message FareBreakdown { FareLines rider = 1; DriverLines driver = 2; int64 rider_total_minor = 3;
  int64 driver_net_minor = 4; int64 topup_minor = 5; repeated string flags = 6; string params_version = 7;
  string voucher_id = 8; string voucher_refund_id = 9;
  repeated CarriedItem carried = 10; }                   // the quote's carried items, so the ledger closes each one
```
The signature covers the exact bytes stored in `trips.quote_snapshot`, so trip and auditors verify what was shown.

## 3. Data model

### Postgres (schema `pricing`, Aurora `platform`)
Tables in `services/pricing/migrations`; fare rules, surge curves, the catalog and the registry are parameter sets (§8).

| Table | Holds | Rules |
|---|---|---|
| `quote_signing_keys` | Public keys | Kept for ever, so a quote can be checked years later |
| `toll_rates` | Price per plaza, or per pair of entry and exit, vehicle class, valid from | **Empty, and only SQL can fill it** (§12) |
| `promo_campaigns` | Code, kind, value, cap, who may use it, budget and spent | Spent never passes the budget, except where a shown price is honoured |
| `promo_redemptions` | One row per claimed quote with a promo: `RESERVED`, `CONSUMED`, `RELEASED` | `over_budget` marks the honoured ones |
| `promo_blocks` | Riders that trust-safety has blocked from promos | Until every flag is cleared |
| `vouchers` | Refund vouchers (PAY-BR-18): `ISSUED`, `RESERVED`, `CONSUMED`, `EXPIRED`, `CANCELLED` | A grant, never a balance. One live voucher per refund; what is left of a used one becomes a new one with the same refund |

Promo budget is in Postgres, not Valkey: a budget is money and must not be lost on a cache failover.

### Valkey keys (`valkey-geo`)

| Key | Type | Content / TTL |
|---|---|---|
| `q:{quote_id}` | String | `SignedQuote` bytes · `PRC-P-01` + 1 min |
| `dem7:{cell7}:{minute}` | Hash | `book:{tier}` booking counters, `nodrv:{tier}` unmet demand · 30 min |
| `dem7h:{cell7}:{minute}` | HyperLogLog | distinct riders who quoted · 30 min |
| `dem7:{cell7}:seen:{event_id}` | String | consumer de-duplication of a counted event · 30 min |
| `prq:{trip_id}` | String | `cell7|tier` of a booking, so `NoDriverFound` (which has no pickup) counts in the right cell · 30 min |
| `sup7:{cell7}:{minute}` | Hash | read only: available drivers per tier, written by location's supply sampler |
| `surge:{city}:{tier}` | Hash | `cell7 → multiplier×10` plus fields `_ver` and `_at` (ms) · no TTL, rewritten every interval |
| `ecap:{city}` | String | present = city emergency cap on (`PRC-P-08`). Set by hand (`SET ecap:KUL 1`): no screen or call yet |
| `lease:{pricing:surge:<city>}` | String | leader lease for the surge computation (`valkeyx.Periodic`) · 15 s, renewed every 5 s |
| `vch:{rider_id}` | String | the rider's `ISSUED` vouchers (protobuf), rewritten after every voucher change · no TTL; deleted when none; a miss quotes without a voucher |
| `carry:{rider_id}` | String | the rider's `OPEN` carried items from `RiderOutstandingChanged` and its `at_ms` (protobuf); an older event never replaces a newer one · no TTL; an empty list stays as a marker of the event time |

### Service type registry (ADR-0020 revision 2)
Parameter set `pricing.service_types` (ADR-0018, four-eyes, global), `SVC-P-11`. It says which service types exist;
it does not say where they are offered (the catalog) or who may serve them (driver-supply's rules).

```json
{ "Types": [
    { "ID": "car",      "Bit": 0, "Class": "car", "Family": "standard" },
    { "ID": "car_plus", "Bit": 1, "Class": "car", "Family": "standard" },
    { "ID": "car_xl",   "Bit": 2, "Class": "car", "Family": "standard" } ],
  "Families": ["standard"] }
```
The default is the launch registry above, the bits `tier_mask` has used since the start. On every version, stored or
proposed, the validator refuses an ID or bit used twice, a bit outside 0–31, a malformed ID, a class the code does not
have and an unknown family. On a proposal and its approval it also compares with the active version
(`params.Def.Change`) and refuses: a type removed (retire it with `"Retired": true` instead,
keeping its bit); an existing type's bit or class changed; a retired type brought back. Classes are
`svctypes.Classes`, at launch only `car`; IDs match `^[a-z][a-z0-9_]{1,30}$`. A retired type is dropped from the
catalog's answers and the masks, without a catalog change.

Shared reader: `internal/svctypes` holds the registry type, the launch default and a `Reader` that calls
`GetServiceTypeRegistry` at start (3 s budget) and then every 30 s, in every pod. It polls rather than consuming
`platform.params.activated.v1`, because a consumer group would deliver the event to one pod only. If pricing cannot be
reached, or answers with a registry that does not validate, it keeps the last registry it read, or the launch default
at a cold start. `Mask(ids)`, `Names(mask)` and `Has` skip IDs and bits they do not know instead of failing
(SVC-BR-09). It replaced `driverstate.Tiers`.
Sets that name types (the catalog here, `driver-supply.service_rules`) check them against the registry only on a
proposal and its approval (`CheckTypes` through `params.Def.Change`), never when a stored version loads, so a type
retired since, or a registry a pod could not read yet, never stops a service from starting.

### Service type catalog (ADR-0020)
Parameter set `pricing.catalog` (ADR-0018, four-eyes), one set with a map of cities (`domain.Catalog`):

```json
{ "Cities": { "KUL": { "Default": "car", "Types": [
    { "ID": "car", "Names": {"en": "Just Go", "ms": "Just Go", "zh": "Just Go"},
      "Promise": {"en": "The nearest good car at a fair price", "ms": "...", "zh": "..."}, "Seats": 4,
      "Lead": "perodua-bezza", "Pictured": ["perodua-bezza", "perodua-myvi", "proton-saga"],
      "PicturedNames": ["Perodua Bezza", "Perodua Myvi", "Proton Saga"] },
    { "ID": "car_plus", "Names": {"en": "Standard | Plus"}, "Seats": 4, "Lead": "honda-civic", "...": "..." },
    { "ID": "car_xl", "Names": {"en": "Standard | 6 Seats", "ms": "Standard | 6 Tempat Duduk"}, "Seats": 6,
      "Lead": "perodua-alza", "...": "..." } ] } } }
```
The validator refuses a duplicate, a missing English name or promise, a type with no fare table in the `pricing` set in force,
a picture key not in `internal/carpics` (a test keeps
that list equal to `design/cars/models.json`), a lead that is not pictured, and a default not on the list. A type is
offered when the catalog lists it and the city quotes it (`City.Tiers`); if the default is not offered, the first type
is. `CreateQuotes` with empty `tiers` quotes the offered types in catalog order; a type not offered is refused with
`INVALID_ARGUMENT` / `TIER_NOT_OFFERED`. Names fall back to English.

## 4. Events

Written: `PromoRedeemed`, `PromoConsumed`, `PromoReleased`, `VoucherIssued`, `VoucherConsumed`, `VoucherExpired`,
`VoucherCancelled` in `pricing.promo.lifecycle.v1` through the outbox; `SurgeUpdated` in `pricing.surge.updated.v1`,
straight after each round.

Read, each in its own group:

| Group | From | Effect |
|---|---|---|
| `prc-demand` | trip: a booking; dispatch: `NoDriverFound` | Counts demand, and unmet demand (`PRC-P-14`) |
| `prc-promo` | trip: booked, final fare, cancelled (**also when no driver was found**); trust-safety: `BLOCK_PROMO` | Names the trip on a reservation or makes it, uses it, gives it back; blocks a rider's promos (SAF-BR-05) |
| `prc-carry` | payments: `RiderOutstandingChanged` | The open cancelling fees of a cash rider, for the next quote |
| `prc-voucher` | payments: `Refunded` to a voucher, `RefundRedirected`; trip as for promos | Issues, reserves, uses or gives back a voucher |

All topics: [system map](../02-hla/system-map.md#2-events).

Pricing does **not** consume raw pings. Supply comes from location's sampler (`sup7:*`, location TSD §5.7).

## 5. Key algorithms

### 5.1 CreateQuotes (latency path)
```mermaid
flowchart LR
  A["Validate area and pickup<br/>maps.LookupZones"] --> B{"in parallel"}
  B --> R["maps.Route<br/>pickup to dropoff"]
  B --> N["location.NearbySupply<br/>then maps.Matrix to pickup"]
  B --> S["surge from in-memory map<br/>refreshed by SurgeUpdated"]
  B --> P["promo eligibility<br/>cached campaigns + redemptions"]
  R & N & S & P --> F["fare per tier<br/>pure function"]
  F --> G["sign each quote Ed25519"] --> W["pipeline SET q:id"] --> D["demand HLL add"]
```
- Deadlines: zones 20 ms, route 120 ms, supply + matrix 120 ms; total budget inside pricing 200 ms p99.
- **One route for all car tiers** (same costing); a motorcycle tier, if launched (REG-07), adds one route call.
- Pickup ETA per tier = min corrected matrix ETA among that tier's nearest candidates; no supply → tier shown as
  "no cars nearby" (still bookable; dispatch keeps searching per TRP-P-06).
- **Range quotes (PRC-FR-04):** when `maps.Route` returns ETA `confidence < PRC-P-15` or a degraded (haversine) result,
  compute the fare at `eta_p50` and `eta_p90`; `total_minor` = high bound, `is_range=true`.
- Airport surcharge from `maps.LookupZones` and `PRC-P-09`. No-pickup zones (RID-FR-12) are not built.
- Fare arithmetic in `int64` sen through `internal/money`; rider total rounded to RM 0.10 at the end only (PRC-BR-12).
- **Carried fees (PAY-BR-13):** read `carry:{rider_id}` (one `GET`, in the parallel step) and add the items as a
  separate "previous cancellation fee" line on every tier, after rounding (fees are already whole RM 0.10 amounts).
  If Valkey is unavailable, quote without them; they stay open and are collected on a later trip.
- **Refund vouchers (PAY-BR-18):** read `vch:{rider_id}` in the same parallel step. The voucher that expires first is
  applied to every tier after the promo and the carried fees: `voucher_minor = min(amount, rounded total)`, rounded down to
  RM 0.10, and the total drops by that much. Vouchers stack with promos (a voucher is the rider's refund, not marketing). A
  Valkey miss quotes without the voucher; it stays usable. When a claim finds that the quoted voucher is used up, it
  refreshes the cache from Postgres, so the next quote is right.

### 5.2 Quote signing and keys
- Each quote carries `kid` = `q-` and 12 hex digits of the key's SHA-256. The private key comes from `PRICING_SIGNING_SEED`
  locally and will come from KMS in AWS, with a new key every month. The public key is registered at start and never
  deleted.
- `GetQuoteKeys` serves active public keys; trip caches them and also ships them in its config as a fallback, so it can
  verify quotes even when pricing is down (trip TSD §6).

### 5.3 ClaimQuote — single use and promo budget
After the signature, the time and the rider are checked, a quote without promo or voucher is done: no database. Otherwise one
transaction:
1. lock the campaign's row;
2. a reservation for this quote that is already there → the same answer (retry);
3. not running → `PROMO_NO_LONGER_VALID`; the rider has used it up → the same; over the budget → `PROMO_BUDGET_EXHAUSTED`;
4. add the discount to `spent`, write the reservation and `PromoRedeemed`; reserve the voucher in the same way.

- The `FOR UPDATE` takes the campaign row lock first, so claims on one campaign run one at a time and every check
  that follows sees every earlier claim (READ COMMITTED takes a new snapshot per statement). ~50 claims/s is far below
  what one hot row can take. `pgdb.InTx` retries serialisation failures and deadlocks.
- On `PROMO_*` errors trip returns them to the app, which re-quotes; the rider never pays a price they did not see
  (RID-BR-04).
- **Orphaned reservations:** trip calls `ClaimQuote` before its own transaction. If that transaction fails (for example
  `ACTIVE_TRIP_EXISTS`) and is never retried, the reservation has no `trip_id`. A sweeper releases reservations still
  without `trip_id` after 15 min and gives the amount back to the budget. A retry with the same `request_id` reuses
  the reservation.
- Limits per device, phone and card (PRC-BR-11) are not built; trust-safety blocks promos for a rider whose device or number
  range has too many new accounts (SAF-BR-05).
- **Degraded path:** if `ClaimQuote` is unavailable, trip verifies the signature locally and books. The `prc-promo`
  consumer then inserts the redemption from `TripRequested` (idempotent on `quote_id`) **even if the budget is
  exceeded**, setting `over_budget=true`. Honouring the shown price wins over the budget cap; overruns are reported
  to finance. Single use is always enforced by trip's `trip_quotes` table (trip TSD §3), in both paths.
- `FareFinalized` → `CONSUMED` with the final discount; `TripCancelled`, also of a search that found nobody → `RELEASED`,
  and the budget gets it back.
- **Vouchers:** a quote with `voucher_id` reserves it in the same transaction (`ISSUED → RESERVED`, `quote_id` set;
  `RESERVED` on the same quote is an idempotent retry; anything else → `VOUCHER_NO_LONGER_VALID`, and the app re-quotes).
  Vouchers have no budget row, so the degraded path reserves from `TripRequested`. If that voucher was meanwhile used on
  another trip, the shown price still stands (RID-BR-04). That completion debits the voucher liability, which the ledger's
  nightly check shows when it goes below zero; booking it as `expense:promo` is not built. Orphaned reservations return to
  `ISSUED` with the promo sweeper.
- **Expiry:** a job every minute, on one pod, moves `ISSUED` vouchers past `expires_at` to `EXPIRED` and
  writes `VoucherExpired`; a `RESERVED` voucher is left to its trip.

### 5.4 Surge (PRC-BR-06..08)
Runs every `PRC-P-05` on one elected instance per city (`valkeyx.Periodic`, lease `lease:{pricing:surge:<city>}`);
~600 res-7 cells per large city × tiers, so one instance per city is ample. Each round is a root span `job
pricing:surge:<city>`, so `SurgeUpdated` carries a `traceparent` like request-driven events.
1. For each cell and tier over the last `PRC-P-06`:
   `demand = book(tier) + PRC-P-13 × distinct_quoting_riders + PRC-P-14 × no_driver_found`;
   `supply = mean(available drivers in sup7 samples)` over the minutes in which the sampler wrote any cell of the
   city (a minute with no sample anywhere is a sampler gap, not zero supply; no sample in the whole window → the
   round is skipped and the map left as it is); both smoothed with the 6 neighbours (k=1 ring, weight 0.5).
2. `ratio = demand / max(supply, 1)` → target multiplier from the piecewise-linear **surge curve** (parameter set).
3. Round to 0.1; limit change to ±0.2 per interval; floor 1.0; cap `PRC-P-07`; if the city emergency cap is on, cap
   `PRC-P-08` immediately (no smoothing on the way down).
4. Write `surge:{city}:{tier}` in one `MULTI` with a new `_ver`; produce `SurgeUpdated` with changed cells.
- Quoting pods keep the surge map in memory and re-read it when `_ver` changes, checked every second (one `HGET` per
  city and tier). This replaces consuming `SurgeUpdated`: it is as fresh, needs no consumer group per pod and cannot
  miss an update. `SurgeUpdated` remains for driver-bff and the lake. A quote records the `surge_version` it used.
- If the leader dies, its lease ends in 15 s and another takes over; multipliers stay at their last value (stale surge is
  safe: frozen in quotes, bounded by caps). If no update for 5 min, quoting decays multipliers toward 1.0 by 0.2 per minute.

### 5.5 FinalizeFare (PRC-BR-01..05, 09, 12)
Pure function in `internal/domain/fare`, inputs: signed snapshot, `Actuals`, waiting seconds, accepted changes, and the
parameter version recorded in the quote.

| Step | Rule |
|---|---|
| 1. Low confidence | `match_confidence < PRC-P-17` or no actuals → use the upfront fare (high bound for a range), skip steps 3–4 and the top-up, flag `LOW_MATCH_CONFIDENCE` (PRC-BR-04) |
| 2. Base | Upfront fare from the snapshot (`total_minor` lines) |
| 3. Range | Range quote → recompute on actuals, clamp to `[low, high]` (PRC-FR-04) |
| 4. Short trip | `matched_distance < 0.7 × quoted` → recompute on actuals, upfront fare is the ceiling (PRC-BR-03) |
| 5. Changes | Each confirmed destination change replaces the fare from the change point with its re-quote (PRC-BR-02a). **Not built** |
| 6. Tolls | Charge rider for crossings that are on the planned route or a confirmed change; others go to the driver line as not reimbursed and flag `UNPLANNED_TOLL` (PRC-BR-09) |
| 7. Waiting | `billable_waiting_s / 60 × PRC-P-11` (grace already removed by trip), from the snapshot's parameter version (PRC-BR-10) |
| 8. Driver top-up | If `matched_duration > PRC-P-12 × quoted` and `matched_distance ≤ PRC-P-16 × quoted` (no unexplained deviation): `topup = (matched_min − quoted_min) × per_min` (PRC-BR-05; see note) |
| 9. Promo | Discount from the reservation, recomputed if the fare fell (percent promos) and never above the reserved amount |
| 9a. Carried fees | Copied unchanged from the snapshot's `carried` items; not affected by any step above |
| 10. Round | Rider total to RM 0.10; driver lines and commission in sen |
| 11. Voucher | `min(voucher_minor, rounded total)`, rounded down to RM 0.10, as a separate line (`FareLines.voucher_minor`) funded by the voucher; the driver lines are unchanged (the ledger pays the driver from the voucher liability, as from promo expense). The breakdown names the voucher and its refund (`FareBreakdown.voucher_id`, `voucher_refund_id`) |

Top-up note: as in the FSD worked example (34 − 20 = 14 min), the **whole excess over the quoted duration** is paid
once the ratio is crossed. The ratio is a trigger, not a deductible. The top-up goes to the driver lines only; the
rider total is unchanged.

Output lines map 1:1 to ledger posting templates (payments-ledger TSD §5.6), so the ledger never re-derives prices.

### 5.6 Fee schedules
`GetFeeSchedule` returns `PRC-P-10/11` plus the commission rate for the city and tier, with the version they belong to. Trip asks
with the version of the quote, so a trip keeps the fees it was booked with (TRP-BR-13). Without a version the answer is the
fees of now.

### 5.7 ReviewFare (PAY-BR-14 fare review)
Runs the §5.5 function at the quote's recorded parameter version with exactly one input replaced, then returns both
results and whether the correction has evidence; payments stores them as the refund's evidence and refunds the
rider-total difference, with the commission difference as the platform's share. Corrections:

| `correction` | Replaced input | Evidence (for automatic approval) |
|---|---|---|
| `ROUTE_DETOUR` | Matched distance and duration → the snapshot's planned route (the upfront fare stands, no short-trip or top-up step on the detour) | Actuals present, at or above `PRC-P-17` match confidence, and longer than the planned route |
| `UNPLANNED_TOLL` | Crossings not on the planned route or a confirmed change are removed | Actuals with at least one crossing. Step 6 already charges the rider only planned crossings, so this usually finds no difference |
| `FALSE_WAITING` | Billable waiting → 0 when the arrival was not geofence-verified (`ARRIVAL_UNVERIFIED`); a verified arrival keeps it | None: an unverified arrival proves nothing either way, so the result is a suggestion for the agent. Recomputing arrival from the trace is later work |
| `NONE` | Nothing; used to check that the stored fare reproduces (it must, NFR §3 invariant 5) | — |

The correction kinds are code, because each changes the computation; the reason catalog (`PAY-P-14`) names which kind
a reason uses, and its validator refuses a kind pricing does not know. `ReviewFare` reads only the request and the
parameter store, so it cannot change a trip or a promo.

## 6. Failure modes and degradation

| Failure | Behaviour |
|---|---|
| maps routing down | `maps.Route` returns its haversine fallback flagged degraded → range quotes, "estimated" label (F8) |
| maps matrix or location down | Pickup ETA from city speed factor × straight-line distance to the nearest sampled supply; still quotes (built: quotes without a pickup ETA) |
| `valkey-geo` shard failover | Quote write retried once; if it fails, quote is still returned (signed) and `ClaimQuote` falls back to verifying the signature without the stored copy |
| Surge leader lost | The lease ends in 15 s; stale surge then decay after 5 min (§5.4) |
| Postgres `platform` failover | Quotes continue (rules cached in memory); `ClaimQuote` with a promo returns `UNAVAILABLE` → trip uses the degraded path (§5.3) |
| pricing down for a refund fare review | payments sends the request to the agent queue (HLA F21) |
| Valkey miss on `vch:` | Quote without the voucher; it stays `ISSUED` and is applied on a later quote |
| pricing fully down | Trip books from signed quotes (local verification); finaliser retries and then uses its sweeper fallback (TRP-BR-10). Registry readers keep the last registry (or the launch default); only a type added meanwhile is late |

## 7. SLOs, capacity and scaling
- `CreateQuotes` p99 < 200 ms inside pricing (NFR §2 quote p99 300 ms end to end); `ClaimQuote` p99 < 30 ms;
  `FinalizeFare` p99 < 10 ms (no I/O except cached tolls).
- Peak ~500 quote requests/s × 3 tiers → ~1.5k signatures/s (Ed25519 ≈ 20 µs each) — negligible CPU.
- Valkey: ~2k writes/s (quotes, HLL, counters). Postgres: ~50 claims/s at peak, a few with promos.
- 3 pods min, HPA to 15 on CPU; stateless except the per-city surge leader.

## 8. Configuration (parameters owned)
Three sets in `internal/params`, all changed by two people:

| Set | Holds |
|---|---|
| `pricing` | `PRC-P-01..17`: per city the fares and fees of each type, surge curve and caps, airport surcharge |
| `pricing.catalog` | Which types a city offers, in which order, with names, promise, seats and pictures (SVC-FR-01) |
| `pricing.service_types` | Which types exist (`SVC-P-11`) |

A quote records the version it was made with (`pricing@/v3`); the final fare and a review read that version back. **Plus**
has its own base, distance and time price and its own minimum; cancelling, no-show and waiting cost the same as Just Go
(PRC-P-02a, SVC S5).

## 9. Observability
`rh_pricing_quotes_total`, `rh_pricing_quote_latency_seconds`, `rh_pricing_claims_total`, `rh_pricing_eta_fallback_total`,
`rh_pricing_surge_multiplier{city,tier}`, `rh_pricing_surge_compute_age_seconds`, `rh_pricing_promo_over_budget_total`,
`rh_pricing_final_vs_quote_ratio`, `rh_pricing_topup_minor_total`, `rh_pricing_flag_total{flag}`. Watch for: surge older
than three rounds, and a final fare that drifts away from the quotes.

## 10. Security and privacy
- Only rider-bff calls `CreateQuotes`, and only for the rider of the token; only trip calls `ClaimQuote` and `FinalizeFare`;
  only payments calls `ReviewFare` and `CancelVoucher` (SPIFFE ID, `internal/rpcpolicy`).
- Quotes hold pickup and destination (P1); copies in Valkey end with the quote; logs carry `quote_id` only.

## 11. Testing
- **Golden fare tests:** a table of quote snapshots + actuals + expected breakdowns, including the FSD §5 worked
  example; any change to fare code must keep goldens or bump the parameter version.
- Property tests: final rider total ≤ upfront total (high bound for ranges) unless there is a rider change, waiting fee or
  rider-requested toll route (PRC-BR-02); rounding never moves the total by more than RM 0.05; and the ledger identity
  `(rider_total − carried_fees) + promo + top-up = driver_net + commission + booking_fee + surcharges + rounding` always
  holds (payments-ledger TSD §5.6).
- Concurrency: 200 parallel `ClaimQuote` on one promo with budget for 50 → exactly 50 reserved.
- Surge: smoothing, steps, caps, emergency cap and decay. Vouchers: once per refund, a second claim refused, part used with
  a rest, given back, expired. To do: replaying a month of stored fares, which must come out the same.

## 12. Built and not built
Built: everything above that is not marked. `pricing serve | migrate | seed-promo`, gRPC `:9500`, admin `:9501`, `make
run-pricing`. Campaigns are made with `pricing seed-promo -code X -kind PERCENT|FIXED -value N` (local only). Without
`PRICING_MAPS_ADDR` a stand-in gives straight lines × 1.35 at 25 km/h. Measured locally: a claim with a promo ~5 ms; the
SLOs of §7 are not measured under load.

| Not built | Needs |
|---|---|
| Toll rates, so no fare has tolls (PRC-FR-06) | The list of plazas and prices, and a way for ops to keep it |
| A new quote during the ride (`RequoteForChange`, step 5) | Change of destination (TRP-FR-06) |
| Ops calls for promo campaigns and for the emergency cap (PRC-BR-08) | The ops web app |
| No-pickup zones and pickup points in a quote | MAP-5 |
| Limits per device and card for promos (PRC-BR-11), promos for a first trip only | Product |
| The `SYNTHETIC` type for production checks | AWS phase |

## 13. Open questions
1. Real surge curve, demand weights (`PRC-P-13`, `PRC-P-14`) and caps — needs a dispatch/pricing simulation with demand data.
2. Toll data source and update process (open vs. closed systems, RFID/TNG classes) [PRC open question 4].
3. Whether SST lines apply to booking fee or commission [REG-09] — adds lines to `FareLines` and posting templates.
4. Show the multiplier or a "fares are higher" banner (PRC-BR-07) — product decision; both supported.
