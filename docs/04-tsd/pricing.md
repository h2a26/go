# TSD — Pricing (`pricing`)

| | |
|---|---|
| Status | Draft — built locally (§12) |
| FSD | [Pricing](../03-fsd/02-pricing.md), [Trip lifecycle](../03-fsd/01-trip-lifecycle.md) (fees), [Rider](../03-fsd/05-rider.md) (promos), [Payments](../03-fsd/04-payments.md) (fare review, refund vouchers: PAY-BR-14, 18) |
| ADRs | 0002, 0004, 0007 |
| Stores | `valkey-geo` (quotes, surge, demand counters, voucher cache); Aurora `platform`, schema `pricing` (rules, tolls, promos, refund vouchers) |

## 1. Responsibilities
**Does:** quotes for every tier (upfront fare or range, pickup ETA, trip ETA), quote signing and single-use claim,
surge per H3 res-7 cell and tier, toll charges, airport and zone surcharges, promos and promo budgets, final fare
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
| `GetQuoteKeys(include_retired)` | trip, ops-bff (disputes) | Ed25519 public keys by `kid`: active ones for booking, all historical ones for audit |
| `RequoteForChange(trip_id, quote_snapshot, from_point, new_dropoff, stops[])` | trip (TRP-FR-06) | New quote from the current position; carries the original surge (PRC-BR-07) |
| `FinalizeFare(quote_snapshot, actuals, billable_waiting_s, changes[], params_version?)` | trip finaliser | Pure; §5.5. Trip applies its own grace (TRP-P-04) before passing waiting time. `params_version` set only when replaying a dispute |
| `ReviewFare(quote_snapshot, actuals, billable_waiting_s, params_version, correction, arrival_verified)` | payments (refund fare review) | Pure, writes nothing: the `FinalizeFare` computation at the recorded parameter version with one input corrected (§5.7). Returns the original and corrected fare lines |
| `ListVouchers(rider_id)` | rider-bff | The rider's refund vouchers: amount left, expiry, state (PAY-BR-18) |
| `CancelVoucher(refund_id, rider_id)` | payments | Cancels a refund's voucher, issued, unused and unexpired, so payments sends the refund by bank transfer (PAY-BR-31; `VOUCHER_NOT_CONVERTIBLE`); one already cancelled answers the same |
| `GetFeeSchedule(city, tier)` | trip | Cancellation, no-show and waiting fees; cached by trip per parameter version |
| `GetSurgeMap(city, tier)` | driver-bff (DRV-FR-12) | Res-7 cells with multiplier ≥ 1.1; edge-cached 30 s |
| `CheckPromo(rider_id, code, city)` | rider-bff | Eligibility check when a rider types a code |
| `GetServiceTypeRegistry()` | driver-supply, location | The service type registry (`SVC-P-11`, ADR-0020 r2): every type's ID, mask bit, behaviour class, family and retired flag, with the set version. Read at start and every 30 s by each pod; the BFFs get families through `GetCatalog` |
| `GetCatalog(city or point, language)` | rider-bff, driver-bff | Service types the city offers, in order, with names, promise, seats and picture keys (SVC-FR-01, ADR-0020); from set `pricing.catalog`, edge-cached per city and version; a point outside the area → `OUT_OF_SERVICE_AREA` |
| Admin: `ProposeParams`, `ApprovePromoCampaign`, `SetEmergencyCap(city, on)` | ops-bff | Four-eyes per OPS-BR-01. Turning the emergency cap **on** needs one approver (it only lowers prices and is time-critical); turning it **off** needs four-eyes |

`ErrorInfo.reason`: `NO_ROUTE`, `OUT_OF_SERVICE_AREA`, `RESTRICTED_PICKUP`, `QUOTE_EXPIRED`, `QUOTE_INVALID`,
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
```sql
-- fare rules, fees, surge curve and caps are internal/params sets (conventions §7):
-- PRC-P-01..17 per city/tier/zone, versioned, four-eyes.

CREATE TABLE quote_signing_keys (kid text PRIMARY KEY, public_key bytea NOT NULL, state text NOT NULL,
  activated_at timestamptz NOT NULL, retired_at timestamptz);   -- public keys kept forever for audit

CREATE TABLE toll_rates (                         -- PRC-FR-06; plaza geometry is owned by maps
  id uuid PRIMARY KEY, system text NOT NULL,      -- 'OPEN' (flat at plaza) | 'CLOSED' (entry/exit pair)
  entry_plaza_id text NOT NULL, exit_plaza_id text, vehicle_class smallint NOT NULL,
  amount_minor bigint NOT NULL, valid_from timestamptz NOT NULL, valid_to timestamptz,
  source text NOT NULL                            -- e.g. concessionaire notice reference
);
CREATE UNIQUE INDEX toll_rates_key ON toll_rates (entry_plaza_id, coalesce(exit_plaza_id,''), vehicle_class, valid_from);

CREATE TABLE promo_campaigns (
  id uuid PRIMARY KEY, code text UNIQUE, kind text NOT NULL,      -- 'PERCENT' | 'FIXED'
  value int NOT NULL, cap_minor bigint, eligibility jsonb NOT NULL, -- segment, city, tier, window, first_trip
  uses_per_rider int NOT NULL DEFAULT 1, budget_minor bigint NOT NULL, spent_minor bigint NOT NULL DEFAULT 0,
  state text NOT NULL, starts_at timestamptz NOT NULL, ends_at timestamptz NOT NULL,
  approved_by text, created_by text NOT NULL
);

CREATE TABLE promo_redemptions (                  -- one row per claimed quote that carries a promo
  quote_id text PRIMARY KEY, request_id text NOT NULL, trip_id uuid,   -- trip_id filled from TripRequested
  campaign_id uuid NOT NULL, rider_id uuid NOT NULL,
  device_id text, payment_fingerprint text, discount_minor bigint NOT NULL,
  state text NOT NULL,                            -- 'RESERVED' | 'CONSUMED' | 'RELEASED'
  over_budget boolean NOT NULL DEFAULT false, created_at timestamptz NOT NULL
);
CREATE INDEX promo_redemptions_rider ON promo_redemptions (campaign_id, rider_id) WHERE state <> 'RELEASED';

CREATE TABLE vouchers (                           -- refund vouchers (PAY-BR-18): a grant, never a balance
  id uuid PRIMARY KEY, refund_id uuid NOT NULL,   -- the refund it pays; a remainder voucher keeps the same refund_id
  parent_id uuid REFERENCES vouchers,             -- the voucher this remainder came from
  rider_id uuid NOT NULL, amount_minor bigint NOT NULL CHECK (amount_minor > 0),
  expires_at timestamptz NOT NULL,                -- from Refunded (payments applies PAY-P-13); a remainder keeps it
  state text NOT NULL,                            -- ISSUED | RESERVED | CONSUMED | EXPIRED | CANCELLED
  quote_id text, trip_id uuid, used_minor bigint, created_at timestamptz NOT NULL
);
CREATE UNIQUE INDEX vouchers_one_per_refund ON vouchers (refund_id) WHERE parent_id IS NULL;   -- idempotent issue
CREATE INDEX vouchers_rider_open ON vouchers (rider_id, expires_at) WHERE state IN ('ISSUED','RESERVED');
-- plus outbox, processed_events (conventions §4)
```
Promo budget is in Postgres, not Valkey: a budget is money and must not be lost on a cache failover.

### Valkey keys (`valkey-geo`)

| Key | Type | Content / TTL |
|---|---|---|
| `q:{quote_id}` | String | `SignedQuote` bytes · `PRC-P-01` + 1 min |
| `qs:{rider_id}` | String | last quote session (cell7, ts) — dedupes demand · 5 min |
| `dem7:{cell7}:{minute}` | Hash | `book:{tier}` booking counters, `nodrv:{tier}` unmet demand · 30 min |
| `dem7h:{cell7}:{minute}` | HyperLogLog | distinct riders who quoted · 30 min |
| `dem7:{cell7}:seen:{event_id}` | String | consumer de-duplication of a counted event · 30 min |
| `prq:{trip_id}` | String | `cell7|tier` of a booking, so `NoDriverFound` (which has no pickup) counts in the right cell · 30 min |
| `sup7:{cell7}:{minute}` | Hash | read only: available drivers per tier, written by location's supply sampler |
| `surge:{city}:{tier}` | Hash | `cell7 → multiplier×10` plus fields `_ver` and `_at` (ms) · no TTL, rewritten every interval |
| `ecap:{city}` | String | present = city emergency cap on (`PRC-P-08`) |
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
The validator refuses a duplicate, a missing English name or promise, a type with no fare table in the `pricing` set in force, a picture key not in `internal/carpics` (a test keeps
that list equal to `design/cars/models.json`), a lead that is not pictured, and a default not on the list. A type is
offered when the catalog lists it and the city quotes it (`City.Tiers`); if the default is not offered, the first type
is. `CreateQuotes` with empty `tiers` quotes the offered types in catalog order; a type not offered is refused with
`INVALID_ARGUMENT` / `TIER_NOT_OFFERED`. Names fall back to English.

## 4. Events

| Produces | Topic | Notes |
|---|---|---|
| `SurgeUpdated(city, tier, version, changed cells)` | `pricing.surge.updated.v1` | Direct produce after each interval (not outbox; Valkey is the source) |
| `PromoRedeemed`, `PromoConsumed`, `PromoReleased` | `pricing.promo.lifecycle.v1` (new) | Outbox, keyed by campaign; finance read model and lake. `PromoRedeemed.over_budget` marks degraded-path overruns |
| `VoucherIssued{voucher_id, refund_id, rider_id, amount_minor, expires_at, parent_id?}`, `VoucherConsumed{voucher_id, refund_id, trip_id, used_minor}`, `VoucherCancelled{voucher_id, refund_id, amount_minor}`, `VoucherExpired{voucher_id, refund_id, amount_minor}` | `pricing.promo.lifecycle.v1` | Outbox, keyed by rider; ledger (`led-voucher`), lake. A remainder after a part use is a new `VoucherIssued` with `parent_id` (no ledger posting: the liability is already there) |
| `ParamsActivated` | `platform.params.activated.v1` | Fare rules, fees, surge curve; `pricing.catalog`; `pricing.service_types` (readers poll rather than consume it) |

| Consumes | Group | Effect |
|---|---|---|
| `trip.trip.lifecycle.v1` `TripRequested` | `prc-demand` | `HINCRBY dem7:{cell7}:{min} book:{tier} 1` |
| `trip.trip.lifecycle.v1` `TripRequested` | `prc-promo` | Attach `trip_id` to the reservation, or create it if the booking used local quote verification (§5.3) |
| `trip.trip.lifecycle.v1` `FareFinalized`, `TripCancelled` | `prc-promo` | `RESERVED → CONSUMED` or `RELEASED` |
| `safety.case.lifecycle.v1` `RiskFlagged{BLOCK_PROMO}` | `prc-promo` | Rider, device or payment fingerprint excluded from promos until cleared (SAF-BR-05) |
| `dispatch.offer.lifecycle.v1` `NoDriverFound` | `prc-demand` | Counted as unmet demand (weight `PRC-P-14`) |
| `payment.account.status.v1` `RiderOutstandingChanged` | `prc-carry` | Replace `carry:{rider_id}` with the rider's `CARRIED_FEE` items in state `OPEN` (items `COLLECTING` on a trip are not quoted again) |
| `payment.payout.lifecycle.v1` `RefundRedirected` | `prc-voucher` | A bank-transfer refund that failed or came back: insert its voucher as for `Refunded` (payments TSD §5.14) |
| `payment.charge.lifecycle.v1` `Refunded{destination=VOUCHER}` | `prc-voucher` | Insert the voucher (idempotent on `refund_id`), `VoucherIssued`, refresh `vch:` |
| `trip.trip.lifecycle.v1` `FareFinalized`, `TripCancelled` | `prc-promo` | Voucher `RESERVED → CONSUMED` (a remainder becomes a new `ISSUED` voucher) or back to `ISSUED` |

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
- Zone surcharges (airport, special zones) from `maps.LookupZones` result + `PRC-P-09`; restricted pickup → `RESTRICTED_PICKUP`
  with the nearest allowed pickup point (RID-FR-12).
- Fare arithmetic in `int64` sen through `internal/money`; rider total rounded to RM 0.10 at the end only (PRC-BR-12).
- **Carried fees (PAY-BR-13):** read `carry:{rider_id}` (one `GET`, in the parallel step) and add the items as a
  separate "previous cancellation fee" line on every tier, after rounding (fees are already whole RM 0.10 amounts).
  If Valkey is unavailable, quote without them; they stay open and are collected on a later trip.
- **Refund vouchers (PAY-BR-18):** read `vch:{rider_id}` in the same parallel step. The voucher that expires first is
  applied to every tier after the promo and the carried fees: `voucher_minor = min(amount, rounded total)`, rounded
  down to RM 0.10, and the total drops by that much. Vouchers stack with promos (a voucher is the rider's refund, not
  marketing). A Valkey miss quotes without the voucher; it stays usable.

### 5.2 Quote signing and keys
- Ed25519 private keys are generated offline, envelope-encrypted with KMS, decrypted into memory at pod start.
  Each quote carries `kid`. Keys rotate monthly; the old key stops **signing** at rotation but stays in the booking key
  set for 24 h (> quote TTL). Public keys are never deleted (`quote_signing_keys`), so a stored snapshot can be verified
  in a dispute years later.
- `GetQuoteKeys` serves active public keys; trip caches them and also ships them in its config as a fallback, so it can
  verify quotes even when pricing is down (trip TSD §6).

### 5.3 ClaimQuote — single use and promo budget
```sql
-- after verifying signature, expiry and rider_id; quotes without a promo return here (no DB work)
BEGIN;
SELECT budget_minor, spent_minor, state, starts_at, ends_at, uses_per_rider
  FROM promo_campaigns WHERE id = $campaign FOR UPDATE;      -- serialises claims on one campaign
SELECT state, trip_id FROM promo_redemptions WHERE quote_id = $quote;
                                                 -- RESERVED/CONSUMED → idempotent retry: return, change nothing
-- not running → PROMO_NO_LONGER_VALID
SELECT count(*) FROM promo_redemptions
 WHERE campaign_id = $campaign AND rider_id = $rider AND state <> 'RELEASED'; -- ≥ uses_per_rider → PROMO_NO_LONGER_VALID
-- spent + discount > budget → PROMO_BUDGET_EXHAUSTED (the degraded path reserves anyway, over_budget = true)
UPDATE promo_campaigns SET spent_minor = spent_minor + $discount WHERE id = $campaign;
INSERT INTO promo_redemptions (...) VALUES (..., 'RESERVED')
  ON CONFLICT (quote_id) DO UPDATE SET state = 'RESERVED', ...;  -- a RELEASED row is reserved again
INSERT INTO outbox ... PromoRedeemed;
COMMIT;
```
- The `FOR UPDATE` takes the campaign row lock first, so claims on one campaign run one at a time and every check
  that follows sees every earlier claim (READ COMMITTED takes a new snapshot per statement). ~50 claims/s is far below
  what one hot row can take. `pgdb.InTx` retries serialisation failures and deadlocks.
- On `PROMO_*` errors trip returns them to the app, which re-quotes; the rider never pays a price they did not see
  (RID-BR-04).
- **Orphaned reservations:** trip calls `ClaimQuote` before its own transaction. If that transaction fails (for example
  `ACTIVE_TRIP_EXISTS`) and is never retried, the reservation has no `trip_id`. A sweeper releases reservations still
  without `trip_id` after 15 min and gives the amount back to the budget. A retry with the same `request_id` reuses
  the reservation.
- Device, phone and payment-method abuse limits (PRC-BR-11) are checked in the same transaction against
  `promo_redemptions` columns.
- **Degraded path:** if `ClaimQuote` is unavailable, trip verifies the signature locally and books. The `prc-promo`
  consumer then inserts the redemption from `TripRequested` (idempotent on `quote_id`) **even if the budget is
  exceeded**, setting `over_budget=true`. Honouring the shown price wins over the budget cap; overruns are reported
  to finance. Single use is always enforced by trip's `trip_quotes` table (trip TSD §3), in both paths.
- `FareFinalized` → `CONSUMED` with the final discount; `TripCancelled` → `RELEASED` and `spent_minor` decremented.
- **Vouchers:** a quote with `voucher_id` reserves it in the same transaction (`ISSUED → RESERVED`, `quote_id` set;
  `RESERVED` on the same quote is an idempotent retry; anything else → `VOUCHER_NO_LONGER_VALID`, and the app
  re-quotes). Vouchers have no budget row, so the degraded path reserves from `TripRequested`. If that voucher was meanwhile
  used on another trip, the shown price still stands (RID-BR-04) and the discount is posted as `expense:promo`, not
  against the voucher (not built in slice A2: the completion debits the voucher liability, which then shows below
  zero for the A4 invariant check). Orphaned reservations return to
  `ISSUED` with the promo sweeper.
- **Expiry:** a nightly job (`pgdb.Periodic`, one pod) moves `ISSUED` vouchers past `expires_at` to `EXPIRED` and
  writes `VoucherExpired`; a `RESERVED` voucher is left to its trip. The job checks what is due, so a missed night
  catches up.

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
- If the leader dies, the lock expires in 30 s; multipliers stay at their last value (stale surge is safe: frozen in
  quotes, bounded by caps). If no update for 5 min, quoting decays multipliers toward 1.0 by 0.2 per minute.

### 5.5 FinalizeFare (PRC-BR-01..05, 09, 12)
Pure function in `internal/domain/fare`, inputs: signed snapshot, `Actuals`, waiting seconds, accepted changes, and the
parameter version recorded in the quote.

| Step | Rule |
|---|---|
| 1. Low confidence | `match_confidence < PRC-P-17` or no actuals → use the upfront fare (high bound for a range), skip steps 3–4 and the top-up, flag `LOW_MATCH_CONFIDENCE` (PRC-BR-04) |
| 2. Base | Upfront fare from the snapshot (`total_minor` lines) |
| 3. Range | Range quote → recompute on actuals, clamp to `[low, high]` (PRC-FR-04) |
| 4. Short trip | `matched_distance < 0.7 × quoted` → recompute on actuals, upfront fare is the ceiling (PRC-BR-03) |
| 5. Changes | Each confirmed destination change replaces the fare from the change point with its re-quote (PRC-BR-02a) |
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
`GetFeeSchedule` returns `PRC-P-10/11` plus commission rate for the city and tier at the **current** parameter version
with that version ID; trip stores the version used in the cancellation decision.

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
| Surge leader lost | Lock expires in 30 s; stale surge then decay after 5 min (§5.4) |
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
`PRC-P-01..17` via `internal/params`. The surge curve and fare rules are one parameter set per city and tier, so a fare
change and its surge curve activate together. Service types: the registry `pricing.service_types` (`SVC-P-11`) and the
offer `pricing.catalog` (SVC-FR-01), both four-eyes. Toll rates are data with `valid_from`, loaded by ops with four-eyes. Refund vouchers use payments' parameters only
(`PAY-P-13` arrives as `expires_at` in `Refunded`); pricing owns none for them.

## 9. Observability
`rh_pricing_quote_latency_seconds`, `rh_pricing_quote_range_ratio`, `rh_pricing_surge_multiplier{city,tier}` (histogram
over cells), `rh_pricing_surge_compute_age_seconds`, `rh_pricing_promo_spend_minor{campaign}`,
`rh_pricing_promo_over_budget_total`, `rh_pricing_final_vs_quote_ratio`, `rh_pricing_topup_minor_total`,
`rh_pricing_flag_total{flag}`.
Alerts: surge age > 3 intervals; range-quote ratio > 20% for 10 min (routing or ETA trouble); final/quote ratio p95
drifting > 5% week on week (quote model biased); promo spend > 90% of budget.

## 10. Security and privacy
- Ed25519 private keys never leave pod memory; KMS decrypt is allowed only for the `pricing` service role.
- Only rider-bff calls `CreateQuotes`; only trip calls `ClaimQuote`, `RequoteForChange` and `FinalizeFare` (Istio
  authorization by SPIFFE ID). Admin RPCs only from ops-bff with the staff identity in metadata, audited.
- Quotes contain pickup/dropoff (P1); Valkey copies expire with the quote; logs carry `quote_id` only.

## 11. Testing
- `SYNTHETIC` tier (production probes, [observability](../05-cross-cutting/observability.md) §8): its own fixed fare
  table, never surged, never promo-eligible, hidden from `CreateQuotes` for non-test riders.
- **Golden fare tests:** a table of quote snapshots + actuals + expected breakdowns, including the FSD §5 worked
  example; any change to fare code must keep goldens or bump the parameter version.
- Property tests: final rider total ≤ upfront total (high bound for ranges) unless there is a rider change, waiting
  fee or rider-requested toll route (PRC-BR-02); rounding never moves the total by more than RM 0.05; and the
  ledger identity `(rider_total − carried_fees) + promo + top-up = driver_net + commission + booking_fee + surcharges + rounding`
  always holds (payments-ledger TSD §5.6).
- Replay test: re-running `FinalizeFare` on a month of stored snapshots and actuals reproduces stored fares exactly.
- Concurrency: 200 parallel `ClaimQuote` on one promo with budget for 50 → exactly 50 reserved.
- Surge simulation: synthetic demand/supply traces; verify smoothing, caps, emergency cap and decay.

## 12. Implementation status
Built in `services/pricing` (`pricing serve | migrate | seed-promo`; gRPC `:9500`, admin `:9501`):
- **API:** `CreateQuotes`, `ClaimQuote`, `GetQuoteKeys`, `FinalizeFare`, `GetFeeSchedule`, `GetSurgeMap`,
  `CheckPromo`. Contracts in `rh.pricing.v1` (`pricing.proto`, `events.proto`); trip's `FareFinalized` event and
  `CreateTripRequest.signed_quote` were added for it.
- **Domain:** the `KUL-2026-12-01` parameter set (FSD values), fare lines in sen with rounding at the end, range
  quotes, `FinalizeFare` steps 1–4 and 6–10 (a range's top-up is measured against its p90 duration), surge demand,
  smoothing, curve, step, caps and decay, promo eligibility. Golden tests include the FSD worked example; rapid
  properties check the final ≤ upfront rule, rounding ≤ RM 0.05 and the ledger identity.
- **Quotes:** Ed25519 signing over deterministic proto bytes, `kid` = `q-` + 12 hex of the key's SHA-256. The key comes
  from `PRICING_SIGNING_SEED` locally (KMS later); its public key is registered in `quote_signing_keys` at start.
  Trip trusts `GetQuoteKeys` plus `TRIP_QUOTE_KEYS`, and verifies locally when pricing is unavailable.
- **Promos:** §5.3 as written, the `prc-promo` consumer (attach, degraded reserve over budget, consume, release) and
  the 15-min orphan sweeper (`pgdb.Periodic`). The campaign cache is reloaded every 30 s and on an unknown code at
  most every 2 s, so a new campaign applies at once. Quotes may still show a promo whose budget ran out in the last
  30 s; the claim refuses it with `PROMO_BUDGET_EXHAUSTED`.
- **Surge:** the per-city leader (`PRICING_SURGE_EVERY`, 60 s), `prc-demand` counting `TripRequested` and
  `NoDriverFound`, distinct quoting riders in `dem7h`, `SurgeUpdated`; emergency cap is read from `ecap:{city}`.
- **Maps:** `adapters/mapsclient` when `PRICING_MAPS_ADDR` is set: `LookupZones` for both points (both in one city's
  service area; the region is the pickup's), `Route` (p50/p90 after ETA correction, tolls as entry/exit pairs,
  `NO_ROUTE` → `NO_ROUTE` quote error), `Matrix` for pickup ETAs (drivers with no road are skipped) and
  `ListCityCells` at res 7 for surge. Without it, the stand-in `devmaps`: a KUL service area of 55 km, a KLIA zone,
  road distance = 1.35 × straight line at 25 km/h, p90 = 1.4 × p50, dispatch region by res-5 cell. Neither has toll
  plazas locally, so toll lines are only exercised by tests.
- **Final fare:** trip's finaliser sends the map-matched actuals (maps TSD §12), so a trace matched at or above
  `PRC-P-17` is billed by its matched distance and time.
- **Local:** `make run-pricing`, `make migrate-pricing`; `pricing seed-promo -code X -kind PERCENT|FIXED -value N`
  creates an active campaign (`ENV=local` only). Trip uses pricing when `TRIP_PRICING_ADDR` is set and the old
  stand-in otherwise.

Deviations from the sections above: pods poll the surge map's `_ver` instead of consuming `SurgeUpdated` (§5.4);
timestamps in `Quote` are epoch ms; the leader lease key is `lease:{pricing:surge:<city>}`; `qs:{rider_id}` is not used
(the HyperLogLog already de-duplicates riders).

Built in hardening round 1 (`docs/06-delivery/hardening.md`): caller allowlists by SPIFFE ID, `CreateQuotes` only for the
rider's own token, and the PRC-P parameters (cities, fare rules, surge curves) as the `pricing` set in
`internal/params` with four-eyes; a quote records the version ref (`pricing@/v3`), and `FinalizeFare` reads that
version back from the store, or one of the in-code versions quotes carried before it (`KUL-2026-12-01`).

Built on 2026-12-15 (ADR-0020 revision 2): the set `pricing.service_types` (`internal/svctypes.Registry`, with the
append-only checks through `params.Def.Change`), `GetServiceTypeRegistry` (callers driver-supply and location),
`GetCatalog` and `CreateQuotes` dropping types the registry does not have active and taking each type's family from it.
The catalog keeps an ignored `Family` field so versions stored before revision 2 still read and patch.

**Fare review (payments slice A1b, 2026-12-16):** `ReviewFare` (§5.7) shares `FinalizeFare`'s input resolution
(snapshot verified, parameter version loaded, upfront fare rebuilt and checked, tolls priced at crossing time) and
runs `domain.Review`: `Finalize` as it ran and again with one correction, plus whether the inputs are evidence for it.
Caller: payments only. Unit tests cover a detour on a range quote (replayed on the planned route), no evidence without
a confident match, a fixed fare that a detour never raised, unplanned tolls that were never the rider's, waiting
dropped on an unverified arrival (no evidence) and kept on a verified one, and an unknown correction.

**Refund vouchers (payments slice A2, 2026-12-16):** the `vouchers` table (migration `0003_vouchers.sql`; one voucher
per refund, one remainder per voucher), the `vch:{rider_id}` cache rewritten from Postgres after every change, and
consumer `prc-voucher` on `payment.charge.lifecycle.v1` (`Refunded` to `VOUCHER` issues one) and
`trip.trip.lifecycle.v1` (`TripRequested` names the trip or, for a booking verified locally, reserves the voucher;
`FareFinalized` consumes what the final fare used and issues the rest as a new voucher; `TripCancelled` gives it
back). `CreateQuotes` applies the usable voucher that expires first after promo, carried fees and rounding, rounded
down to RM 0.10 (`Quote.voucher_*`, `FareLines.voucher_minor`); `ClaimQuote` reserves it (`VOUCHER_NO_LONGER_VALID`
otherwise); `FinalizeFare` step 11 uses at most the quoted amount and names the voucher and its refund in the
breakdown. The orphan sweeper also releases voucher reservations no trip named; a periodic job (`pricing:voucher-expiry`)
expires them with `VoucherExpired`. `ListVouchers` serves rider-bff. Events go to `pricing.promo.lifecycle.v1` keyed by
rider. Tests: fare properties with a voucher (never more than quoted, whole RM 0.10, the ledger identity), a worked
example, and the lifecycle against Postgres and Valkey (once per refund, quoted, reserved, refused on a second claim,
part-used with a remainder, reserved by a degraded booking and released by a cancellation, expired, its events).
**Bank-transfer conversion (payments slice E3c, 2026-12-18):** `CancelVoucher` and `VoucherCancelled{voucher_id,
refund_id, rider_id, amount_minor}`; migration `0005_voucher_cancelled.sql` adds the state `CANCELLED` and keeps one
live (not cancelled) voucher per refund, so a transfer that fails after the conversion gets a new voucher from
`RefundRedirected`. Shown by the payments e2e step "the rider turns a refund voucher into a bank transfer".
Deviations: a voucher used twice through the degraded path is logged, and its completion still debits the voucher
liability rather than `expense:promo` (§5.3); the A4 invariant checks are to catch the liability going below zero.
A voucher's line is also kept by trip's fallback fare.

**Carried fees (payments slice A3, 2026-12-16):** consumer `prc-carry` on `payment.account.status.v1` keeps
`carry:{rider_id}` with the rider's `OPEN` `CARRIED_FEE` items; `CreateQuotes` reads it in the parallel step and adds
the items as the carried line after rounding (`Quote.carried`, `carried_minor`; quoted without them if Valkey fails);
`FinalizeFare` keeps the line (step 9a) and lists the items in `FareBreakdown.carried`. Test against Postgres and Valkey:
only open carried items are quoted, the final fare names them, an older event cannot bring back cleared ones.

Trust-safety's promo blocks (2026-12-17, trust-safety TSD §13.12): `prc-promo` also reads `safety.case.lifecycle.v1`
and keeps `RiskFlagged{BLOCK_PROMO}` on riders in `promo_blocks` (migration `0004`); a blocked rider's code answers
`PROMO_NOT_ELIGIBLE` until every flag on them is cleared. Test against Postgres: `TestPromoBlock`.

Not built yet: `RequoteForChange` and destination changes in `FinalizeFare` (step 5), `ApprovePromoCampaign` and
`SetEmergencyCap` (the emergency cap is `SET ecap:{city} 1`), the device/payment abuse limits (PRC-BR-11), `first_trip` eligibility, the `SYNTHETIC` tier,
`RESTRICTED_PICKUP`, per-city scopes of the parameter sets (`pricing.catalog` is one set with a city map), and the straight-line pickup ETA when location is down. The latency SLOs (§7) are not
measured; locally a `ClaimQuote` with a promo takes ~5 ms and `CreateTrip` around it ~12 ms.

## 13. Open questions
1. Real surge curve, demand weights (`PRC-P-13`, `PRC-P-14`) and caps — needs a dispatch/pricing simulation with demand data.
2. Toll data source and update process (open vs. closed systems, RFID/TNG classes) [PRC open question 4].
3. Whether SST lines apply to booking fee or commission [REG-09] — adds lines to `FareLines` and posting templates.
4. Show the multiplier or a "fares are higher" banner (PRC-BR-07) — product decision; both supported.
