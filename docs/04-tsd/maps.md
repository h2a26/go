# TSD — Maps (`maps`, Valhalla, Photon, map tiles)

| | |
|---|---|
| Status | Built on one computer with open data; what is missing is in §12 |
| FSD | [Pricing](../03-fsd/02-pricing.md) (route, tolls, billing distance), [Dispatch](../03-fsd/03-dispatch.md) (ETA matrix, zones), [Rider](../03-fsd/05-rider.md) (search, pickup points, restricted zones) |
| ADRs | 0002, 0010, 0022 |
| Stores | Aurora `platform`, schema `maps` (PostGIS); `valkey-edge` (route cache); files: routing tiles, search index, map tiles |

## 1. Responsibilities

| Component | Does | Today |
|---|---|---|
| `maps` (Go, gRPC) | The one door to Valhalla and Photon; ETA correction; place search; zones, toll-plaza places; the rider's own places | Built |
| Valhalla | `/route`, `/sources_to_targets`, `/trace_attributes` | One container. In AWS two pools: routing (fast) and matching (may queue) |
| Photon | Autocomplete and reverse geocoding over our own index (ADR-0022 D3) | One container |
| Map tiles | One PMTiles file and label fonts for MapLibre in the apps | nginx stands in for S3 and CloudFront |
| Tile pipeline, traffic | One version of all three from one extract, checked before use (§5.2); speeds from our own trips (§5.6) | Not built; three `make` targets |

**Does not:** price anything (pricing), store traces (location), render the map (MapLibre in the apps, from
static tiles on the CDN), decide dispatch (dispatch). No service calls Valhalla or Photon directly — only through
`maps` (context map rule 4).

## 2. API (`rh.maps.v1.MapsService`, gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `Route(origin, destination, waypoints[], costing, depart_at, heading, turns)` | pricing, trip (live route and navigation, trip TSD §5.6, §5.7) | `heading` and `turns` are for a car on the road (§5.8). Distance, duration, `eta_p50_s`, `eta_p90_s`, polyline, toll plazas on route, `confidence`, versions |
| `Matrix(sources[], targets[], costing)` | dispatch, pricing | Durations and distances; light correction only (§5.3); max 50 × 1 or 1 × 50 |
| `MatchTrace(trip_id, points[], costing)` | trip (the fare) | Matched distance, duration, toll crossings, confidence, versions (§5.4) |
| `LookupZones(point)` | pricing | City, service area, dispatch region, zone IDs — in memory, p99 < 2 ms |
| `ListCityCells(city)` | pricing | The H3 cells of a city, for the surge grid |
| `Autocomplete(rider_id, session_token, text, near, lang)` | rider-bff | The rider's own places that match, then Photon's (§5.7). Every result carries its point, so there is no `PlaceDetails` call; pickup points join with MAP-5 |
| `ReverseGeocode(point, lang)` | rider-bff, driver-bff, trip (trip TSD §5.9) | The nearest known place within 200 m, with its street and area; pickup points first, once they exist |
| `ListPlaces` / `SavePlace` / `DeletePlace` | rider-bff | Rider's own places (RID-FR-08). A place just used is saved with kind `RECENT` |

`costing`: `auto` for car tiers; `motor_scooter`/`motorcycle` reserved for a two-wheeler tier (REG-07).
`ErrorInfo.reason`: `NO_ROUTE`, `OUT_OF_SERVICE_AREA`, `TRACE_TOO_SPARSE`, `NO_MATCH` (the trace matches no road),
`PROVIDER_UNAVAILABLE`, `UNKNOWN_CITY`.

Every routing response carries `tile_version`, `speed_version` and `eta_model_version`, which pricing copies into
the quote (ADR-0002 D3, NFR §3 invariant 5). A `degraded=true` flag marks haversine fallbacks (§6).

## 3. Data model

### Postgres (schema `maps`, PostGIS), `services/maps/migrations`

| Table | Holds | Filled by |
|---|---|---|
| `cities` | Code, name, service area, speed for the fallback ETA | `MAPS_SEED_LOCAL`: KUL, 55 km around central KL |
| `zones` | Kind (`AIRPORT`, `RESTRICTED_PICKUP`, `SURCHARGE`, `HOLDING_AREA`), name, shape, state | The seed: KLIA only. Ids are text (`KUL-KLIA`) |
| `dispatch_region_cells` | Res-5 cell → dispatch region | The seed: a hash of the cell |
| `toll_plazas` | Name, road, open or closed system, OSM ways. Rates are pricing's | `maps import-tolls FILE`. **Empty: no route carries a toll yet** |
| `rider_places` | Home, work, own and recent places of a rider (P1) | The rider |

Pickup points, map overrides and tile versions have no table yet (§12).

- Recent places: the last 20 per rider stay; each save removes older ones, so no job is needed.
- `place_id` is ours: the source and its ID (`osm:way:123`, `overture:…`). OSM and Overture data stay in separate
  indexes and are joined only in an answer (ADR-0022 D6).

### Valkey (`valkey-edge`)
| Key | Content / TTL |
|---|---|
| `rt:{costing}:{o_cell12}:{d_cell12}:{15min_bucket}` | Route result between the same two points, to about 20 m · 2 min |

## 4. Events
Writes `TraceMatched` (road parts with times, trip ID only) to `maps.trace.matched.v1` after each `MatchTrace`, straight and
not through an outbox. Nobody reads it yet: it is the input for traffic (§5.6). Reads no events. Zones are read again every
minute.

## 5. Key algorithms

### 5.1 Request routing to Valhalla
- Plain HTTP with kept connections. `Matrix` is 1 × n or n × 1 with n ≤ 50, −1 where there is no road; callers split more.
- Any failure except a 4xx gives the fallback of §6.
- Small route cache (`rt:*`) for the same two points within 2 min — covers rider re-quotes, tier switches and the second
  app asking for a live route. Points count as the same within about 20 m (it was 130 m until MAP-3a): the apps draw
  the line, and it must not start or end at another person's pickup.

### 5.2 Data and builds (ADR-0002 D3, ADR-0022 D1)
Today, by hand, all from the same extract of Malaysia (openstreetmap.fr, ~260 MB), into the ignored `data/maps`:

| Command | Makes | Served by |
|---|---|---|
| `make maps-tiles` | Routing tiles (~2 min, ~620 MB). Version `osm-my-<build time>-valhalla-<version>`, no historical speeds | `valhalla`, port 8002 |
| `make maps-search` ([build.sh](../../deploy/local/photon/build.sh)) | Search index with Malay, English and Chinese names; Nominatim works out the addresses in a container that is thrown away | `photon`, port 2322 |
| `make maps-basemap` ([build.sh](../../deploy/local/basemap/build.sh)) | Map for the apps and for the page of a shared link: one PMTiles file (330 MB, zoom 0 to 15) and fonts. `malaysia.json` names the current file | `basemap`, port 8090, without access logs: a tile request is a location |

The design for production: a weekly pipeline makes all three under **one version**, with our own corrections
(`map_overrides`), and lets it out only through a gate: ~500 golden routes within ±5 % of the last version, every toll plaza
still on a road, then 10 % of traffic first, with the old version kept for a quick return. Versions used by a quote or a
fare are kept as long as REG-11 asks.

### 5.3 ETA correction (ADR-0002 D4)
**Today (stage 0):** a multiplier per hour band, with p90 and confidence per band, for `Route` and `Matrix`: weekday peak
07–10 and 17–20 × 1.35, shoulder hours × 1.15, weekend × 1.05, else × 1.0. These are placeholders until test drives (S-05).

**Later (stage 3):**
- `Route`: `eta_p50 = valhalla_duration × f(features)`, where `f` is a gradient-boosted model (features: hour, weekday,
  road-class mix, zone, rain flag, event flag, distance). `eta_p90` from a quantile model.
- `Matrix`: only the per-city, per-hour multiplier (ranking does not need the full model; keeps p99 low).
- Model served in-process in Go from an exported tree ensemble; inference < 0.2 ms. If profiling shows otherwise,
  ADR-0010 decides whether a Rust module is justified.
- `confidence` = calibrated probability that actual duration lands within ±20% of `eta_p50`; pricing uses it for range
  quotes (`PRC-P-15`). Map-match confidence (§5.4) is a separate measure with its own threshold.

### 5.4 MatchTrace (billing distance, ADR-0002 D5)
1. Clean points: drop accuracy > 50 m, dedupe by seq, drop impossible jumps (> 200 km/h). If < 1 point per 30 s on
   average or a gap > 2 km without points → `TRACE_TOO_SPARSE` (pricing then keeps the upfront fare).
2. Chunk long traces into 20-min windows with 30 s overlap; call `/trace_attributes` (`shape_match=map_snap`,
   `gps_accuracy` from points) on the matching pool; stitch by edge. On a noisy trace Valhalla calls some points
   "matched" but gives them no edge (the largest uint64 as their index): they count for closeness, not for an edge's
   time.
3. Distance and duration from matched edges; toll crossings = matched edges that carry a `toll_plazas.osm_way_ids`
   entry, ordered, with direction (pricing maps them to rates).
4. `confidence` = matched-length ÷ raw-GPS-length closeness × share of points within 30 m of the matched path ×
   gap penalty. Raw GPS distance is returned as an anomaly signal only. Pricing compares it with `PRC-P-17`.
5. Produce `TraceMatched` for traffic-builder. Finaliser retries can produce duplicates; traffic-builder keeps the
   latest per `trip_id`.

### 5.5 Zones
Each pod keeps all zones in memory: point in polygon behind a bounding box, checked against PostGIS `ST_Covers` in a test.
maps owns the shape and the ID of a dispatch region; dispatch owns which Kafka partition it is (dispatch TSD §2).

**Pickup points (MAP-5) are not built.** The design: curated points with a name and a hint ("Lobby B") in three languages;
search results and pins within `RID-P-02` of one show it; a weekly job suggests new ones from where drivers really stopped,
for ops to approve.

### 5.6 Traffic (ADR-0002 D4): not built
Stage 1: nightly speeds per road, direction and quarter-hour from `TraceMatched`, into the next tile build. Stage 2: live
speeds from pings on main roads, swapped into the routing pods every 2 to 5 minutes.

### 5.7 Place search (ADR-0022 D3)
- `session_token` groups the calls of one search for quality metrics; nothing is billed by it. The app waits 250 ms
  after the last key and starts at 2 characters, because two are a whole word in Chinese (中环); the BFF allows 600
  searches a minute per rider.
- Search text and points travel in request bodies from the app, never in a URL. Photon takes them in its URL, inside
  our network; the client removes the URL from its errors, so neither reaches a log.
- OpenStreetMap sometimes joins several names with ";". The first one is used.
- `area` is the nearest suburb or quarter whose middle is within 1.6 km, by its short form if it has one ("KLCC"), or
  else the town. It takes the place of Photon's own district in the address of a pin: that is a suburb Photon ranks
  high, not one that is near. For Masjid Negara it says Bukit Bintang, 2 km away, and not Brickfields (checked at 26
  places, 2027-01-01).
- Merge order: saved places → recent places → Photon.
- Provider timeouts at 400 ms; on error return our own entries only with a `provider_unavailable` flag (F9).
- `PlacesProvider` hides Photon. The index is OSM with Malay, English and Chinese names. Overture Places for what OSM
  misses, and local aliases ("Mid Valley", "双子塔"), come with MAP-5. `searchbench` measures the quality
  ([S-05](../spikes/s05-open-maps.md) §5).

### 5.8 A car on the road: heading and turns (MAP-3b)
*Approved and built 2026-12-29.*

- **Heading.** Sent for a car that moves at 3 m/s or faster; below that GPS cannot tell the direction. The origin then
  goes to Valhalla with `heading`, `heading_tolerance: 45`, a `radius` and `rank_candidates: false`. All four are
  needed: with the heading alone Valhalla still starts at the nearest road, on the wrong side
  ([ADR-0022](../adr/0022-open-source-maps.md), evidence). No road that way: ask again without them.
- **The radius is twice the reported accuracy**, between 15 and 35 m; 35 m when the accuracy is not known. The design
  had a fixed 35 m. That starts more routes on a neighbouring road, such as a service road beside a motorway, even
  with an exact position (ADR-0022, evidence).
  **To check on the drives:** an elevated road above another, both going the same way.
- **Turns** come from `/route` with `turn_lanes: true`, in the same call as the line. Its manoeuvres become the `Turn`
  of trip TSD §5.7:
  - "Drive north" at the start is left out. So is going straight on, unless there are lanes to choose from.
  - Valhalla mixes names and numbers in `street_names`. What looks like `2`, `E11` or `B9` is a route number, the rest
    is the name.
  - Leaving a roundabout is part of entering it, not a second turn; `end_index` says where it is left.
  - Valhalla calls a gentle exit and a turn at a junction both a "ramp". From 45° on it is a turn.
- **Cache.** A route with a heading or turns skips `rt:*`: it belongs to one car at one moment.
- `turns_enabled` is in the `maps` parameter set, off by default.
- *Not built, with S-05:* the golden routes (§5.2) also check the turns: no new tile version may lose an exit number or
  change a turn without an override that explains it.

## 6. Failure modes and degradation

| Failure | Behaviour |
|---|---|
| Valhalla unavailable or too slow | `Route`/`Matrix` return haversine × 1.3 road factor ÷ city `speed_factor_kmh`, `degraded=true`, `confidence=0` → range quotes, dispatch ranks by distance (F8). The engine gets at most the caller's time less 20 ms, so the fallback still arrives: pricing waits 120 ms only |
| Matching fails | `MatchTrace` returns `UNAVAILABLE`; trip tries again, then falls back after TRP-P-08 (TRP-BR-10) |
| Photon down | Own entries only, with `search_unavailable`; drop-a-pin works (F9) |
| Postgres `platform` down | Zone lookups served from memory; writes of saved places fail |

## 7. SLOs, capacity and scaling

| Call | Rate (Y3 peak) | p99 target (inside `maps`) |
|---|---|---|
| `Matrix` (1 × 20–50) | ~600/s | 60 ms |
| `Route` | ~550/s | 60 ms |
| `MatchTrace` (20-min trip) | ~25/s | 400 ms |
| `LookupZones` | ~3k/s | 2 ms |
| `Autocomplete` | 1–3k/s | 150 ms (S-05) |

- Routing pool: budget 32–64 vCPU (capacity §3.5), HPA on CPU at 50% so an AZ loss is absorbed; minimum 2 pods per AZ.
- Matching pool: sized for 2× peak trip completions plus traffic stage 2 budget; queueing allowed (finaliser waits).
- `maps` facade: 3 pods min, HPA to 12; memory ~1 GB per pod for zone index and model.

## 8. Configuration
Bands, timeouts, matching limits and `turns_enabled` are the set `maps` in `internal/params`, changed by one person (no fare
rule is in it). City speed is in `cities`.

## 9. Observability
`rh_maps_valhalla_latency_seconds{pool,endpoint}`, `rh_maps_degraded_total{rpc}`, `rh_maps_match_confidence`,
`rh_maps_trace_too_sparse_total`, `rh_maps_places_latency_seconds`, `rh_maps_places_empty_total`. To add with real trips:
the error of our ETAs against what happened.

## 10. Security and privacy
- No map keys. Search text is personal data: it is not logged and never leaves our servers.
- `rider_places` and traces in requests are P1; `MatchTrace` inputs are not logged; `TraceMatched` carries no rider or
  driver IDs (trip ID only), so the traffic pipeline works on pseudonymous data.
- OSM attribution and share-alike per ADR-0022 D6 (counsel).

## 11. Testing
Built: matching with noise and gaps (`internal/mapmatch`, shared with `tools/matchbench`), zones against PostGIS, turns from
recorded answers of Valhalla; the e2e test drives a ride along a real road and needs its trace to match at or above
`PRC-P-17`. To do: golden routes on every tile build, and accuracy from test drives (S-02, S-05).

## 12. Built and not built
Built: everything above that is not marked. `maps serve | migrate | import-tolls FILE`, gRPC `:9920`, admin `:9921`, `make
run-maps`. pricing, dispatch and trip fall back to a stand-in of their own when its address is not set. The SLOs of §7 are
not measured.

| Not built | Needs |
|---|---|
| A list of toll plazas and their rates, so **no fare has tolls** (PRC-FR-06) | The list; `import-tolls` and pricing's `toll_rates` are ready |
| Pickup points, no-pickup zones, aliases (MAP-5; RID-FR-09, 10, 12) | Someone who collects the points; a screen for ops |
| One version, quality gate, hosting (MAP-4) | AWS phase |
| Traffic and a better ETA (§5.3, §5.6) | Our own trips |
| Changing zones in ops (OPS-FR-08) | The ops web app |
| Removing a rider's places with the account | Account deletion |

## 13. Open questions
1. Weather feed for ETA correction (MET Malaysia or commercial) and its licence.
2. Retention of tile versions: 7 years is a placeholder until the dispute and audit retention period is set (REG-11, REG-03).
3. Whether `LookupZones` should be an in-process library (`internal/zones`) fed by events instead of an RPC, to take maps
   off the trip/dispatch hot path entirely. Recommended once zones stabilise.
