# TSD — Location (`location`)

| | |
|---|---|
| Status | Draft — built locally (§12) |
| FSD | [Dispatch](../03-fsd/03-dispatch.md), [Trip](../03-fsd/01-trip-lifecycle.md), [Rider](../03-fsd/05-rider.md) (nearby cars, tracking) |
| ADRs | 0001, 0004 |
| Stores | `valkey-geo`; S3 (trace archive) |

## 1. Responsibilities
**Does:** maintain the live geo index and driver operational state; answer nearby/supply/position queries; build
viewport snapshots; record active-trip traces; fan out driver position to riders on a trip; restore driver state
after cache loss (resolves HLA gap F3); sample supply for surge.
**Does not:** decide online eligibility (driver-supply), assignments (trip), or billing distance (maps/trip).

One codebase, deployed as **two deployments** so query latency is isolated from ingest load:

| Deployment | Components |
|---|---|
| `location-ingest` | geo indexer, trace recorder, tracking fan-out, state applier, state reconciler, supply sampler |
| `location-query` | gRPC query API, viewport builder |

## 2. API (`rh.location.v1.LocationService`, gRPC — served by `location-query`)

| RPC | Caller | Notes |
|---|---|---|
| `Nearby(point, tier, limit, max_age, max_radius)` | dispatch | k-ring expansion k=1..4, validated against `drv:{id}`; p99 < 10 ms |
| `NearbySupply(point, tiers)` | pricing | Top candidates per tier for pickup-ETA estimate |
| `GetPosition(driver_id)` | trip, trust-safety (P1 live view), rider-bff (share-trip page) | Latest point + age |
| `GetTrace(trip_id, until_seq, wait_ms)` | trip finaliser | Blocks up to `wait_ms` until `until_seq` is recorded |
| `GetViewport(h3_res8, tier)` | rider-bff (CloudFront miss) | Jittered snapshot (§5.6) |

## 3. Valkey keys (`valkey-geo`)

| Key | Type | Written by | Content / TTL |
|---|---|---|---|
| `drv:{driver_id}` | Hash | indexer (position), `internal/driverstate` (state) | `lat,lng,acc,hdg,spd,ts,rts,seq,dev,cell9,suspect_until,state,state_ver,state_at,offer_until,tier_mask,cash_ok,city,pending_offline` · 60 s |
| `c9:{cell}` | ZSet | indexer | driver_id → last-seen ms · 120 s |
| `drvtrip:{driver_id}` | Hash | state applier | `trip_id, rider_id, phase, final_seq, round` (the assignment's `search_round`) · until trip ends + 1 h |
| `trace:{trip_id}` | List | trace recorder | encoded points (seq, lat, lng, ts, acc, round) · 24 h |
| `trace:{trip_id}:hi` | String | trace recorder | highest recorded seq of the newest round · 24 h; a new high is announced with `SPUBLISH trace-hi:{trip_id}` (sharded channel, same slot) |
| `trace:{trip_id}:round` | String | trace recorder | newest `search_round` with a point; starts `:hi` again when it rises (§5.3) · 24 h |
| `sup7:{cell7}:{minute}` | Hash | supply sampler | available drivers per tier · 30 min; `minute` is epoch minutes, a later sample in the minute replaces the earlier |
| `vp8:{cell8}:{tier}` | String | viewport builder | protobuf snapshot · 3 s |
| `reco:q` | Stream | indexer, applier, sampler | drivers needing state reconciliation (`driver_id`, `cause`, the caller's `traceparent`); consumer group `loc-reco`, trimmed at ~100k |
| `lease:{location:<job>}` | String | elected jobs | leader token for the supply sampler and reconcile sweep (`valkeyx.Periodic`) · 15 s, renewed every 5 s |

Scripts (in `internal/driverstate`, shared read-only with dispatch): `ping_update.lua`, `state_cas.lua`, `state_force.lua` (reconciler only),
`set_attrs.lua` (driver-supply: `tier_mask`, `cash_ok`, `pending_offline`). Every transition back to `available`
(dispatch releasing an offer, the applier at trip end) honours `pending_offline` and goes to `offline` instead
(`driverstate.CAS{HonourPendingOffline: true}`). Every state change records `state_at` (Valkey's `TIME`; `Nearby`
returns it as `state_since_ms` for dispatch's idle bonus). A move to `offered` sets `offer_until` = now + the offer
lock TTL (`CAS.OfferTTL`, 25 s), and an `offered` state past it reads as `available`, so a dispatcher that died never
strands a driver (dispatch TSD §11). All four are built
(`state_cas.lua` and `set_attrs.lua` with driver-supply, `ping_update.lua` and `state_force.lua` with this service). `tier_mask` bit i is the service type with `Bit` i in pricing's registry (`pricing.service_types`, ADR-0020 r2), read
through `internal/svctypes.Reader`; a `tier` that `Nearby`, `NearbySupply` or `GetViewport` is asked for and the
registry does not know matches no driver (an empty answer, not an error); an empty `tier` is still `INVALID_ARGUMENT`.

## 4. Events

| Consumes | Consumer group | Purpose |
|---|---|---|
| `location.driver.ping.v1` | `loc-indexer` | Geo index |
| `location.driver.ping.v1` | `loc-trace` | Traces + tracking fan-out |
| `trip.trip.lifecycle.v1` | `loc-state` | Driver state transitions, `drvtrip` mapping, trace archive |
| `supply.driver.status.v1` | `loc-state` | Online/offline, suspensions, pending offline |

| Produces | Topic | Notes |
|---|---|---|
| `DriverPosition` to rider | `device.outbound.v1` | Direct produce (not outbox); collapse key = trip (latest wins) |

## 5. Key algorithms

### 5.1 Ping indexing (protects invariant 6)
`ping_update.lua` on `drv:{id}`: if `seq ≤ stored seq` → return `STALE` (point still goes to traces, never to the
live index). Else update fields, refresh TTL, return old `cell9`. If hash was missing → create with
`state=unknown`, and the indexer then does `XADD reco:q driver_id` (§5.5; a separate command, because `reco:q` is on
another cluster slot). Then pipeline `ZADD c9:{new}` and `ZREM c9:{old}` when the cell changed; one ping in 16 also
prunes the new cell's set by score.
`seq` is per device, so a ping from a different device than the stored `dev` is not compared by seq: it wins only
when its gateway receive time `ts` is newer (a driver who switches phones would otherwise be stale until the hash
expired). `ts` is the gateway receive time (freshness, `Nearby`'s age); `rts` the device time, used only for speed.
Pings with `is_mock=true` or impossible speed (> 200 km/h from the previous point, by device time) set
`suspect_until = ts + 10 min`; a later normal ping does not clear it, so a spoofed jump cannot launder itself.
Suspect drivers are filtered out by `Nearby`, `NearbySupply`, viewports and supply samples. They are reported to
trust-safety once its intake contract exists; until then the report is a WARN log and `rh_location_suspect_pings_total{reason}`.

### 5.2 Nearby
Compute `GridDisk(cell9(point), k)` for k=1; read the cell sets grouped by shard; collect members with score ≥ now − max_age;
`HMGET` candidates; keep those with `state=available`, tier bit set, fresh `ts`, not suspect, within `max_radius`; if
fewer than `limit` lie within the radius the rings read are guaranteed to cover, read the next rings. Sort by haversine;
return top `limit` with each driver's `state_ver` for dispatch's CAS.
- **Ring schedule.** k = 1, 2, 3, 4, then 6, 9, 13, 18, 24, … up to the k that covers `max_radius`. k ≤ 4 alone
  covers only about 1 km at res 9, while `DSP-P-03` allows 6 km (k ≈ 23), so stopping at 4 would hide drivers dispatch
  may offer. Dense areas still stop at k = 1–2.
- **Cover.** A k-disk contains every point within `0.9 × (1.5·k − 1) × edge` of the search point (`geo.RingCoverM`,
  checked by a property test across Malaysia). A search stops only when `limit` drivers lie inside that cover, so no
  nearer driver can sit in an unread ring.
- **Distance from the hash.** The hash is the truth, so distance is computed from its position; a stale set member is
  only an extra read, and a cell9 comparison adds nothing.

### 5.3 Traces and tracking
`loc-trace` keeps a local cache of `drvtrip:{driver}` (refreshed on lifecycle events). For a driver on a trip:
`RPUSH trace:{trip}` (any seq, including backlog), update `:hi` to max seq, `PUBLISH trace-hi:{trip}` for waiting
`GetTrace` callers. While `phase ∈ {assigned, arrived, on_trip}` and the point is newest, produce `DriverPosition`
to the rider, throttled to one per 2 s (`OutboundMessage.collapse_key = pos:<trip_id>`, expiry 10 s).
After `TripCompleted`, `drvtrip` keeps `phase=ended` and `final_seq` for 1 h, so late points up to `final_seq` (a
backlog sent after a signal gap) still join the trace; later ones do not. After `DriverUnassigned` or `TripCancelled`
`final_seq` is 0, so recording and the rider's tracking stop within 3 s: that is how long the recorder keeps its copy of
`drvtrip` per driver (each driver's pings arrive on one partition, so one consumer sees them all).
`GetTrace` sorts points by seq and dedupes before returning. On `FareFinalized` or `TripCancelled` the
trace is written to S3 (`traces/dt=YYYY-MM-DD/{trip_id}.pb.zst`) and the key expires after 24 h.

**More than one driver on a trip.** Each phone counts its own `seq`, so two drivers' numbers can overlap. Every point
therefore carries the `search_round` of its driver's assignment, and sorting and deduping go by round, then seq.
`trace:{trip}:hi` belongs to the newest round (`trace:{trip}:round`): a new round starts it again, and a late point of an
earlier driver joins the trace without raising it. Otherwise the rider would not see the second driver's car while its
numbers are lower, and a point of the ride could be dropped as a duplicate before the fare is worked out.

### 5.4 State applier (writer table in [context map §2](../02-hla/context-map.md))
| Event | CAS on `drv:{id}` |
|---|---|
| `DriverAssigned` | `offered → en_route_pickup`; set `drvtrip` |
| `DriverArrived` | `en_route_pickup → arrived` |
| `TripStarted` | `arrived → on_trip` |
| `TripCompleted`, `TripCancelled` (driver had trip), `DriverUnassigned` | `→ offline` if `pending_offline`, else `→ available` |
| `DriverWentOnline` / `DriverWentOffline` | written by driver-supply directly; applier only clears `drvtrip` on offline |

`drvtrip` decides which events still apply. Events of one trip arrive in order, but a driver's consecutive trips sit
on different partitions (key `trip_id`), so the end of trip A can arrive after the assignment of trip B. An event for
a trip other than the one in `drvtrip` is stale and skipped; an assignment always wins (one active assignment per
driver, ADR-0009). The CAS carries the `state_ver` read before `drvtrip`, so an assignment applied in between fails it
and the event is looked at again (up to three times, then queued for the reconciler without touching `drvtrip`).
A driver can get the same trip twice: they cancel, the next driver cancels too, and the trip is offered to them again.
So `drvtrip` keeps the assignment's `search_round`. Of two events for one trip, an earlier round is stale, and an
assignment in a later round applies even though the earlier one has ended.
`DriverAssigned` also moves a driver who is `available` or `unknown`, not only `offered`: the assignment in trip's
database is authoritative, and a driver left `available` would be offered other trips. `TripStarted` likewise accepts
`en_route_pickup` (trip only starts after arrival, so the arrival's CAS was lost).
A failed CAS (unexpected current state) is logged, counted (`rh_location_state_conflicts_total`) and the driver is
queued for reconciliation; `drvtrip` is still updated, because traces and tracking follow the trip.
`DriverWentOffline` deletes `drvtrip` only when its phase is `ended`: a driver forced offline mid-trip keeps the
mapping until the trip ends.
When driver-supply sets `offline → available` and the hash does not exist yet, `state_cas.lua` creates it with no
position; `Nearby` ignores drivers without a position until the first ping arrives.

### 5.5 State reconciler (resolves HLA gap F3)
Triggers: missing hash on ping, failed CAS in the applier, and a full sweep of drivers with active assignments every 5 min.
For each driver: `trip.GetActiveAssignment(driver)` and `driver-supply.GetOnlineStatus(driver)` →

| Trip says | Supply says | Set state |
|---|---|---|
| Active trip in phase X | — | `en_route_pickup` / `arrived` / `on_trip` |
| None, open offer in dispatch | online | leave as `offered` (dispatch TTL handles it) |
| None | online | `available` |
| None | offline/suspended | `offline` |

Drivers in `unknown` are never returned by `Nearby`, so a reconciliation gap can only reduce supply, never double-book.
- **Write.** `state_force.lua` sets the state only if `state_ver` still equals the version read before asking trip and
  driver-supply, so a concurrent CAS (dispatch's offer, the applier) always wins; the reconciler then asks again (three
  tries). It also restores `tier_mask`, `cash_ok` and `pending_offline` from `GetOnlineStatus`, since a cache loss
  takes them with the hash, and `drvtrip` for an active trip.
- **Trip phase.** `GetActiveAssignment` gives the trip ID, then `GetTrip` its state.
- **Unknown IDs.** A driver ID trip or driver-supply rejects (`INVALID_ARGUMENT`) or does not know is treated as no
  trip / offline (fleet-simulator IDs, deleted accounts).
- **Queue.** Every ingest pod reads `reco:q` in group `loc-reco`; a failed entry stays pending and is claimed again
  after 30 s (`XAUTOCLAIM`). The reconcile span continues the trace of the ping or event that queued it.
- **Safety net.** The supply sampler's scan also re-queues every driver with a live position still in `unknown`, so a
  lost queue write is repaired within 30 s.

### 5.6 Viewport snapshot
On miss (single-flight `SET NX vp8lock:{cell}:{tier} 2s`): gather available drivers in the res-8 cell and its ring;
for each, jitter position by up to 50 m and quantise heading to 8 directions; drop driver IDs; cap 30 vehicles; store 3 s.

### 5.7 Supply sampler
Every 30 s, scan `drv:*` with `SCAN` (≈ 50k keys, on every cluster node) on a single elected instance and write counts
of fresh, available, non-suspect drivers per res-7 cell and tier into `sup7:*`. Pricing reads these with its own
demand counters for surge (PRC-BR-06). Location has no database, so the election is a Valkey lease
(`valkeyx.Periodic`: `SET NX PX 15 s`, renewed every 5 s, released on shutdown); the sampler is safe to run twice.

### 5.8 Rebuild after total cache loss
Ops runbook: reset `loc-indexer` group offsets to now − 2 min and replay; reconciler sweep fills states; traces for
active trips are rebuilt by replaying `loc-trace` from each active trip's start (bounded to 3 h).

## 6. Failure modes
| Failure | Behaviour |
|---|---|
| Valkey shard failover | Queries for that slot retry for up to 300 ms then skip the shard; reconciler repairs state |
| Indexer lag | Freshness SLO alert; autoscale to 48 consumers; stale drivers drop from `Nearby` automatically |
| Kafka unavailable | Break-glass: gateway writes pings via `ping_update.lua` directly (ADR-0001); traces resume on recovery |
| trip/driver-supply unavailable | Reconciler retries; drivers stay `unknown` (not dispatchable) |
| pricing unreachable (service type registry) | Last registry read, or the launch default at a cold start; queries continue; a type added meanwhile matches no driver until the next refresh |

## 7. SLOs and capacity
- Ingest: 17.5k pings/s peak (35k headroom); ~50k Valkey ops/s; `location-ingest` 6–12 pods.
- `Nearby` p99 < 10 ms; `GetTrace` p99 < 3.1 s (bounded wait); freshness gateway-receive → indexed p99 < 1 s.
- Memory in Valkey: hot state < 100 MB; traces ≈ 20k active trips × 18 KB ≈ 360 MB.

## 8. Configuration
Search caps come from dispatch parameters; jitter radius and viewport cap are location parameters. Service type IDs
and bits come from pricing's registry (`SVC-P-11`).

## 9. Observability
`rh_location_freshness_seconds` (gateway receive → indexed), `rh_location_stale_pings_total`,
`rh_location_unknown_state_drivers`, `rh_location_reconciled_total{outcome}`, `rh_location_nearby_candidates`, consumer lags;
also `rh_location_suspect_pings_total{reason}`, `rh_location_state_conflicts_total{phase}` and
`rh_location_rider_positions_total`. The two ping consumers log handled records at DEBUG (`kafkax` `Quiet`), failures at
ERROR. Logs never carry coordinates.

## 10. Security and privacy
Precise positions are P1: only dispatch, pricing, trip and ops-bff (audited) may query; viewport output is jittered
and anonymous. Which service calls is the mesh's to establish (ADR-0005); the server itself refuses any position RPC
that carries an end user's `authorization` header (`PERMISSION_DENIED`, `INTERNAL_API`), so no BFF can forward a
rider's or driver's token to it. `GetViewport` is open. Traces in S3 encrypted with the location KMS key; retention per REG-03.

## 11. Testing
- Lua scripts tested against real Valkey (testcontainers): stale seq, cell moves, missing hash.
- Replay tests with out-of-order and duplicated pings: index never moves backwards.
- A driver cancels and another takes the trip, with lower and with equal `seq`: the rider follows the second car, and no
  point of the ride is lost.
- Chaos: flush a shard mid-load → no driver dispatched in `unknown`; states restored within 30 s.

## 12. Implementation status
Built in `services/location` (`location serve`; `LOCATION_ROLES=ingest,query`, both locally):
- **Ingest:** the geo indexer (`loc-indexer`), the trace recorder and rider tracking (`loc-trace`), the state applier
  (`loc-state`, on `trip.trip.lifecycle.v1` and `supply.driver.status.v1`), the reconciler on `reco:q` with the 5-min
  sweep of drivers on trips, and the supply sampler.
- **Query:** `Nearby`, `NearbySupply`, `GetPosition`, `GetTrace` (waits on the sharded channel, re-reads every
  250 ms), `GetViewport` (jittered ≤ 50 m, 8 headings, 30 markers, 3 s cache, single-flight lock).
- **Shared:** `internal/driverstate` gained `ping_update.lua` and `state_force.lua`; `valkeyx.Periodic` is the
  database-free leader election; `geo` wraps `uber/h3-go/v4` v4.6, which is pure Go (no cgo; ADR-0004).
- **Trip** now calls `GetPosition` for the arrival geofence (`TRIP_LOCATION_ADDR`), so arrivals are verified locally.
- **Contracts:** `rh.location.v1.LocationService`; `rh.device.v1.DriverPosition`; `OutboundMessage.collapse_key`.
- **Local driving:** pings come from a phone through the device gateway, or from `tools/pingsend`, which writes them to Kafka
  as the gateway does.

Built on 2026-12-15 (ADR-0020 revision 2): tier bits from pricing's registry through `internal/svctypes.Reader`
(`LOCATION_PRICING_ADDR`; read at start, polled every 30 s, launch registry as fallback), in both roles.

Built on 2027-01-01: a driver who cancels after accepting is free at once (`DriverUnassigned`, §5.4) instead of at the
next 5-min sweep, and the rider sees the next driver's car: assignments and trace points carry the search round (§5.3).

Not built yet: the trace archive to S3 at trip end (§5.3; traces expire 24 h after their last point), the
trust-safety report of suspect pings (no intake contract), gateway break-glass writes (§6), trace replay for §5.8 rebuilds, and the `city` field. Caller allowlists by SPIFFE ID were built in hardening round 1
(hardening round 1, `docs/06-delivery/hardening.md`); location has no database, so its parameters stay code (`domain.Params`). It
refuses to start with an `ENV` other than `local` (2027-01-01). The load and
latency SLOs (§7) are not measured: fleetsim's Kafka sink (`-sink kafka`) can drive the indexer for S-03.

## 13. Open questions
1. Move to an in-process index for dispatch (ADR-0004 evolution) if `Nearby` p99 approaches 10 ms.
2. Trace storage for very long trips (> 3 h) — cap or spill to S3 incrementally.
3. Dispatch's 6 km radius cap (`DSP-P-03`) reads up to ~1,600 res-9 cell sets in sparse areas. If that costs too
   much at peak, index a coarser resolution (res 7) for the outer rings.
