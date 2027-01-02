# Spike tools

Harnesses for the Phase 6 spikes ([docs/spikes](../docs/spikes/README.md)). Per spike rule 5 they are kept after
the spikes and become the test strategy's load, accuracy and simulation tools; the prototype services built during
the spikes are not kept.

| Tool | Spike | What it does |
|---|---|---|
| [`routebench`](routebench/main.go) | S-02 §3.1 | Generates KL request sets and replays Valhalla `/sources_to_targets`, `/route` and `/trace_attributes` at fixed rates, open-loop, with latency per stage |
| [`matchbench`](matchbench/main.go) | S-02 §3.3 | Runs MatchTrace (maps TSD §5.4) on recorded drives and degraded copies, compares with ground truth, and picks `PRC-P-17` by the spike's rule |
| [`devicesim`](devicesim/main.go) | S-01 §3.2 | Simulated driver and rider apps speaking `rh.device.v1` over HTTP/3 with HTTP/2 fallback: offers, acks, pings, reconnects, connection migration, unauthenticated floods. Includes a fake gateway |
| [`pingsend`](pingsend/main.go) | local dev | One driver's pings to `location.driver.ping.v1` as the device gateway would send them (headers, traceparent), moving in a straight line, bypassing the gateway |
| [`deviceapp`](deviceapp/main.go) | local dev | One driver or rider app against the real device gateway: holds the stream (reconnecting as told), acks must-see frames, reports a driver's locations at the interval the gateway asks for, and prints frames as JSON lines without coordinates |
| [`devidp`](devidp/main.go) | local dev | Stand-in staff IdP for ops-bff (`make run-devidp`, `:8400`): OIDC discovery, JWKS, an authorize page listing one user per staff role (or `login_hint`), PKCE (S256) and nonce required, single-use codes, ES256 ID tokens with `roles` and `acr=mfa`. A fresh signing key at every start; ops-bff refetches the JWKS on an unknown `kid` |
| [`sysmap`](sysmap/main.go) | docs | `make sysmap`: reads the code of every service (gRPC calls, allowlists, events, consumers, jobs, routes) and writes the [system map](../docs/02-hla/system-map.md), the [flows](../docs/02-hla/flows.md), the [endpoints](../docs/02-hla/endpoints.md) and the rows of the Flow-by-flow dashboard; `make generated` fails when they are stale |
| [`meshpolicy`](meshpolicy/main.go) | deploy | `make meshpolicy`: the Istio policies from `internal/rpcpolicy` (ADR-0017) |
| [`kafkatail`](kafkatail/main.go) | local dev | `make kafka-tail TOPIC=…`: prints a topic's records as JSON lines, decoded by their `ce_type` header, without a consumer group; locations hidden unless `-locations` |
| [`driverphone`](driverphone/main.go) | local dev | `make driver-phone`: a driver's phone behind a small HTTP API on `127.0.0.1:9799` for the Postman collection: holds the gateway stream, reports positions, hands over offers and ride checks, drives a trip along Valhalla's route 20 m a report, and can play a mock-location app |
| [`postmangen`](postmangen/main.go) | local dev | `make postman`: writes the Postman collection and environment in [`api/postman`](../api/postman), every feature step by step ([guide](../docs/06-delivery/local-stack.md)) |
| [`scripts/dev.sh`](scripts/dev.sh) | local dev | `make dev-up` / `dev-down` / `dev-status`: builds, migrates and runs devidp and every service in the background |
| [`fleetsim`](fleetsim/main.go) | S-03, S-04 | KL fleet simulator: drivers on a road graph, layered demand, scenarios (including the KLIA airport queue), an in-process reference dispatcher or the platform prototypes over gRPC, pings to Kafka, parameter sweeps, and the batched-matching (v2) comparison |

Shared code is in [`internal/`](internal): latency histogram, open-loop rate scheduler, trace synthesis and
degradation, test JWTs. Geometry, the Valhalla client and fake, and map matching moved to the platform kit
([`/internal/geo`](../internal/geo), [`valhalla`](../internal/valhalla), [`valhallafake`](../internal/valhallafake),
[`mapmatch`](../internal/mapmatch)) when the maps service started using them. The protocols (device, plus the pricing, trip, dispatch and driver-supply
subsets fleetsim calls) are in [`/api/proto`](../api/proto) and generated into `/gen`. [`scripts/build-kv-data.sh`](scripts/build-kv-data.sh)
builds the Klang Valley road graph and place layer from the Geofabrik extract (needs `osmium-tool`; downloads about
300 MB, so it runs in CI or on a workstation, and its outputs go to the ignored `data/` folder).

## Build and test

```bash
go test -race ./tools/...
```

```bash
go build -o bin/ ./tools/...
```

Regenerate protocol code after changing `/api/proto` (needs `buf`, `protoc-gen-go` v1.36.12 and `protoc-gen-connect-go`
v1.21.1 on `PATH`):

```bash
make proto
```

## Dry runs on a laptop

Every tool runs against a local fake, so the pipeline can be checked before any AWS account or test drive exists.
Numbers from fakes mean nothing; only the plumbing is being tested.

```bash
bin/routebench fake -addr 127.0.0.1:8002 &
bin/routebench gen -pois tools/routebench/testdata/kl_pois.csv -matrix 500 -route 500 -traces 20 -target http://127.0.0.1:8002 -out reqs.ndjson
bin/routebench run -requests reqs.ndjson -target http://127.0.0.1:8002 -matrix 100:30s,300:30s -route 200:30s -trace 20:30s
bin/matchbench synth -pois tools/routebench/testdata/kl_pois.csv -target http://127.0.0.1:8002 -n 40 -out drives
bin/matchbench run -drives drives -target http://127.0.0.1:8002 -out mb.csv && bin/matchbench calibrate -in mb.csv
```

```bash
bin/devicesim keys -out keys
bin/devicesim gateway -addr 127.0.0.1:8443 -jwks keys/jwks.json -offers 100 &
bin/devicesim run -target 127.0.0.1:8443 -key keys/key.pem -insecure -drivers 300 -riders 50 -duration 1m -migrate-every 20s
```

```bash
bin/fleetsim run -scenario tools/fleetsim/scenarios/concert-bukit-jalil.json -record concert.ndjson
bin/fleetsim v2eval -in concert.ndjson -burst-only
bin/fleetsim run -scenario tools/fleetsim/scenarios/klia-arrivals-wave.json -demand tools/fleetsim/demand/sample.json
bin/fleetsim run -scenario tools/fleetsim/scenarios/weekday-morning-peak.json -platform fake -speed 10   # external mode, in-process fake
```

Run every command here from the repository root (the Go module root): default paths, such as the sample POI file, are
relative to it.

## How each tool maps to the spike plans

### routebench (S-02)
- `gen` builds 1×50 matrices around weighted POIs, routes with weekday `depart_at` in peak and off-peak bands, and
  20-minute traces sampled every 2 s from real Valhalla routes. Use an OSM POI extract for the real request set;
  [`kl_pois.csv`](routebench/testdata/kl_pois.csv) is a 30-point sample with approximate coordinates.
- `run -matrix 50:60s,100:60s,...` is the rising-rate test on one pod; `-matrix 1200:10m -route 1100:10m -trace
  100:10m -trace-target <matching pool>` is the mixed Year 3 × 2 test. Latency counts from the scheduled start, so
  saturation shows up as latency rather than a quietly lower rate.
- It does not read CPU. Take vCPU for the same window from Container Insights and divide.

### matchbench (S-02)
- A drive is `<id>.csv` (`t_ms,lat,lng,acc`, ~1 Hz) plus `<id>.json` (`truth_km`, `truth_source`, optional
  `tunnels`). `run` resamples to the app's 2 s on-trip interval and applies the §3.3 degradations: drop 10–70%,
  noise 10–80 m, tunnels removed, a 2 km gap, a 5 km spoofed jump.
- Matching follows maps TSD §5.4: cleaning, 20-minute chunks with 30 s overlap stitched on the matched shape,
  `TRACE_TOO_SPARSE`, and `confidence = closeness × near share × gap penalty`. The weights are flags because this
  spike sets them.
- `calibrate` reports criterion 5 (median and p95 error on unmodified drives) and chooses `PRC-P-17` as the lowest
  confidence at which every threshold above it keeps ≥ 95% of traces within 3%, so a lucky dip is never chosen.
- `run -tolls toll_plazas.csv` maps matched edges to toll plazas (CSV `id,network,osm_way_ids,system`, way IDs
  separated by `;`, as in the maps TSD `toll_plazas` table) and compares the charges with the drive's `tolls_paid`.
  `system` follows the pricing TSD: `OPEN` plazas charge per crossing; `CLOSED` plazas (PLUS-operated highways such
  as the North–South Expressway, NKVE and ELITE) charge once per entry/exit pair within their `network`, written
  `ENTRY>EXIT` in both the detected charges and `tolls_paid`. `calibrate` then reports criterion 6: the share of
  paid tolls detected (≥ 99%) and charges detected that were not paid (must be 0). Edges inside a chunk overlap are
  counted once, consecutive edges of one plaza are one crossing, and an entry with no exit shows as `ENTRY>?`.
- Dry runs already show one thing to check with real data: the closeness term compares matched length with raw GPS
  length, and noise inflates raw length, so noisy traces score low even when the matched distance is right.

### devicesim (S-01)
- One QUIC connection (or HTTP/2 connection) per simulated device, bound to the host's secondary IPs
  (`-local-ips`) so each source IP stays under the gateway's per-IP caps. `-first-user` gives each load host its own
  user range.
- `-proto auto` behaves like the apps: HTTP/3 first, HTTP/2 after a 3 s handshake failure, QUIC retried after 10 min.
- Measures offer delivery (envelope `server_time_ms` to receipt; run chrony on all hosts), reconnect time (from loss,
  or from the end of the gateway's `reconnect-after-ms` hint), ping and ack RPC latency, duplicates, expired offers,
  offers recovered through `Sync`.
- `-migrate-every` moves each HTTP/3 connection to a new source address with quic-go's path API and checks that the
  next call uses the same connection and the same pod (`X-Gw-Pod` header): the connection-ID routing test.
- `flood` opens unauthenticated QUIC connections from a few IPs and reports how the gateway closed them (TM-11).
- Network impairment is applied outside the tool, for example
  `tc qdisc add dev ens5 root netem loss 5% delay 50ms 150ms`.
- The fake gateway (`devicesim gateway`) is a test double: it verifies test JWTs, replays the inbox after
  `last_seq`, emits offers and positions, and drains on SIGHUP. It has no Kafka, Valkey or connection-ID routing.

### fleetsim (S-03, S-04)
- Road graph from GeoJSON (`scripts/build-kv-data.sh` builds it); without `-graph` a synthetic grid city is used for
  dry runs, with a satellite grid and expressway added for a hub outside it (KLIA). Drivers cruise by random walk and
  drive A* routes to pickups and drop-offs, slowed by an hourly traffic factor and scenario events.
- Demand: the capacity model's trips per day and weekday hourly curve (busiest hour 9%), placed by weighted layers
  with their own hourly origin and destination curves (`-demand`, see [demand/README.md](fleetsim/demand/README.md)):
  OSM places from the extract, DOSM population and rail ridership by station once those files are assembled. Without
  `-demand`, the POI file is one layer plus 30% background. Year 3 assumes the Klang Valley is 60% of the 5-city
  design point.
- The reference dispatcher follows ADR-0009 in-process: candidates by straight-line ETA within `DSP-P-02` (12 min) and
  `DSP-P-03` (6 km), with an idle bonus, one offer at a time with a 15 s timeout, an L1 state check and an L2
  one-assignment-per-driver check (`double_assignments` must stay 0). Driver behaviour (acceptance falling with pickup
  ETA, missed offers, response time) and rider patience are flags.
- Airport queue (DSP-FR-07, DSP-BR-09): an `airport_queue` event defines the pickup zone and the holding geofence.
  Drivers waiting in the geofence form a FIFO queue and park; airport pickups are offered down the queue before
  anyone else. A driver outside the geofence for more than `DSP-P-09` (5 min) loses the place; an airport trip
  shorter than `DSP-P-10` (8 km) sends the driver back with a priority token to the front of the queue. Counters
  `airport_*` and the `airport_queue_wait` latency report it. Assumptions: one vehicle tier, a decline keeps the
  place (the FSD does not say), and the KLIA coordinates are placeholders until the concession's geofences exist.
- S-03: `-sink kafka -realtime` produces `LocationPing` to `location.driver.ping.v1` (key `driver_id`) at real speed;
  `-iam` signs in to MSK with `AWS_MSK_IAM` through the default AWS credential chain (Pod Identity, IRSA, instance role).
- S-04: `run` reports fulfilment, offers per matched trip, time to first offer and assignment, and pickup wait;
  `sweep` runs E4's grid of `DSP-P-01` and idle-bonus values over several seeds; `-record` plus `v2eval` is E5.
- `v2eval` matches each window twice on the same driver snapshot (greedy in arrival order vs minimum total pickup
  time) and reports the gain, so acceptance and stale snapshots affect both sides equally.

#### External mode (`-platform grpc`)
The built-in dispatcher is switched off; the simulator plays riders and drivers against the prototypes (E1–E3, E6–E7):

| Simulator action | Call |
|---|---|
| Rider books | `pricing.CreateQuotes`, then `trip.CreateTrip` (idempotent `request_id`) |
| Driver answers an offer | `dispatch.AcceptOffer` or `DeclineOffer`, after the behaviour model's response time; missed offers get no answer |
| Driver at pickup, boarding done, at drop-off | `trip.MarkArrived`, `StartTrip`, `CompleteTrip` |
| Rider runs out of patience; driver cancels after accepting | `trip.CancelTrip` (`RIDER` / `DRIVER`) |

- Calls are gRPC (Connect's `WithGRPC`) over HTTP/2: h2c for `http://` URLs, TLS for `https://`. They run on a
  worker pool so the tick never waits; results come back as events at the next tick. The JSON result gains a
  `platform` section with latency and status codes per RPC.
- Offers, withdrawals and trip updates come from `-events kafka` (the large-run shortcut: a consumer of
  `device.outbound.v1` that reads every partition without a consumer group, from the first record stamped after
  the run starts, so push-router is unaffected and nothing produced during start-up is missed) or `-events device`
  (one HTTP/2 connection per online driver to a gateway, holding `Subscribe`, acking must-see frames and sending
  pings with `ReportLocations`; for small runs, while devicesim covers HTTP/3 and scale). With `-events kafka` the
  prototypes learn positions from `-sink kafka`. Every driver who comes online calls driver-supply `GoOnline` (and
  `GoOffline` when leaving), so dispatch sees them as available; `-driver-supply-url` overrides the base URL.
- The simulator checks the invariants it can see: `double_assignments` (a trip confirmed for two drivers or a driver
  for two trips), offers to drivers on a trip (`ext_offer_to_busy`, must be 0), to offline drivers or drivers
  already showing an offer (staleness, to explain with S-03), accepts after the rider cancelled, offers that
  timed out, and `airport_offers_out_of_order` (an airport offer that passed over an eligible queued driver,
  DSP-FR-07; meaningful only when the simulator's holding area and DSP-P-09/P-10 match the dispatch
  configuration). S-04 §4 still requires the production monitors to agree.
- Time to first offer is measured on the wall clock from the booking call to the offer reaching the app, so it
  includes the quote and `CreateTrip` and is an upper bound on the server-side `TripRequested → OfferSent` time.
  An offer that arrives before the `CreateTrip` response is kept and counted once the trip ID is known.
- `-platform fake` runs the same path against an in-process stand-in (nearest free driver, sequential offers, the
  one-assignment constraints) for dry runs; `-speed` compresses time against it. Its tests also inject parallel
  offers without the accept check to prove the double-assignment counter fires.

## Still open

| Item | Needed for | State |
|---|---|---|
| Klang Valley data files | S-02, S-04 | `scripts/build-kv-data.sh` is written but has not been run (it downloads the extract). `population.csv` (DOSM) and `stations.csv` (ridership) are assembled by hand; [demand/README.md](fleetsim/demand/README.md) says how |
| Toll plaza way IDs | S-02 criterion 6 | matchbench scores tolls once a `toll_plazas.csv` exists; it comes from the maps data model and is checked on the accuracy drives |
| External mode against the prototypes | S-04 E1–E3, E6–E7 | Tested against the in-process fake and the fake gateway only. The Kafka event source has decode tests but has not met a broker |
| Airport geofences | S-04 KLIA scenario | Placeholder coordinates until the concession (REG-14) defines the zone and holding area |
| Acceptance rising with fare | S-04 §2 driver model | Acceptance depends on pickup ETA only; offers carry `est_earnings_sen`, so a fare term can be added once pricing quotes are realistic |
