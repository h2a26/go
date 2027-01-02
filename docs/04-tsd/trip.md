# TSD — Trip (`trip`)

| | |
|---|---|
| Status | Built on the local stack; what is left is in §12 |
| FSD | [Trip lifecycle](../03-fsd/01-trip-lifecycle.md) |
| ADRs | 0003, 0007, 0009 |
| Store | Aurora `trip` cluster, schema `trip` |

## 1. Responsibilities
**Does:** owns trip state and its state machine; the authoritative driver↔trip assignment; quote snapshot;
cancellation and fee decisions; working out the final fare.
**Does not:** choose drivers (dispatch), compute prices (pricing), move money (payments/ledger), store traces (location).

## 2. API (`rh.trip.v1.TripService`, gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `CreateTrip(request_id, rider_id, quote_id, payment_method_id, note, signed_quote?)` | rider-bff | Idempotent by `request_id`; verifies the quote and reserves its promo with `pricing.ClaimQuote(quote_id, request_id)`, or verifies `signed_quote` (the app's copy from `CreateQuotes`) locally if pricing is down; single use via `trip_quotes` (`QUOTE_ALREADY_CLAIMED`) |
| `GetTrip(trip_id, include_route?)` / `GetActiveTrip(user_id)` | `GetTrip`: rider-bff, ops-bff, dispatch, location, trust-safety (the planned way), payments (refunds: rider, driver, method, `completed_at_ms`, `final_breakdown`). `GetActiveTrip`: rider-bff, driver-bff, device-gateway `Sync()` | A trip of somebody else is `TRIP_NOT_FOUND`; `include_route` fills `planned_polyline` from the stored quote (trust-safety TSD §13.6) |
| `GetFareInputs(trip_id)` | payments (refund fare review, PAY-BR-14) | What the fare was computed from: the quote snapshot, the actuals and billable waiting sent to `pricing.FinalizeFare`, the parameter version and source of the final fare (`PRICED`, `FALLBACK`), the final total, and whether the arrival was geofence-verified. Service callers only; `NOT_FOUND` before the fare is final |
| `AssignDriver(trip_id, search_round, offer_id, driver_id, vehicle_id, pickup_eta_s)` | dispatch | Authoritative assignment (§5.1), with the pickup time of the offer (§5.4); a retry for the same driver and round succeeds again |
| `MarkArrived(trip_id, driver_id)` | driver-bff | Geofence check via `location.GetPosition` |
| `StartTrip(trip_id, driver_id, pin?)` | driver-bff | The PIN is accepted and not checked yet (§12) |
| `CompleteTrip(trip_id, driver_id, final_seq, final_point)` | driver-bff | Returns within 5 s with final or pending fare (§5.3) |
| `CancelTrip(trip_id, actor, reason, user_id, shown_fee_sen?)` | BFFs, ops-bff | Fee decided per TRP-BR-01..07 and 12, never above the fee the rider was shown (§5.4); `user_id` is the cancelling rider or driver; a driver sends reason `NO_SHOW` for TRP-BR-06 |
| `CancelPreview(trip_id, rider_id)` | rider-bff | The fee a rider cancellation would cost now until when it is free, and the reasons that are always free; runs the same decision without writing (§5.4) |
| `GetLiveRoute(trip_id, user_id)` | rider-bff, driver-bff, trust-safety (the arrival time on a shared trip) | The road from the driver to where they go now, with distance and arrival time (§5.6). |
| `ListRiderTrips(rider_id, before_trip_id, page_size)` | rider-bff | The rider's rides (RID-BR-06), newest first (§5.11) |
| `GetActiveAssignment(driver_id)` | location reconciler | For state recovery (location TSD §5.5) |

`ErrorInfo.reason` values: `QUOTE_EXPIRED`, `QUOTE_INVALID`, `QUOTE_ALREADY_CLAIMED`, `PROMO_NO_LONGER_VALID`,
`ACTIVE_TRIP_EXISTS`, `UNPAID_BALANCE`, pricing's `QUOTE_RIDER_MISMATCH` and `PROMO_*` passed through, `ILLEGAL_TRANSITION`,
`STALE_SEARCH_ROUND`, `DRIVER_ALREADY_ASSIGNED`, `NOT_AT_PICKUP`, `CANCEL_FEE_CHANGED`.

## 3. Data model

The columns are in `services/trip/migrations/`. What matters about the tables:

| Table | Holds | Rule it protects |
|---|---|---|
| `trips` | One row per trip: state, `version`, `search_round` (one more at every new search), the two points and their names, the note, the signed quote as it was booked, the offer's pickup time, the final fare with the inputs it was worked out from, the cancellation and its fee, and `params_version`: the rules it was booked with (§8) | Partitioned by month on the UUIDv7 `id` |
| `rider_active_trip` | rider → trip | One active trip per rider (RID-BR-01): primary key |
| `driver_active_assignment` | driver → trip | One trip per driver (NFR §3 invariant 1): primary key |
| `trip_quotes` | quote → trip | A quote books at most one trip, also when pricing is down |
| `trip_codes` | The short code people read out | Unique |
| `rider_payment_blocks` | Riders who must pay first (PAY-BR-05) | Kept from `RiderOutstandingChanged` |
| `trip_events` | Every change with who made it | `seq` is the trip's version after the change; only added to |
| `ratings` | Empty until ratings are built (§5.12) | – |
| `outbox`, `idempotency_keys`, `processed_events`, `param_sets` | Shared patterns (conventions §4, §7) | – |

Rules across trips live in small tables of their own, because a unique index on a partitioned table must contain the
partition key. `trip_ensure_partitions(3)` makes this month's partition and three ahead, at start and daily. There is no
default partition, so a missing month fails loudly. Mutating RPCs other than `CreateTrip` are idempotent by state: repeating a
transition that already happened succeeds without a change.

## 4. Events

Who acts on each event is in the [system map](../02-hla/system-map.md#2-events). When trip writes them, always in the same
transaction as the change:

| Event | When |
|---|---|
| `TripRequested` | `CreateTrip`; with the carried items of the quote, which payments marks `COLLECTING` on this trip (PAY-BR-13) |
| `JobRequested`, `JobCancelled` | A search starts, also again after a driver cancels (`priority`, `excluded_driver_ids`); a search or assignment is over. Partition = dispatch region |
| `DriverAssigned`, `DriverArrived`, `TripStarted` | The transitions |
| `DriverUnassigned` (who left, in which round, why) | A driver cancels after accepting and the trip searches again (§5.2). Not `TripCancelled`: the trip goes on |
| `TripCompleted` | The ride is over, the fare is pending, the driver is free |
| `FareFinalized` | The fare is final: ledger and payments act on this |
| `TripCancelled` (who, why, fee, who pays it, `final_state`) | Any end without a ride: cancelled, no-show, and **no driver found** (`actor SYSTEM`, reason `NO_DRIVER_FOUND`, no fee), on which payments gives the card hold back and pricing the promo or voucher |
| `TripUpdated` to the phones | Every change a person can see |

Trip itself reads `NoDriverFound` (ends the search if the round matches), `RiderOutstandingChanged` (carried fees alone never
block) and its own `TripCompleted` (the fare, §5.3).

## 5. Key algorithms

### 5.1 AssignDriver (protects invariant 1)
```sql
BEGIN;
UPDATE trips SET state='DRIVER_ASSIGNED', driver_id=$driver, vehicle_id=$vehicle,
       version=version+1, updated_at=now()
 WHERE id=$trip AND state='SEARCHING' AND search_round=$round
RETURNING version;                                  -- 0 rows → STALE_SEARCH_ROUND / ILLEGAL_TRANSITION
INSERT INTO driver_active_assignment (driver_id, trip_id, assigned_at) VALUES ($driver,$trip,now());
                                                    -- unique violation → DRIVER_ALREADY_ASSIGNED, rollback
INSERT INTO trip_events ...; INSERT INTO outbox ... DriverAssigned, TripUpdated x2;
COMMIT;
```
`search_round` makes an offer from an earlier search round useless after a re-dispatch.

### 5.2 Driver cancels after accepting (TRP-BR-07)
One transaction: `state='SEARCHING'`, `search_round=search_round+1`, `driver_id=NULL`, delete the
`driver_active_assignment` row, outbox `DriverUnassigned{driver, old round}` + `JobRequested{priority:true,
excluded:[driver]}` + `TripUpdated`.

`DriverUnassigned` was added on 2027-01-01. Before, no event said that the driver was free: location kept them
`en_route_pickup` until its 5-minute sweep, so they got no jobs and the rider still received their position.
`DriverUnassigned` and the next `DriverAssigned` have the same key (`trip_id`), so they arrive in that order.

### 5.3 Completion and fare finalisation (TRP-BR-09/10)
1. `CompleteTrip` transaction: `ON_TRIP → COMPLETED_PENDING_FARE`, store `final_seq`, **delete the assignment row**
   (driver can take the next job) and the `rider_active_trip` row, outbox `TripCompleted`.
   CreateTrip inserts `rider_active_trip` in its transaction; every terminal transition deletes it.
2. **Fare finaliser** (consumer group in `trip` on its own `TripCompleted`): `location.GetTrace(trip, until=final_seq,
   wait≤5 s)` → `maps.MatchTrace` → `pricing.FinalizeFare(snapshot, actuals, billable_waiting_s, changes)` (waiting time
   after the TRP-P-04 grace) → transaction: `COMPLETED`, `final_fare`, the inputs (`fare_actuals`, `fare_waiting_s`,
   `fare_source`), outbox `FareFinalized` + `TripUpdated`. Idempotent: no-op if already `COMPLETED`. The inputs are kept so
   a refund's fare review can replay the fare exactly (NFR §3 invariant 5); the trace itself may since have been archived.
3. `CompleteTrip` waits on a Postgres `LISTEN` for that trip (max 5 s) and returns the final fare, else the pending view.
4. **Sweeper** every 60 s: trips in `COMPLETED_PENDING_FARE` older than `TRP-P-08` → finalise at upfront fare + waiting
   + quoted tolls, flag `FARE_FALLBACK`.
5. **Lost searches.** Dispatch ends every search it knows with `NoDriverFound`. If it never answers, a job ends a trip that is
   still `SEARCHING` after twice the search limit (`TRP-P-06`, so after 6 minutes) in the same way. `TRP-P-06` is also in
   dispatch's own set: change both together.

### 5.4 Cancellation fee
Rules TRP-BR-01..06 and 12 are pure functions in `internal/domain` taking (state, timestamps, arrival time at assignment,
how late the driver is, driver movement flag, reason, the parameters the trip was booked with (§8)). Fee amounts are
pricing's (`PRC-P-10`), at the version of the trip's quote: `pricing.GetFeeSchedule(city, tier, params_version)`. The fees of a
version never change, so they are kept once read. A no-show costs the no-show fee, a late cancel the cancellation fee.

*The rest of this section: M3 part 1, designed and built 2027-01-01. The screens were approved on 2026-12-20.*

**A late driver (TRP-BR-04).** `AssignDriver` carries `pickup_eta_s`, the pickup time of the offer the driver accepted;
the trip keeps it. The **promised arrival** is `assigned_at + pickup_eta_s`. A cancel is free when the driver is more than
`TRP-P-03` behind it:

| State | The driver is late by |
|---|---|
| `DRIVER_ARRIVED` | `waiting_started_at` − promised arrival |
| `DRIVER_ASSIGNED` | now + the time the live route of §5.6 needs − promised arrival |
| `DRIVER_ASSIGNED`, no live route | now − promised arrival: they are at least that late, whatever maps would say |

The live route is asked for only when a fee would be due otherwise, before the transaction. A trip without a promised
arrival (assigned before this was built) has no late driver.

**A driver who drives away (TRP-BR-04).** From `location.GetTrace`, without waiting, the last 2 minutes: every position is
farther from the pickup in a straight line than the one before (30 m are allowed for GPS), and together they are at least
300 m. Less than 2 minutes of positions, or a last one older than 30 s, decides nothing. An error in location decides
nothing either: the clock in the table above still protects the rider.

**The driver asked (TRP-BR-12).** The reason `DRIVER_ASKED` costs nothing in `DRIVER_ASSIGNED` and `DRIVER_ARRIVED`. The
trip is flagged `DRIVER_ASKED_TO_CANCEL`; when the rider has already cancelled `TRP-P-09` trips with this reason in the
last 30 days, `RIDER_CLAIMS_OFTEN` too. Flags never change the fee.

**The rider never pays more than they were shown.** `CancelPreview` answers the fee, when the free time ends, and the
reasons that are free whatever the fee (`free_reasons`). The app sends the fee it showed with the cancel (`shown_fee_sen`).
When the fee is higher by now, nothing is cancelled and the answer is `CANCEL_FEE_CHANGED`: the app asks again and shows the
new fee. A lower fee is simply taken. Without `shown_fee_sen`, as from an older app, there is no check.

### 5.5 Arrival check
`location.GetPosition(driver)` must be fresher than 15 s and within `TRP-P-01` of pickup (pickup point override wins).
If location is unavailable, allow arrival but flag `ARRIVAL_UNVERIFIED` (protects the driver; reviewed if disputed).

### 5.6 Live route (RID-FR-18, RID-FR-20, DRV-FR-07)
*MAP-3a of [ADR-0022](../adr/0022-open-source-maps.md), approved and built 2026-12-24.*

One call gives both apps the line on the map and the arrival time, so the rider and the driver see the same.

| Trip state | From | To | `leg` |
|---|---|---|---|
| `DRIVER_ASSIGNED` | The driver's position | Pickup | `TO_PICKUP` |
| `ON_TRIP` | The driver's position | Drop-off | `TO_DROPOFF` |
| Any other | – | – | No route |

1. Read the trip. A caller who is not its rider or driver gets `NotFound`.
2. `location.GetPosition(driver)`, 300 ms deadline as in §5.5, not older than 60 s.
3. `maps.Route(position, target)`, 1 s deadline. Its cache (maps TSD §5.1) serves the second app that asks from
   the same place.
4. Answer `leg`, `polyline` (precision 6), `distance_m`, `duration_s` (`eta_p50_s`), `position_at_ms`, and `traffic`:
   stretches of the line as `{from_index, to_index, level: SLOW | HEAVY | STOPPED, delay_s, road_name}`.

**`traffic` is empty until MAP-4.** We have no live speeds yet (ADR-0022 D4), and the line then has one colour. The field
is in the contract from the start, so the apps draw the colours the day the speeds arrive. A stretch without fresh
speeds is never sent.

**No route is an answer, not an error.** With an old or unknown position, no road between the points, or a
`degraded` route from maps, the answer is empty. A straight line across KL drawn as a road would be wrong, and so
would its time. `rh_trip_live_routes_total` counts the answers by result (`ok`, `no_position`, `no_route`,
`location_error`, `maps_error`).

**The right side of the road.** Until 2026-12-29 the line started at the road nearest to the car, whatever way the car
faced, and a GPS error could put it on the wrong side of a divided road. The heading, speed and accuracy in the
position now go to `maps` (maps TSD §5.8). A ping has no "unknown": heading 0 counts as not known.

**Why here and not in the BFFs.** The trip knows its state, driver and who may look, and already calls location and
maps. In the BFFs the same rule would exist twice, and driver-bff would need the right to read exact positions
(location TSD §10).

**Nothing is stored,** and no fare uses it. Only the free cancel for a late driver asks the same question (§5.4). Position
and line are P1 data: never logged.

### 5.7 Navigation for the driver (DRV-FR-07)
*MAP-3b of [ADR-0022](../adr/0022-open-source-maps.md) D5. Approved and built 2026-12-29.*

`GetNavigation(trip_id, driver_id, from)` answers the trip's driver with the live route of §5.6 and its **turns**. It
differs from `GetLiveRoute` in three ways:

| | Live route (§5.6) | Navigation |
|---|---|---|
| Who may ask | The rider and the driver | The driver |
| From where | The position the server knows, up to 60 s old | **The phone's own**, in the request: position, accuracy, heading, speed. After a wrong turn the server's is seconds behind |
| Asked | Every 60 s | At the start, after leaving the road, and for the next leg. Not on a timer: a new answer must not change the road before a turn |

`from` is used for this answer only. It is not stored, not sent to location, and changes no fare: billing uses the
trace (§5.3).

**A turn** is a place on the line and what to do there. It carries no sentence and no language:

| Field | Example | Notes |
|---|---|---|
| `at_index` | 212 | The point of the decoded line where it begins |
| `end_index` | 230 | Where it is done: the exit of a roundabout, so the app keeps "third exit" until then. The same as `at_index` for the others |
| `kind` | `TURN_RIGHT` | `TURN_`, `SLIGHT_`, `SHARP_LEFT` or `_RIGHT`; `UTURN`; `KEEP_LEFT`, `KEEP_RIGHT`, `KEEP_STRAIGHT`; `EXIT_LEFT`, `EXIT_RIGHT`; `MERGE`; `ROUNDABOUT`; `ARRIVE`, `ARRIVE_LEFT`, `ARRIVE_RIGHT` |
| `road` | Jalan Sultan Ismail | The road after the turn; empty when it has no name |
| `route_numbers` | `["2", "E11"]` | Kept apart from the name: "stay on 2" means nothing to a listener |
| `exit_number` | 222 | |
| `toward` | `["Ipoh", "Kepong"]` | At most two places from the sign, or its road numbers when it names no place |
| `roundabout_exit` | 3 | |
| `lanes` | `[{arrows: [LEFT], use: false}, …]` | From left to right, the arrow to follow first in each; empty when not known or when every lane will do |

- The app shows an unknown `kind` as "Follow the road", without an arrow.
- `turns` is empty when `maps` has the parameter `turns_enabled` off. The app then offers another navigation app.
  **It stays off in production until S-05's drives pass**, and it is the switch if a map error turns out dangerous.
- No position, no road or a `degraded` route: the empty answer, as in §5.6.
- 300 ms deadline for the trip, 1 s for `maps`. Counted in `rh_trip_live_routes_total` with `kind=navigation`.

### 5.8 The waiting clock (TRP-BR-05, TRP-BR-06)
*M3 part 1, designed and built 2027-01-01.*

Both apps show when free waiting ends, and the driver also when they may leave. Until now no answer said when the server
took the arrival, and a clock guessed on a phone is wrong where it costs money (gap N6).

In `DRIVER_ARRIVED`, `GetTrip` and `GetActiveTrip` carry `waiting`:

| Field | From |
|---|---|
| `started_at_ms` | `waiting_started_at` |
| `paid_from_ms` | + `TRP-P-04`: from here each minute costs the rider |
| `no_show_from_ms` | + `TRP-P-05`: from here the driver may cancel as a no-show |
| `per_minute_sen` | `PRC-P-11` from the fee schedule of §5.4; 0 when pricing has never answered, and the apps then name no amount |

Times, not seconds left: an answer that is read late is still right. The apps count on the server's clock, which they
know from the `Date` of its answers. The rider's API leaves `no_show_from_ms` out.

The server still decides, by the same parameters: the version the trip was booked with (§8). A change while somebody waits
moves neither the clock nor the price of a minute.

### 5.9 The names of the two points
*M3 part 2, designed 2027-01-01 (gaps N1 and N16).*

People look for "Mid Valley Megamall", not for a point. A trip therefore keeps what its pickup and its drop-off are
called, and both apps show the same words.

**Where the names come from.** `CreateTrip` asks `maps.ReverseGeocode` for both points, after the quote is claimed and
before the transaction, at the same time and with 300 ms for both. The name is never taken from the rider's app: a
driver reads it while driving, so nobody may write a message there. The result is the same as on the rider's screen,
which names a pin with the same call, and a place found by search lies on its own point.

| Field of `Place` | Example | |
|---|---|---|
| `name` | The Sphere | The nearest known place within 200 m, in English where it has an English name |
| `street` | Jalan Kerinchi | May be empty |
| `area` | Bangsar South | The part of town that people know: the nearest suburb, or the town (maps TSD §5.7) |
| `distance_m` | 30 | From the point to the place. Above 50 m both apps say "near The Sphere", as the rider's pin does |

A slip road that OpenStreetMap knows only by its sign, such as "To Cititel", gives no name, only its area.

`trips.pickup_place` and `dropoff_place` keep them as `jsonb`, as long as the points themselves. They are personal data
like the points: never in a log or in an event, with one exception below. Without an answer from maps the trip has no
names, the booking goes on, and the apps show what they showed before.

**The offer says the area by name (DSP-FR-04).** `JobRequested` carries `pickup_area_name` and `dropoff_area_name`,
only the `area` of each place, and dispatch copies them into `OfferCreated`. A suburb holds thousands of addresses, so
a driver still learns no address before accepting.

`GetTrip` and `GetActiveTrip` carry `pickup_place` and `dropoff_place`; both apps' APIs pass them on. The page behind a
shared trip does not get the drop-off's name, as it does not get the point (trust-safety TSD §13.14).

**Where the driver's car is (N16).** For the call to 999, driver-bff names a point with the same `maps.ReverseGeocode`:
`POST /places/at`, with the same name, address, category and distance as the rider's API gives.

### 5.10 The note for the driver (RID-FR-11)
"I'm by the guardhouse, blue shirt." `CreateTrip.note` is one line of at most 100 characters: trimmed, line breaks and
runs of spaces made one space, control characters dropped. A longer one is `INVALID_ARGUMENT`.

`trips.note` keeps it as long as the points. It is personal data like them: never in a log or in an event. It is for
finding each other, so only the trip's driver gets it: `GetActiveTrip` has it until the trip starts, and `GetTrip`, which
many services call, never does. An offer does not say that there is one.

### 5.11 The rider's rides (RID-FR-25)

`ListRiderTrips` reads at most 50 rows (20 when `page_size` is 0) from `trips_rider_recent (rider_id, id DESC)`. Trip IDs are
UUIDv7, so their order is the order of booking, and the last ID of a page is the place to go on from: `id < before_trip_id`.
One row more than the page is read to know whether there is a next page; `next_before` is empty when there is none.

Which trips (RID-BR-06): `COMPLETED` and `COMPLETED_PENDING_FARE`, and `CANCELLED_BY_RIDER`, `CANCELLED_BY_OPS` and `NO_SHOW` with a
driver. A row carries what a list shows: the names of the two points, when it was booked and ended, the final fare and the
cancellation fee. It has no coordinates, no driver and no quote. What the rider paid in the end, refunds and the driver are on
the receipt.

### 5.12 Ratings (TRP-FR-09, RID-FR-23, DRV-FR-11): proposed 2027-01-01, not built

Stars, reasons, a comment and the 72 hours are the FSD's (TRP-FR-09, `TRP-P-07`). The points marked **new** are
proposals: the owner approves them before the code. The rider's rating of the driver is built first, the driver's
rating of the rider after it.

- **When:** a `COMPLETED` or `COMPLETED_PENDING_FARE` trip, once by each side, within `TRP-P-07` of the end. **New:**
  no answer is no rating; the app never fills one in, and never asks twice for the same trip.
- **What:** 1 to 5 stars, reasons from a list, and a comment. **New:** at most three reasons, other ones for 5 stars
  than for fewer; at most 300 characters. Support reads a comment when it looks at the trip, not at once: the app says
  so at the field, and a low rating leads to "Report a safety problem", which is read at once.
- **Who sees it:** the driver sees their average and the reasons, never who gave them (DRV-FR-11). **New:** the
  average and the reasons show only from 10 rated trips on, so that a single rider cannot be recognised, and the
  driver never sees a comment. Riders see the average on R11, before 10 rated trips "New driver".
- **What follows:** below `DRV-P-07` the driver gets advice, below `DRV-P-08` a person looks at it (DRV-BR-07); a
  rating never suspends anyone by itself. 1 star keeps the two apart from then on (DSP-BR-06, SAF-FR-08).
- **How:** `RateTrip(trip_id, rater, stars, tags, comment)` writes the `ratings` row (§3) and `TripRated`, without the
  comment, to the outbox in one transaction. driver-supply keeps the average (`driver_quality`), which also opens Plus
  (SVC-P-05, 06); trust-safety keeps the block. The same rating again changes nothing; another one is refused
  (`ALREADY_RATED`).

## 6. Failure modes

| Failure | Behaviour |
|---|---|
| pricing unavailable at CreateTrip | Quote signature (Ed25519, pricing holds the private key) verified locally with cached public keys (`pricing.GetQuoteKeys`, refreshed every 5 min; `TRIP_QUOTE_KEYS` as fallback), with its expiry, rider and quote ID; `trip_quotes` keeps it single-use; promo redemption reconciled later by pricing (pricing TSD §5.3); booking proceeds. Without `signed_quote` the booking fails `UNAVAILABLE` |
| pricing unavailable at CancelTrip | Fee schedule from trip's 1-min cache, kept past its TTL while pricing is down; never fetched → `UNAVAILABLE` |
| location/maps/pricing unavailable during finalisation | Finaliser retries with backoff; sweeper fallback at 15 min |
| location or maps unavailable during CancelTrip or CancelPreview | The driver counts as late only by the clock (§5.4) |
| location or maps unavailable during `GetLiveRoute` | An empty answer. The apps keep the line they have, or show the two ends without a time |
| Writer failover | RPCs return `UNAVAILABLE`; BFF retries with same idempotency key |
| Duplicate `TripCompleted` delivery | Finaliser no-ops on `COMPLETED` |
| Dispatch and rider-cancel race | Whichever transaction commits first wins; the other gets `ILLEGAL_TRANSITION` |

## 7. SLOs and capacity
- CreateTrip p99 < 250 ms (incl. quote check); AssignDriver p99 < 50 ms; CompleteTrip p99 < 5 s.
- Peak ~50 creates/s, ~8 transitions per trip → ~400 writes/s + outbox — small for Aurora; 3 pods min, HPA to 12.
- Hot rows: none (one row per trip).
- `GetLiveRoute` p99 < 500 ms. At 20k active trips, two phones asking once a minute make ~670 calls/s, and at most as
  many routes in maps before its cache. The load test must show this fits the routing pool (maps TSD §7).

## 8. Parameters owned
`TRP-P-01..09`, in the parameter set `trip` ([ADR-0018](../adr/0018-parameter-store.md)). The times of waiting can have
exceptions; every other value is one for the whole system.

**A trip keeps the rules it was booked with (TRP-BR-13).** `CreateTrip` writes the active version into
`trips.params_version`, for example `trip@/v3`. Everything that costs the rider or the driver money reads that version, whatever
is active by then, and the fees at the version of the quote:

| By the version of the booking | By the version of now |
|---|---|
| `TRP-P-02`, `03`, `09` cancelling | `TRP-P-01` arrival distance |
| `TRP-P-04`, `05` waiting and no-show, with their exceptions | `TRP-P-06` search limit |
| `PRC-P-10`, `11` the fees (from pricing, by the quote's version) | `TRP-P-08` how long a fare may be pending |

A trip booked before this was built has no version and follows the rules of now. So does a trip whose version cannot be read;
that is logged as an error.

**Exceptions.** `WaitingRules` is a list, empty today. Each names a `City`, a `Tier`, `Zones` or several of them, and has
both times. The first that fits the trip counts; without one, `WaitingGrace` and `NoShowWait` do. Zones are those of maps in which
the pickup lies, as pricing found them for the quote (`Quote.pickup_zone_ids`). Trip cannot check that a city or zone with that
name exists: an exception with a typing error fits no trip, which then has the normal times.

**How the business changes it.** One member of staff proposes in ops-bff, another approves; `activate_at_ms` sets a later
start, such as a date that was announced. For example, 4 minutes everywhere and 10 at the airport:

```json
POST /params/trip/trip/proposals
{"patch": {"WaitingGrace": "4m",
           "WaitingRules": [{"Zones": ["KUL-KLIA"], "Grace": "10m", "NoShow": "15m"}]},
 "note": "Airport pickups take longer"}
```

A patch replaces the whole list. Refused as `PARAMS_INVALID`, before anybody can approve: a time without a unit (`3` would
be 3 nanoseconds), below 0 or above 1 hour, a no-show time before the end of the free waiting, and an exception that names
nothing. The apps have no times of their own, so they need no update.

## 9. Observability
`rh_trip_transitions_total{from,to}` (a fare that waits is a trip in `COMPLETED_PENDING_FARE`),
`rh_trip_assign_conflicts_total{reason}`, `rh_trip_live_routes_total`, outbox age. How often a fare falls back to the quote
is not counted yet.

## 10. Security and privacy
Only BFFs, dispatch, location and ops-bff may call (Istio authorization by SPIFFE ID). Pickup/dropoff coordinates
are P1 data; ops reads go through ops-bff with audit. PIN stored hashed.

## 11. Testing
- Property test: random interleavings of assign/cancel/arrive/start/complete/re-dispatch never violate one-driver-one-trip or
  one-active-trip-per-rider.
- Concurrency test: 100 parallel `AssignDriver` for one trip → exactly one success; one driver across 50 trips → one success.
- A change of the rules between booking and the end of the trip: clock, no-show and bill stay those of the booking; the next
  trip has the new ones. On a real database, and in the end-to-end ride while a driver waits.
- Finaliser chaos: kill pods mid-finalisation → every trip reaches `COMPLETED` exactly once.

## 12. Implementation status

**Built** in `services/trip`: everything above except §5.12. Worth knowing:
- `CreateTrip` looks for a finished `request_id` before it claims the quote, so a repeat after the quote ran out still returns
  the trip. Without pricing it checks the signed quote itself (§6).
- The fare: positions from the start of the ride to `final_seq` (waiting up to 5 s), then `MatchTrace` (10 s), then
  `FinalizeFare` (2 s). A trace that is incomplete, too thin or on no road gives the upfront fare; an answer that maps or pricing
  cannot give now is asked for again. `CompleteTrip` itself answers within 5 s, with the fare or as pending.
- A quote that pricing refuses (`QUOTE_INVALID`) falls back at once. A fare that cannot be worked out at all is flagged
  `FARE_UNPRICED` for ops and left out of the sweep.
- `GetFareInputs` answers payments only. Trips from before 16 December 2026 have no inputs; their refunds go to an agent.
- Without `TRIP_PRICING_ADDR` a stand-in prices every quote the same; without `TRIP_LOCATION_ADDR` or `TRIP_MAPS_ADDR` an
  arrival is `ARRIVAL_UNVERIFIED` and there is no live route.

**Not built:**

| What | Needs |
|---|---|
| Ratings (TRP-FR-09, §5.12) | The owner's yes to the new rules. Plus is refactored after them (SVC S5) |
| PIN at the start (SAF-FR-02) | The app screens; the PIN is hashed when it comes |
| Change of destination (TRP-FR-06): `ProposeDestinationChange`, `ConfirmDestinationChange` | A second quote during the trip |
| Another way to pay after a failed card hold (PAY-BR-02): `ChangePaymentMethod`, reading `ChargeFailed`, the 2 minutes | A decision how the rider is asked. Today the card is charged after the ride, and a failed charge blocks the next booking |
| A list of trips for the driver (DRV-FR-10) | The earnings of each trip, from ledger |
| Arrival distance per zone or pickup point (TRP-P-01) | Ops (TRP-2) |

## 13. Open questions
1. Keep ratings in `trip` or move to a separate reputation context when incentives arrive?
2. Retention of `trip_events` beyond 13 months (REG-03 / dispute windows).
