# ADR-0022: Open-source maps — our own map, search, traffic and navigation

| | |
|---|---|
| Status | **Proposed** — plan approved by the owner on 2026-12-22 (open source instead of Google Maps); accepted when spike [S-05](../spikes/s05-open-maps.md) passes |
| Date | 2026-12-22 |
| Deciders | Owner, Principal Architect |
| Related | Supersedes D1 and D2 of [ADR-0002](0002-maps-routing-eta-places.md), whose D3 to D6 stand; [maps TSD](../04-tsd/maps.md); Android AND-0014; RID-FR-08 to 12, DRV-FR-07 |

## Context and problem statement

ADR-0002 split maps in two. Routing, distance, ETA, map matching and the traffic model are ours, on Valhalla and
OpenStreetMap (OSM), and the first four run today. The map picture and place search were to come from Google. Neither
is built: the app's map is blank because Google refuses our key, and `maps` has no place search.

The owner wants an open-source map with what Grab's has: traffic, distance, navigation and the rest. Grab shows that it
can be done here. Its map uses OSM as the base layer ([The Register, 2022][grab]) and is listed as drawn with MapLibre
([MapLibre][grab-ml]). It also shows the price: years of its own data on top.

**The two Google parts leave together.** Google's terms forbid using Places or Routes content with a map that is not
Google's (service terms B.15.2 and B.20.2, [read 2026-12-22][gterms]). An open map with Google search is not allowed.

## Decision drivers

1. Must-haves: map, place search, distance, ETA, routes, traffic, turn-by-turn navigation.
2. Finding the right place. A wrong pin is a failed pickup.
3. No per-use price and no single vendor who can refuse a key.
4. One road network for the picture, the route, the fare and the navigation.
5. Malay, English and Chinese.
6. Licences we can keep.

## Considered options

1. **Our own stack on open data**: MapLibre, our tiles, Photon, Valhalla, Ferrostar.
2. Google for the picture, search and navigation (ADR-0002 as written).
3. A hosted vendor on open data (Stadia, MapTiler, Mapbox and others).
4. A mix: our map with Google Places. Ruled out by Google's terms.

| | 1. Own stack | 2. Google | 3. Hosted vendor |
|---|---|---|---|
| Map picture | Our tiles, our style | Free on phones | Priced by use |
| Place search in Malaysia | Good for known places, weak in Chinese until we work on it | Best | OSM quality, like ours |
| Live traffic on day one | **No** | **Yes** | Depends on the vendor; Malaysia not checked |
| In-app navigation | Our screen, our route | $25 per 1,000 requests at first ([price list][gprice]) | Priced by use |
| Route on screen is the route we price | Yes | No: Google may choose another road | Only if they accept our route |
| Work for us | Highest | Lowest | Middle |

## Decision

Option 1.

| Need | Choice | Licence | State |
|---|---|---|---|
| Map picture | **MapLibre Native** in the apps; tiles from the Protomaps basemap build (it runs on **Planetiler**), as one **PMTiles** file on S3 and CloudFront | BSD-2; BSD-3 and Apache-2.0; data ODbL | To build |
| Place search, reverse geocoding | **Photon** behind the `PlacesProvider` adapter, with our own index; **Nominatim** only while building it | Apache-2.0; GPL-3.0 (a build tool, not shipped); data ODbL | **Built** (MAP-2) |
| Distance, route, alternatives, ETA, tolls, map matching | **Valhalla** (ADR-0002 D3, D5) | MIT | **Built** |
| Traffic | Our drivers' speeds in Valhalla (ADR-0002 D4), and a traffic layer on the map | Our data | To build |
| Turn-by-turn navigation | **Ferrostar**'s core with our own Compose screen, on Valhalla's route | BSD-3 | To build |

**D1. One extract feeds everything.** The weekly build makes routing tiles, map tiles and the search index from the same
OSM extract, under one version. A new road appears in all three or in none.

**D2. Map tiles.** Built for Malaysia and Brunei (Singapore needs another extract), and served as a static file: no
tile server to run. *Added with MAP-1:* **every build has its own file name**, and a small TileJSON file at a fixed
address says which one is current. A phone keeps the index of a map file it has read; with a new map under the old name
that index points at the wrong bytes and new areas stay blank. Old files stay on the CDN until phones have moved on. The
style is ours, from the approved Figma tokens, light and dark. OSM's plain `name` is used for labels, which in
Malaysia is normally the local one; the Protomaps build has no separate Malay name. CloudFront sees tile requests, so
it keeps no rider ID beside them.

**D3. Place search.** Results are merged at request time in this order: saved, recent, our pickup points, Photon. The
index is imported by us, with Malay, English and Chinese names: the ready-made Photon downloads carry English, German,
French and local names only. **Overture Places** (CDLA-Permissive and Apache, no OSM inside) is a second, separate
index to fill missing shops. It is never merged with OSM into one database (D6).

**D4. Traffic, honestly.** There is no open source of live traffic for Malaysia: the software is free, the data is not.
The stages of ADR-0002 D4 stand:
- *Launch:* time-of-day multipliers. The map shows no traffic colours, because we would be guessing.
- *After 1 to 3 months of trips:* typical speeds per road and quarter hour.
- *When enough drivers are online:* live speeds every few minutes, in routes and as colours on the map, only on roads
  with fresh data.

A paid traffic feed could cover the gap before our own data. It needs two answers first: does the vendor cover Malaysia,
and may its data be used inside our router and beside our map? Until then it is not planned.

**D5. Navigation.** The driver app navigates inside the app with the same route the fare used, and asks for a new one
when the driver leaves it. Google Maps and Waze stay as the driver's choice, opened by link: that is a hand-off, not
use of their data, and today they have live traffic and we do not. In-app navigation becomes the default when it
passes S-05 and drivers in the closed test prefer it. Valhalla speaks English and Chinese but **has no Malay**; we
translate its instruction file and offer it to the project.

**D6. Licences.**
- "© OpenStreetMap contributors" is visible on every map and listed in the app's licences screen.
- OSM's own guidance treats traffic speeds collected by a company, and data kept separate from OSM, as not subject to
  share-alike ([collective databases][osmf]). Our pickup points, speeds and Overture stay in their own tables and are
  joined only when answering. A deduplicated merge with OSM is what could force us to publish. Counsel confirms.
- Road errors found by drivers are fixed in OSM itself, following its rules for organised editing.

**D7. No Google geodata at all.** Nothing from Google Maps, Places or Routes is copied, shown or used to check ours.
The ETA baseline in S-02 uses test drives only. Google Play services stay for location, which is a phone feature, not
map content.

## Evidence so far (2026-12-22)

| Check | Result |
|---|---|
| 28 searches in greater KL on Photon's public demo server: malls, stations, hospitals, streets, areas | Right place first for 22, in the top three for 23 |
| Of those, Chinese names | **0 of 3** found (that server has no Chinese index) |
| One misspelling ("midvaley megamal") | Not found |
| OSM around KL (2.9–3.3 N, 101.5–101.85 E) | 105,298 road segments, 76 % named; 96,141 house numbers; 18,529 named amenities; 2,563 named apartment blocks; 14,039 places with a Chinese name |
| Speed limits on those roads | Only 8 % have one, so ETAs lean on multipliers, and we cannot show speed limits |
| Our Valhalla, KLCC to Sunway, in the format Ferrostar reads | 3 routes (18.9, 21.3 and 23.4 km), 24 steps, 23 with banner and voice text, lane data at 37 junctions, 0.3 s |

Added by MAP-1, on 2026-12-23, on the development laptop and an emulator:

| Check | Result |
|---|---|
| Map tiles for Malaysia from the shared extract | 5 min 13 s with the downloads in place; one file of 330 MB |
| MapLibre reads that file directly | Yes, by byte ranges from plain nginx; no tile server |
| Replacing the file under the same name | **Blank map** for new areas (HTTP 416), even with `no-cache`. With one name per build: no error |

Added by MAP-2, on the same day: our index with Malay, English and Chinese names finds the right place in the first
three for 92 % of English, 96 % of Malay and 85 % of Chinese searches, and 66 % with typing mistakes
([S-05 §5](../spikes/s05-open-maps.md)).

The search set of 2026-12-22 is small and was judged against positions we entered by hand. S-05 repeats it with 300 searches and two
judges.

## Consequences

**Positive**
- No map key, and no per-use map, search or navigation fee. ADR-0002's estimate for Places and geocoding, about RM
  0.025 a trip, goes.
- The map, the route, the fare and the navigation agree, because they are the same roads.
- Riders' searches and map views do not go to Google.
- Trips improve our speeds, pickup points and OSM: the same loop Grab built on.

**Negative / risks**
- **No live traffic at launch.** Our ETAs will be worse than Google's at peak until drivers' data builds up. Fare
  ranges and conservative multipliers soften it (ADR-0002 D4).
- **Search is weaker than Google's** for small shops, condominium blocks, misspellings and Chinese. This is the
  biggest risk to pickups: pickup points, aliases and drop-a-pin carry it.
- The saving is small. The picture was free with Google, so this is a decision for control and consistency, not cost.
- Four more things to build and run: tiles, index, traffic, navigation. Someone must own map quality in Malaysia.
- Navigation has a safety side: a wrong turn restriction is our fault. It ships after drives, not before.

## Validation

Spike [S-05](../spikes/s05-open-maps.md). **Reopen if** search misses its line after pickup points and aliases, if
pickup failures blamed on a wrong place exceed 2 % of trips in the closed test, or if stage-1 ETAs do not beat stage 0.

## Order of work

| Step | What | Gives |
|---|---|---|
| MAP-1 | Map tiles in `make maps-basemap`, our style, MapLibre in `:core:maps`. **Built 2026-12-23** | A real map in the rider app; the driver app shows it with its first map screen (M1 step 4) |
| MAP-2 | Photon in the local stack; `Autocomplete`, `ReverseGeocode`, riders' own places; BFF endpoints. **Built 2026-12-23** | "Where to?" by typing (RID-FR-08) |
| MAP-3a | Route lines and live arrival times in both apps ([trip TSD §5.6](../04-tsd/trip.md)). **Built 2026-12-24**: the backend and both apps | The road and "4 min away" on R07, R11, R13, D18 and D21, ready for traffic colours |
| MAP-3b | In-app navigation, with alternatives and Malay voice text; passes S-05's 20 drives first | DRV-FR-07 inside the app |
| MAP-4 | `traffic-builder` stage 1, then stage 2; the apps already draw its colours on the route ([look](../design/design-system.md#51-the-route)) | Traffic-aware ETAs, then colours |
| MAP-5 | Pickup points: curated, then learned | Fewer failed pickups |

[grab]: https://www.theregister.com/2022/06/09/grab_maps_as_a_service/
[grab-ml]: https://makewithmaplibre.com/products/grab-maps/
[gterms]: https://cloud.google.com/maps-platform/terms/maps-service-terms
[gprice]: https://developers.google.com/maps/billing-and-pricing/pricing
[osmf]: https://osmfoundation.org/wiki/Licence/Community_Guidelines/Collective_Database_Guideline_Guideline
