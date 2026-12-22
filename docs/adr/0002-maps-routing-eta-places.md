# ADR-0002: Maps, routing, ETA and places strategy

| | |
|---|---|
| Status | **D1 and D2 superseded by [ADR-0022](0022-open-source-maps.md)** (2026-12-22, open-source maps). D3 to D6: **Proposed** — structure decided; Valhalla capacity and ETA accuracy confirmed by spike S-02 |
| Date | 2026-12-02 |
| Deciders | Principal Architect, Mobile lead, Data/ML lead |
| Related | NFR §1 (degradation), §2 (quote latency), §3 invariant 5 (reproducible fare), capacity §3.5, REG-07, REG-10, REG-11 |

## Context and problem statement

Maps touch five separate jobs, and they have different best answers:

| Job | Consumer | Volume (Y3 peak) | Accuracy sensitivity |
|---|---|---|---|
| 1. Tile rendering | Apps | Client-side | Visual only |
| 2. Place search / geocoding | Rider app | ~1–3k keystroke-requests/s | **Very high** — wrong pin = failed pickup |
| 3. Routing + ETA (quote, trip) | Pricing, Trip | ~550 routes/s | **High** — fare and rider trust |
| 4. ETA matrix | Dispatch | ~600 matrix calls/s | High for ranking, medium for absolute values |
| 5. Map matching | Trip (billing), traffic model | ~25 traces/s + stream | **Very high** — billing distance and disputes |

The proposed stack is commercial SDK for tiles + self-hosted Valhalla/OSM for routing, matrices and map matching.
This ADR confirms that and closes two gaps the proposal left open: **traffic-aware ETA** and **place search**.

## Decision drivers

1. Cost at scale (per-request commercial routing pricing grows linearly with quotes and dispatch).
2. Control over ETA/fare logic and reproducibility of fares (NFR invariant 5).
3. Malaysian POI and address quality (condos, malls, "Jalan/Lorong/Persiaran" addresses, Malay/English/Chinese names).
4. Traffic realism in Klang Valley peak hours.
5. Two-wheeler support if bike-taxi is permitted (REG-07).
6. Licence/ToS compliance for mixing providers.

## Decision

### D1. Tile rendering: **Google Maps SDK** (iOS/Android)
*Superseded by ADR-0022: MapLibre with our own tiles.*

Chosen over Mapbox mainly because of D2: Google Places results are expected to be displayed on a Google map
under Google Maps Platform terms. Our own polylines, markers and pickup points are drawn on top.

### D2. Place search: **Google Places Autocomplete + Place Details**, behind our own **Places adapter**, plus our **pickup-point DB**
*Superseded by ADR-0022: Photon behind the same adapter. The pickup-point DB stays.*

- Autocomplete with **session tokens** (one billable session per search) to control cost.
- Store `place_id` (permitted) and our own derived data; do not cache other Places content beyond what the ToS allows — **legal/ToS review required**.
- Our **pickup-point DB** (PostGIS): curated, named entry points for condos, malls, LRT/MRT stations, airports, with
  per-point rules (allowed tiers, walking instructions). Search results are re-ranked to suggest a nearby pickup point.
  Over time this becomes a proprietary asset and reduces Places dependency.
- Adapter interface hides the provider, so we can swap or blend (e.g. Pelias/OSM for reverse geocoding) later.

### D3. Routing, matrix, map matching: **self-hosted Valhalla on OSM**
- Valhalla over OSRM: dynamic costing at request time, **motorcycle / motor_scooter costing** for bike-taxi,
  time-dependent routing with speed tiles, and built-in Meili HMM map matching. OSRM's raw matrix speed advantage
  is not needed at ~600 matrix calls/s (capacity §3.5).
- Endpoints: `/route` (quote, trip), `/sources_to_targets` (dispatch), `/trace_attributes` (billing distance, segment speeds).
- Deployment: tiles built in CI from the Geofabrik Malaysia–Singapore–Brunei extract, **weekly**, published as
  immutable versioned artifacts to S3; stateless Valhalla pods on EKS load a tile version at start.
  **Two pools:** routing/matrix (latency-sensitive) and map matching (CPU-heavy, batch-tolerant).
- Every quote records the **tile version + speed-tile version** used, so the fare is reproducible (NFR invariant 5).
- OSM data quality: an ops workflow to fix Malaysian road errors found by drivers/ops upstream in OSM, plus a local
  override layer for urgent fixes (closures, new roads) applied at tile build.

### D4. Traffic-aware ETA: **build our own traffic model**, staged

| Stage | When | Source of ETA |
|---|---|---|
| 0 — Launch | Day 1 | Valhalla with **historical speed profiles** seeded from free-flow + hand-tuned time-of-day multipliers per road class for Klang Valley; quotes shown as a range where uncertainty is high |
| 1 — Data flywheel | ~1–3 months of trips | Map-matched driver traces → per-segment speeds by 15-min bucket and weekday → **Valhalla historical speed tiles** |
| 2 — Live traffic | When fleet density allows | Streaming segment speeds (last 5–10 min) → **Valhalla live speed tiles**, refreshed every few minutes |
| 3 — ML correction | Once enough labelled trips | Gradient-boosted correction model: `actual_duration ≈ f(valhalla_eta, time, weather, zone, event flags)`, served in the ETA service |

- *Dropped by ADR-0022 D7 where the API is Google's.*
  Calibration (optional, stage 0–1 only): sample a small, budgeted set of routes against a commercial traffic-aware
  routing API to measure our error. Not used to serve riders. Confirm ToS permits this use.
- Pickup ETA shown to riders comes from the ETA service (Valhalla + correction), never raw Valhalla.

### D5. Billing distance and time: **map-matched trace, never raw GPS**
- At trip end, the full trace is map-matched (`/trace_attributes`); distance and duration from matched segments are
  the billing inputs. Raw-GPS distance is computed only as an anomaly signal.
- If matching confidence is low (tunnels, sparse points, GPS spoofing), fall back to: quoted route distance,
  flag the trip for review, and never charge more than the quoted upper bound without review (REG-11).
- Mock-location / GPS spoofing detection (Android mock-location flag, impossible speeds) feeds Trust & Safety.

### D6. Degradation (from NFR §1)
- Valhalla unavailable → dispatch ranks by haversine × city speed factor; quotes return a wider range with an "estimated" flag.
- Places unavailable → recent places, saved places, pickup-point DB search, and drop-a-pin still work.

## Consequences

**Positive**
- Routing/ETA/matching cost is fixed infrastructure, not per request; scales with quotes and dispatch for free.
- Fares are reproducible and defensible; disputes can be replayed from stored inputs.
- Trip data compounds into a traffic model and pickup-point DB — a moat commercial APIs don't give us.
- Two-wheeler routing available if bike-taxi becomes legal.

**Negative / risks**
- **Launch-stage ETA will be worse than Google's in peak traffic** until the flywheel turns; mitigated by ranges, conservative quotes and stage-1 work starting from the first trip.
- Polylines from OSM drawn on Google tiles can misalign slightly; render the map-matched/route geometry and accept minor drift.
- Valhalla operations (tile builds, versioning, capacity) are our responsibility.
- Google Places cost scales with searches; mitigated by session tokens, debounce, recent/saved places, pickup-point DB.
- ToS compliance across Google + OSM must be reviewed before launch (attribution, caching, display).

## Validation — spike S-02 (pass/fail)

| Criterion | Pass |
|---|---|
| Tile build for Malaysia–Singapore–Brunei extract in CI | < 2 h, reproducible, versioned artifact |
| `/sources_to_targets` 1×50 in Klang Valley | p99 < 50 ms per call on a single pod; vCPU budget for 1,200 calls/s (2× peak) within the 32–64 vCPU estimate |
| `/route` | p99 < 40 ms |
| `/trace_attributes` on a 20-min trace | p99 < 300 ms |
| Map-matched distance vs. odometer on 50 test drives incl. SMART Tunnel and elevated highways | Error < 2% median, < 5% p95 |
| ETA accuracy on ~500 sampled KL routes (peak and off-peak) vs. a reference | Stage-0 median absolute error recorded as baseline; stage-1 target set from it |
| Motorcycle costing sanity check | Routes avoid prohibited roads (highways where motorcycles are barred, if configured) |

**Reopen this ADR if:** Places cost per trip exceeds the budget set in the Phase 5 cost model, or stage-1 ETA error
does not improve on the stage-0 baseline within 3 months of launch.
