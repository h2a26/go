# TSD — Maps (`maps`, Valhalla pools, `tile-builder`, `traffic-builder`)

| | |
|---|---|
| Status | Draft |
| FSD | [Pricing](../03-fsd/02-pricing.md) (route, tolls, billing distance), [Dispatch](../03-fsd/03-dispatch.md) (ETA matrix, zones), [Rider](../03-fsd/05-rider.md) (search, pickup points, restricted zones) |
| ADRs | 0002, 0010, 0022 |
| Stores | Aurora `platform`, schema `maps` (PostGIS); S3 (tile and speed artifacts); Valhalla pods (read-only tiles) |

## 1. Responsibilities

| Component | Kind | Does |
|---|---|---|
| `maps` | Go gRPC service | Facade over Valhalla; ETA correction; place search over Photon; zones, pickup points, toll-plaza geometry; saved and recent places |
| `valhalla-routing` | Valhalla pool | `/route`, `/sources_to_targets` — latency-sensitive |
| `valhalla-matching` | Valhalla pool | `/trace_attributes` — CPU-heavy, tolerant of queueing |
| `photon` | Search pool | Autocomplete and reverse geocoding over our own index (ADR-0022 D3) |
| `tile-builder` | CI pipeline (weekly) | OSM extract + local overrides + historical speeds → routing tiles, map tiles (PMTiles) and search index, one version (ADR-0022 D1) |
| `traffic-builder` | Batch job (stage 1), streaming job (stage 2) | Map-matched speeds → historical speed CSV per build; later live traffic |

**Does not:** price anything (pricing), store traces (location), render the map (MapLibre in the apps, from
static tiles on the CDN), decide dispatch (dispatch). No service calls Valhalla or Photon directly — only through
`maps` (context map rule 4).

## 2. API (`rh.maps.v1.MapsService`, gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `Route(origin, destination, waypoints[], costing, depart_at, heading, turns)` | pricing, trip (live route and navigation, trip TSD §5.6, §5.7) | `heading` and `turns` are for a car on the road (§5.8). Distance, duration, `eta_p50_s`, `eta_p90_s`, polyline, toll plazas on route, `confidence`, versions |
| `Matrix(sources[], targets[], costing)` | dispatch, pricing | Durations and distances; light correction only (§5.3); max 50 × 1 or 1 × 50 |
| `MatchTrace(trip_id, points[], costing)` | trip finaliser | Matched distance, duration, toll crossings, confidence, versions (§5.4) |
| `LookupZones(point)` | pricing, trip, dispatch, rider-bff | City, service area, dispatch region, zone IDs (airport, restricted, surcharge, holding area) — in-memory, p99 < 2 ms |
| `SuggestPickupPoints(point, radius)` | rider-bff | Curated pickup points with names and instructions (RID-FR-09/10) |
| `Autocomplete(rider_id, session_token, text, near, lang)` | rider-bff | The rider's own places that match, then Photon's (§5.7). Every result carries its point, so there is no `PlaceDetails` call; pickup points join with MAP-5 |
| `ReverseGeocode(point, lang)` | rider-bff, driver-bff, trip (trip TSD §5.9) | The nearest known place within 200 m, with its street and area; pickup points first, once they exist |
| `ListPlaces` / `SavePlace` / `DeletePlace` | rider-bff | Rider's own places (RID-FR-08). A place just used is saved with kind `RECENT` |
| Admin: zones, pickup points, toll plazas, map overrides | ops-bff | Versioned like parameters; four-eyes for restricted zones and toll plazas |

`costing`: `auto` for car tiers; `motor_scooter`/`motorcycle` reserved for a two-wheeler tier (REG-07).
`ErrorInfo.reason`: `NO_ROUTE`, `OUT_OF_SERVICE_AREA`, `TRACE_TOO_SPARSE`, `NO_MATCH` (the trace matches no road),
`PROVIDER_UNAVAILABLE`, `UNKNOWN_CITY`.

Every routing response carries `tile_version`, `speed_version` and `eta_model_version`, which pricing copies into
the quote (ADR-0002 D3, NFR §3 invariant 5). A `degraded=true` flag marks haversine fallbacks (§6).

## 3. Data model

### Postgres (schema `maps`, PostGIS)
```sql
CREATE TABLE cities (code text PRIMARY KEY, name text NOT NULL, tz text NOT NULL,
  service_area geography(MultiPolygon,4326) NOT NULL, speed_factor_kmh real NOT NULL);  -- fallback ETA

CREATE TABLE zones (
  id uuid PRIMARY KEY, city text NOT NULL REFERENCES cities, kind text NOT NULL,
     -- 'AIRPORT' | 'RESTRICTED_PICKUP' | 'SURCHARGE' | 'HOLDING_AREA' | 'DISPATCH_REGION'
  name jsonb NOT NULL,                             -- {ms, en, zh}
  geom geography(MultiPolygon,4326) NOT NULL, rules jsonb NOT NULL DEFAULT '{}',
  version int NOT NULL, state text NOT NULL,       -- DRAFT | ACTIVE | RETIRED
  valid_from timestamptz NOT NULL, valid_to timestamptz
);
CREATE INDEX zones_geom ON zones USING gist (geom);

CREATE TABLE pickup_points (
  id uuid PRIMARY KEY, city text NOT NULL, place_id text,          -- provider place this point serves
  name jsonb NOT NULL, instructions jsonb, point geography(Point,4326) NOT NULL,
  allowed_tiers text[] NOT NULL, arrival_radius_m int,              -- overrides TRP-P-01
  source text NOT NULL,                                             -- 'CURATED' | 'LEARNED'
  quality real, state text NOT NULL, updated_at timestamptz NOT NULL
);
CREATE INDEX pickup_points_geo ON pickup_points USING gist (point);
CREATE INDEX pickup_points_place ON pickup_points (place_id);

CREATE TABLE toll_plazas (                         -- geometry only; rates live in pricing
  id text PRIMARY KEY, highway text NOT NULL, system text NOT NULL,   -- 'OPEN' | 'CLOSED'
  osm_way_ids bigint[] NOT NULL, direction text, point geography(Point,4326) NOT NULL, state text NOT NULL
);

CREATE TABLE map_overrides (                       -- urgent fixes applied at the next tile build (ADR-0002 D3)
  id uuid PRIMARY KEY, kind text NOT NULL,         -- 'CLOSURE' | 'TURN_RESTRICTION' | 'SPEED_CAP' | 'NEW_ROAD'
  geom geography NOT NULL, attrs jsonb NOT NULL, valid_from timestamptz, valid_to timestamptz,
  osm_changeset text, state text NOT NULL, created_by text NOT NULL, approved_by text
);

CREATE TABLE rider_places (                        -- P1: home and work addresses
  rider_id uuid NOT NULL, id uuid NOT NULL, kind text NOT NULL,     -- 'HOME' | 'WORK' | 'CUSTOM' | 'RECENT'
  label text, place_id text, name text, address text, category text,
  point geography(Point,4326) NOT NULL,
  last_used_at timestamptz NOT NULL, PRIMARY KEY (rider_id, id)
);                                                 -- one HOME and one WORK per rider
CREATE TABLE tile_versions (version text PRIMARY KEY, osm_timestamp timestamptz, speed_version text,
  s3_uri text NOT NULL, built_at timestamptz NOT NULL, state text NOT NULL);  -- CANDIDATE | LIVE | RETAINED
```
- Recent places: the last 20 per rider stay; each save removes older ones, so no job is needed.
- `place_id` is ours: the source and its ID (`osm:way:123`, `overture:…`). OSM and Overture data stay in separate
  indexes and are joined only in an answer (ADR-0022 D6).

### Valkey (`valkey-edge`)
| Key | Content / TTL |
|---|---|
| `ac:{lang}:{bias_cell7}:{normalised_text}` | Pickup-point matches for a prefix (shared by all riders; saved and recent places are per rider and never cached here) · 1 h |
| `rt:{costing}:{o_cell12}:{d_cell12}:{15min_bucket}` | Route result between the same two points, to about 20 m · 2 min |

## 4. Events

| Produces | Topic | Notes |
|---|---|---|
| `TraceMatched(trip_id, segments[way_id, dir, entry_ts, exit_ts, length_m], versions)` | `maps.trace.matched.v1` (new) | Direct produce after each `MatchTrace`; input to `traffic-builder` and the lake |
| `ZonesActivated(version)` | `platform.params.activated.v1` | Pods reload zone and pickup-point indexes |

| Consumes | Group | Effect |
|---|---|---|
| `maps.trace.matched.v1` | `traffic-builder` (stage 1 via lake; stage 2 stream) | Segment speeds |
| `location.driver.ping.v1` | `traffic-live` (stage 2 only) | Short-window matching for live speeds (§5.6) |

## 5. Key algorithms

### 5.1 Request routing to Valhalla
- `maps` holds HTTP/1.1 keep-alive pools to each Valhalla pool's headless Service (one connection per pod per
  Valhalla replica, least-outstanding-requests balancing in the client). Valhalla is not on the mesh's gRPC path,
  so this is ordinary HTTP with ztunnel mTLS.
- `Matrix` with more than 50 sources is split; `Route` for multiple car tiers is computed once (pricing TSD §5.1).
- Small route cache (`rt:*`) for the same two points within 2 min — covers rider re-quotes, tier switches and the second
  app asking for a live route. Points count as the same within about 20 m (it was 130 m until MAP-3a): the apps draw
  the line, and it must not start or end at another person's pickup.

### 5.2 Tile build and rollout (ADR-0002 D3)
```mermaid
flowchart LR
  O["Geofabrik MY-SG-BN extract"] --> M["apply map_overrides"]
  M --> B["valhalla_build_tiles"]
  H["historical speeds CSV<br/>from traffic-builder"] --> T["valhalla_add_predicted_traffic"]
  B --> T --> X["tile tar + manifest<br/>version = date + git sha"]
  X --> Q["quality gate: golden routes,<br/>toll plaza match, matrix latency"]
  Q -->|pass| S3[("S3 tiles/version/")]
  S3 --> C["canary pool 10%<br/>compare ETAs and errors"] --> L["promote: new ReplicaSet,<br/>old version retained"]
```
- Pods pull the tile tar from S3 to local NVMe in an init container and memory-map it; startup ~2–3 min, so
  rollouts are blue/green per pool, never in place.
- **Quality gate:** ~500 golden routes (KL CBD, SMART Tunnel, elevated highways, toll roads) must stay within ±5%
  distance of the previous version unless an override explains it; every toll plaza must still match an edge.
- Tile versions used by any quote or match are retained in S3 for 7 years (dispute and audit replay, REG-11).

### 5.3 ETA correction (ADR-0002 D4 stage 3, introduced as a no-op at launch)
- `Route`: `eta_p50 = valhalla_duration × f(features)`, where `f` is a gradient-boosted model (features: hour, weekday,
  road-class mix, zone, rain flag, event flag, distance). `eta_p90` from a quantile model. At launch `f` is a
  per-city, per-hour multiplier table (stage 0) and confidence is fixed low on peak hours.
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

### 5.5 Zones and pickup points
- Each pod builds an in-memory index on start and on `ZonesActivated`: zones are polyfilled to H3 res-9 cells
  (`cell → zone IDs`) for O(1) lookup, with exact point-in-polygon only for edge cells. Dispatch regions are also
  zones of kind `DISPATCH_REGION` (ADR-0009: groups of res-5 cells), so trip and dispatch share one definition.
  Ownership is split: maps owns each region's **shape and ID**; dispatch owns the **region → Kafka partition** map
  and its drain procedure (dispatch TSD §2).
- **Learned pickup points:** a weekly job clusters actual pickup locations (driver position at `DriverArrived` and
  `TripStarted`) per `place_id`; clusters with enough trips and short arrival-to-start times become `LEARNED`
  candidates for ops review. This is the pickup-point flywheel in ADR-0002 D2.
- Search re-ranking: provider results within `RID-P-02` of a pickup point show that point's name and instructions.

### 5.6 Traffic builder (ADR-0002 D4)
| Stage | Job | Output |
|---|---|---|
| 1 | Nightly Athena/Spark over `maps.trace.matched.v1` in the lake: speeds per `(way_id, direction, weekday, 15-min bucket)`, outlier-trimmed, min 5 samples | Historical speed CSV keyed by OSM way, mapped to Valhalla GraphIds at the next tile build |
| 2 | Streaming consumer on pings: per moving driver, 30-s windows of points → `/trace_attributes` on the matching pool → 5-min segment speeds | Valhalla live traffic file, swapped into routing pods every 2–5 min |

Stage 2 sizing (to measure in S-02 follow-up): matching ~1.7k short windows/s if every driver is sampled; sample to
drivers on primary/trunk roads and cap at a CPU budget.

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
- Merge order: saved places → recent places → pickup points matching the text → provider predictions.
- Provider timeouts at 400 ms; on error return our own entries only with a `provider_unavailable` flag (F9).
- `PlacesProvider` hides Photon. Indexes: OSM first, with Malay, English and Chinese names; then Overture Places for what
  OSM misses. A table of local aliases ("Mid Valley", "双子塔") is searched with the pickup points.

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
| Routing pool unavailable or p99 > deadline | `Route`/`Matrix` return haversine × 1.3 road factor ÷ city `speed_factor_kmh`, `degraded=true`, `confidence=0` → range quotes, dispatch ranks by distance (F8) |
| Matching pool down or saturated | `MatchTrace` returns `UNAVAILABLE`; trip finaliser retries, then sweeper fallback at TRP-P-08 (TRP-BR-10) |
| Bad tile version in production | Canary metrics (ETA error, `NO_ROUTE` rate) stop promotion; rollback = scale the retained ReplicaSet back up (~3 min) |
| Photon down | Own entries only, drop-a-pin works (F9) |
| Postgres `platform` down | Zone and pickup-point lookups served from memory; admin edits and saved-places writes fail |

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
City speed factors and road factor (fallback ETA), ETA multiplier tables (stage 0), match thresholds, places rate
limits — all `internal/params` sets owned by maps. Zones, pickup points, toll plazas and overrides are versioned data with
four-eyes approval for `RESTRICTED_PICKUP`, `AIRPORT` and toll changes (they change fares or legal compliance).

## 9. Observability
`rh_maps_valhalla_latency_seconds{pool,endpoint}`, `rh_maps_degraded_total{rpc}`, `rh_maps_eta_error_ratio`
(post-trip actual vs `eta_p50`, by city and hour), `rh_maps_match_confidence` histogram,
`rh_maps_trace_too_sparse_total`, `rh_maps_places_sessions_total`, `rh_maps_places_empty_total`,
`rh_maps_tile_version{pool}`.
Alerts: degraded ratio > 1% for 5 min; ETA error p50 regresses > 10% after a tile or model change; share of
searches with no result rises (ADR-0022).

## 10. Security and privacy
- No map keys. Search text is personal data: it is not logged and never leaves our servers.
- `rider_places` and traces in requests are P1; `MatchTrace` inputs are not logged; `TraceMatched` carries no rider or
  driver IDs (trip ID only), so the traffic pipeline works on pseudonymous data.
- OSM attribution and share-alike per ADR-0022 D6 (counsel).

## 11. Testing
- Golden route suite (§5.2) on every tile build and every Valhalla upgrade.
- Map-matching accuracy suite from S-02 test drives (odometer ground truth, tunnels, elevated roads) kept as a
  regression corpus; synthetic noise and gap injection.
- Zone index property test: indexed lookup equals PostGIS `ST_Covers` for random points.
- Load: 1.2k matrix calls/s (2× peak) against a staging pool sized for production.

## 12. Implementation status
Built in `services/maps` (`maps serve | migrate | import-tolls FILE`; gRPC `:9920`, admin `:9921`; `ENV=local` only),
with contracts in `rh.maps.v1` (`maps.proto`, `events.proto`):
- **Valhalla:** one Valhalla 3.9.3 container (`valhalla` in `deploy/local/compose.yaml`, port 8002) serves routing and
  matching. `make maps-tiles` downloads the Malaysia extract from openstreetmap.fr (~260 MB) and builds tiles into the
  ignored `data/maps` (~2 min, ~620 MB); `make up` starts Valhalla once they exist. No timezone database or
  historical speeds, so no `depart_at` is sent. The tile version is read from Valhalla's `/status`:
  `osm-my-<build time>-valhalla-<version>`; `speed_version` is `none`.
- **Map tiles for the apps** (MAP-1): `make maps-basemap` ([build.sh](../../deploy/local/basemap/build.sh)) runs the
  Protomaps build, pinned by commit, on the same extract. Output is one PMTiles file (330 MB, zoom 0 to 15) and the
  label fonts, served by nginx (`basemap`, port 8090) as a stand-in for S3 and CloudFront. Every build has its own
  file name, and `malaysia.json` (TileJSON) says which is current (ADR-0022 D2). Access logs are off, because a tile
  request is a location. The web page behind a shared link draws the same map (trust-safety TSD §13.14).
- **Place search** (MAP-2): `make maps-search` ([build.sh](../../deploy/local/photon/build.sh)) builds the index from
  the same extract: Nominatim works out addresses in a container that is thrown away, then Photon imports them with
  Malay, English and Chinese names. Photon serves it on port 2322 (`photon`). `Autocomplete`, `ReverseGeocode` and the
  rider's own places are behind `POST /places/search`, `POST /places/at` and `/me/places` of rider-bff. When Photon is
  down a search answers with the rider's own places and `search_unavailable`. `searchbench` measures quality
  ([S-05](../spikes/s05-open-maps.md) §5).
- **Route / Matrix:** §5.1 and the stage-0 part of §5.3. The multipliers are placeholders (MYT weekday peak 07–10 and
  17–20 ×1.35, shoulder hours ×1.15, weekend ×1.05, otherwise ×1.0), with p90 and confidence per band; `Matrix` uses
  the same multiplier. Fallback (§6) on any Valhalla failure except a 4xx: straight line × 1.3 at the city's
  `speed_factor_kmh`, `degraded=true`. Matrix is 1 × n or n × 1, n ≤ 50, −1 where there is no route. `rt:*` caches
  routes without waypoints. Route tolls: an edge walk of the route's shape finds the toll plazas on it.
- **MatchTrace:** §5.4 steps 1–5 (`internal/mapmatch`, shared with the S-02 harness `tools/matchbench`), then
  `TraceMatched` produced straight to `maps.trace.matched.v1` (keyed by trip). Inputs are never logged.
- **Zones:** an in-memory point-in-polygon index with bounding-box prefilter, loaded from Postgres and reloaded every
  minute (`MAPS_RELOAD_EVERY`). `ListCityCells` returns the H3 cells covering a city (pricing's surge grid). Locally
  `MAPS_SEED_LOCAL` seeds KUL (55 km around central KL), the KLIA `AIRPORT` zone and the dispatch regions.
- **Callers:** pricing (`PRICING_MAPS_ADDR`: zones, routes, pickup ETAs, surge cells), dispatch (`DISPATCH_MAPS_ADDR`:
  pickup ETAs), trip's fare finaliser (`TRIP_MAPS_ADDR`: `location.GetTrace` then `MatchTrace`) and trip's live route
  (`Route`). Each falls back
  to its own stand-in when unset. The e2e test drives the first ride along the road route and requires its trace to
  match at or above `PRC-P-17`.

Deviations from the sections above:
- **One Valhalla** instead of separate routing and matching pools; the extract is openstreetmap.fr's Malaysia, not
  Geofabrik's MY-SG-BN: it holds Brunei but not Singapore. No tile pipeline, quality gate or canary (§5.2).
- **Zone IDs are text** (`KUL-KLIA`), and the index is point-in-polygon rather than an H3 res-9 polyfill (§5.5); the
  integration test checks it against PostGIS `ST_Covers`.
- **Dispatch regions are a cell table** (`dispatch_region_cells`: res-5 cell → region), seeded with the same rule
  pricing's stand-in used (FNV-32a of the cell mod `MAPS_DEV_REGIONS`), not `DISPATCH_REGION` zones.
- **Toll plazas** come from the `toll_plazas` table (`maps import-tolls` takes `id,highway,osm_way_ids,system[,lat,lng]`)
  because Valhalla marks toll roads, not plazas. It is empty locally, so no route or trace carries a toll yet.
- **Reload timer** instead of `ZonesActivated`.

Not built yet: one version over routing, map tiles and the index (ADR-0022 D1; all three come from the same file),
pickup points and aliases (MAP-5), Overture as a second index, removing a rider's places when the account is deleted
(with account deletion itself), the admin RPCs for zones and pickup points, the ETA model (stage 3) and `traffic-builder`, a curated toll-plaza list,
and production configuration. Caller allowlists by SPIFFE ID and the `maps` parameter set (bands, timeouts, matching;
not four-eyes, and with no outbox it announces activations only by `NOTIFY` to its own pods) were built in hardening
round 1 (hardening round 1, `docs/06-delivery/hardening.md`). The SLOs (§7) are not measured.

## 13. Open questions
1. Weather feed for ETA correction (MET Malaysia or commercial) and its licence.
2. Retention of tile versions: 7 years is a placeholder until the dispute and audit retention period is set (REG-11, REG-03).
3. Whether `LookupZones` should be an in-process library (`internal/zones`) fed by events instead of an RPC, to take maps
   off the trip/dispatch hot path entirely. Recommended once zones stabilise.
