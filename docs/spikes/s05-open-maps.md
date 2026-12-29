# S-05 — Open maps: picture, search and navigation without Google

| | |
|---|---|
| Status | In progress: first results from MAP-1 (§5) |
| Gates | [ADR-0022](../adr/0022-open-source-maps.md), AND-0014 (go-android) |
| Also measures | Cost of tiles and search ([cost model](../05-cross-cutting/cost-model.md) §4); takes over the place-search question of [S-02](s02-maps-valhalla.md) |
| Needs | The local stack and an emulator for parts 1 to 3; two Android phones and test drives for part 4. No AWS |

## 1. Questions
1. Can one command build routing tiles, map tiles and a search index from one OSM extract on a laptop?
2. Does MapLibre Native draw our style smoothly on a low-end phone, with 20 moving cars, and live beside our own
   OkHttp and Cronet versions? Does it read a PMTiles file directly, or do we need a small tile server?
3. Does place search find what riders in the Klang Valley type, in three languages, with typing mistakes?
4. Does in-app navigation guide a driver correctly through KL's flyovers, tunnels and slip roads?

## 2. Method
- **Search set:** 300 common searches (malls, condominiums, hospitals, stations, offices, kampung names), 100 per
  language, plus 50 with typing mistakes. Two people judge top 1 and top 3. Run with OSM alone, then with Overture
  Places as a second index.
- **Map:** ten minutes of panning and zooming, and a 20-minute trip replay, on the emulator and then on the low-end
  phone.
- **Navigation:** first, traces replayed on the emulator; then 20 drives, with a second person holding the phone. The
  drives include the SMART Tunnel, a road under an elevated one, a roundabout with three exits or more, and two exits
  close together. The second person notes every sentence that came too late, was wrong or could not be understood,
  above all Malay road names in an English voice.
- No Google content is used as a reference (ADR-0022 D7).

## 3. Pass / fail

| # | Criterion | Pass |
|---|---|---|
| 1 | Build from one extract, one version | < 20 min on a laptop; the same inputs give the same map and search results |
| 2 | Map tiles for Malaysia | One file; first map on the phone < 2 s on 4G, from cache < 0.5 s |
| 3 | Drawing | < 5 % slow frames on the low-end phone with 20 cars moving |
| 4 | App size | < 8 MB added to the arm64 download; inside the budgets of AND-0002 D6 |
| 5 | Search | Top 3 right ≥ 90 % in Malay and English and ≥ 80 % in Chinese; p99 < 150 ms in `maps` |
| 6 | Typing mistakes | Top 3 right ≥ 70 % |
| 7 | Navigation | No wrong or illegal turn in 20 drives; after a wrong turn, the app notices within 5 s and shows the new road within 3 s more (*reworded 2026-12-29: it said "< 3 s after leaving the old one", but two positions are needed to be sure*) |
| 8 | Battery | Navigation in front stays inside the budget of AND-0006 D7 |

## 4. Decision rules
- **All pass** → ADR-0022 and AND-0014 accepted.
- **5 or 6 fails** → add aliases and pickup points for the misses, and test once more. If it still fails, compare a
  hosted search on open data behind the same adapter. Google Places is possible only by going back to Google's map as
  well.
- **7 or 8 fails** → Google Maps and Waze stay the default hand-off; in-app navigation waits.
- **2 to 4 fails** → smaller tiles and a simpler style first.

## 5. Results so far (MAP-1 and MAP-2, 2026-12-23)
On the development laptop and an arm64 emulator (API 37), which is faster than the low-end phone the criteria name. None
of these closes a criterion.

| # | Result | Still to do |
|---|---|---|
| 1 | Map tiles in 5 min 13 s, after ~2.5 GB of downloads; routing tiles ~2 min | The same result twice from the same inputs |
| 2 | One file, 330 MB. After the home screen appears: roads in about 1 s with an empty cache (debug build), 0.4 to 0.5 s from cache (release build) | On the phone, on 4G |
| 3 | Not measured. 20 cars were drawn, standing still | Everything |
| 4 | The rider app downloads about 6.3 MB for an arm64 phone, 3.9 MB of it MapLibre: inside both limits | Closed on Play's own figure |

**Place search** (MAP-2), 95 searches in the Klang Valley from central KL, OSM alone. Our own first set
([searches.csv](../../services/maps/cmd/searchbench/searches.csv)): one person's list, with positions entered by hand
and a radius instead of two judges. Run it with `go run ./services/maps/cmd/searchbench -v`.

| Group | Searches | First | First three | Pass line (§3) |
|---|---|---|---|---|
| English | 25 | 92 % | 92 % | 90 % |
| Malay | 25 | 96 % | 96 % | 90 % |
| Chinese | 20 | 80 % | 85 % | 80 % |
| Typing mistakes | 15 | 60 % | **66 %** | 70 %: below |
| Half-typed | 10 | 80 % | 100 % | none |

- The index is built in 8 min 14 s from the extract and is 314 MB. With routing tiles (~2 min) and map tiles (5 min
  13 s) the whole build is about 15 min, inside the 20 of criterion 1.
- Photon answers in 5 ms (median) and 20 ms (p99) on the laptop, one search at a time. Not a load test.
- Misses are names OSM does not have (双子塔), splits up ("1 Utama") or words run together ("midvaley", "putra jaya").
  They are the first entries for the alias list of MAP-5. Eight ranking settings were compared; none does better.

MapLibre reads PMTiles directly and runs on our OkHttp 5. Cached areas draw with the map server stopped.
