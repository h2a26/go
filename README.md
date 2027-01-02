# go — backend

Backend of **go**, a Malaysia-first ride-hailing platform: every Go service, the shared platform kit, the API
contracts and the architecture docs, in one Go module, `github.com/h2a26/go`. The mobile apps live in their own
repositories, [go-android](https://github.com/h2a26/go-android) and [go-ios](https://github.com/h2a26/go-ios), and
consume the contracts from `api/proto` at tags `api/vX.Y.Z`. Why this layout: [ADR-0016](docs/adr/0016-repositories-and-go-layout.md);
the rules: [service conventions](docs/04-tsd/00-service-conventions.md).

**Start here:** [what is built and what is next](docs/06-delivery/status.md) · [which service calls which](docs/02-hla/system-map.md) ·
[each flow step by step](docs/02-hla/flows.md) · [every endpoint](docs/02-hla/endpoints.md). The last three are made from the code: `make sysmap`.

```
docs/           architecture: ADRs, business, requirements, HLA, FSD, TSD (start at docs/README.md)
api/proto/      Buf module: gRPC services, device protocol, events (rh.<domain>.v1)
api/openapi/    OpenAPI 3.1 of the BFFs (rider, driver, ops); servers generated into gen/openapi (`make openapi`)
gen/            Go code generated from api/proto and api/openapi (checked in)
internal/       platform kit: obs, config, clock, apperr, grpcx, kafkax, outbox, pgdb, idem, run, valkeyx, authn,
                driverstate, fieldcrypt, edge, bffkit; geo, valhalla (+ valhallafake) and mapmatch for maps
services/       one folder per deployable: trip, identity, driver-supply, location, maps, pricing, dispatch,
                device-gateway, push-router, ledger, payments, trust-safety, rider-bff, driver-bff, ops-bff
e2e/            end-to-end test of the booking and payment path (`make e2e`, ADR-0014 D8)
tools/          spike harnesses and dev tools: fleetsim, devicesim, routebench, matchbench, pingsend, deviceapp, devidp
                (tools/README.md); sysmap draws the system map from the code
deploy/local/   Docker Compose stack standing in for the AWS services (ADR-0015)
```

## Local development

Needs Docker, Go 1.26 and `make`. Run everything from the repository root.

```bash
make maps-tiles         # once: download the Malaysia OSM extract (~260 MB) and build Valhalla tiles into data/maps
make maps-basemap       # once, needed by the apps: download ~2.5 GB and build the map they draw (~5 min) into data/maps
make maps-search        # once, for place search: download ~540 MB and build the index (~8 min) into data/maps
make up                 # start PostgreSQL, Kafka, Valkey, Temporal, Grafana and Valhalla (first run pulls images)
make test               # unit and property tests, race detector on; integration tests skip
make test-integration   # all tests against the stack
make e2e                # builds and starts every service, then books a ride through the BFFs (needs make maps-tiles; stop make run-* first)
make sysmap             # renew the system map, the flows and the list of endpoints in docs/02-hla from the code
make ci                 # what CI runs: format, vet, lint, contracts, generated code, tests, govulncheck, gitleaks (needs make tools ci-tools)
make down               # stop; `make reset` also deletes the data
```

Services call each other over mTLS (ADR-0017): `make up` (or `make certs`) creates a local CA and a certificate per
service and for you, the developer, in `data/certs`. Each service accepts only the callers its RPCs list in
`internal/rpcpolicy` and refuses the rest with `CALLER_NOT_ALLOWED`; your certificate may call anything, and only with
`ENV=local`. `MESH_MODE=off` turns this off for a quick experiment.

Run a service on the host against the stack:

```bash
cp deploy/local/.env.example deploy/local/.env
make run-trip           # gRPC on :9100 (reflection on), /livez and /readyz on :9101; migrates on start
make run-identity       # gRPC on :9200, admin on :9201, JWKS on :9202; local OTP code is IDENTITY_DEV_OTP
make run-driver-supply  # gRPC on :9300, admin on :9301; verifies tokens against identity's JWKS
make run-location       # gRPC on :9400, admin on :9401; no database, state in Valkey; reconciles via trip and driver-supply
make run-maps           # gRPC on :9920, admin on :9921; routes, ETAs and map matching over Valhalla, zones
make run-pricing        # gRPC on :9500, admin on :9501; quotes, surge, promos over run-maps; trip claims quotes from it
make run-dispatch       # gRPC on :9600, admin on :9601; offers trips to drivers found by location
make run-device-gateway # apps on :9700 (HTTP/3 over UDP, HTTP/2 over TCP, self-signed), internal gRPC :9702, admin :9701
make run-push-router    # admin on :9801; delivers device.outbound.v1 to the apps through the gateway
make run-ledger         # gRPC on :9900, admin on :9901; posts trip and payment events as balanced journals
make run-payments       # gRPC on :9910, admin on :9911, test card page on :9912; Temporal workflows, needs run-ledger
```

Card payments go through a stand-in card provider (payments TSD §2.3). `POST /v1/payment-methods/setup` on rider-bff
returns a `redirect_url` to its card page; enter a test card there, then `POST /v1/payment-methods/confirm` with the
`session_id` and book with the returned `method_id`. The hold is taken at booking and captured when the fare is
final; `GET /v1/trips/{id}/payment` shows it, and the driver's `GET /v1/earnings` and `/v1/balance` show the ledger.
Workflows are visible in the Temporal UI (namespace `rh`).

| Test card | Behaviour |
|---|---|
| `4111 1111 1111 1111` (Visa), `5555 5555 5555 4444` (Mastercard) | Every payment succeeds |
| `4000 0000 0000 0002` | Every payment is declined |
| `4000 0000 0000 9995` | Authorises, then declines every capture: after `PAYMENTS_CAPTURE_SCHEDULE` the trip is `UNPAID` and the rider is blocked until `POST /v1/outstanding/pay` |

The apps and the ops console talk to the BFFs over HTTP/JSON (`api/openapi/*.yaml`, BFF TSD §12):

```bash
make run-rider-bff      # :8100, admin :8101; calls identity, trip, pricing, location, driver-supply, payments
make run-driver-bff     # :8200, admin :8201; calls identity, driver-supply, dispatch, trip, pricing, ledger
make run-devidp         # :8400; stand-in staff IdP (one user per role: cs1, cs2, reviewer, safety, finance, cityops, admin, admin2)
make run-ops-bff        # :8300, admin :8301; staff sign in at http://localhost:8300/v1/auth/login, audit to ops.audit.v1
```

Every app request carries `X-Platform` and `X-App-Version`; writes carry an `Idempotency-Key`. Sign in through the
BFF with the local OTP code and the attestation `dev-passed` (accepted only with `<PREFIX>_DEV_ATTESTATION=true`):

```bash
curl -s localhost:8100/v1/auth/otp -H 'X-Platform: android' -H 'X-App-Version: 3.2.0' -H "Idempotency-Key: $(uuidgen)" \
  -H 'Content-Type: application/json' -d '{"phone":"+60123456789","device_id":"rdr-1","attestation":"dev-passed"}'
curl -s localhost:8100/v1/auth/verify -H 'X-Platform: android' -H 'X-App-Version: 3.2.0' -H "Idempotency-Key: $(uuidgen)" \
  -H 'Content-Type: application/json' -d '{"challenge_id":"<from otp>","code":"123456","device_id":"rdr-1","device":{"platform":"android"}}'
```

Then `POST /v1/quotes` and `POST /v1/trips` with `Authorization: Bearer <access_token>` and `X-Device-Id: rdr-1`
book a ride; the driver accepts with `POST /v1/offers/{offerId}/accept` on driver-bff, passing the offer frame's
`traceparent`. Errors are RFC 9457 Problems whose `type` names the reason, e.g.
`https://errors.trip.rh/TRIP_NOT_FOUND`.

Parameter sets (ADR-0018) are changed through ops-bff: sign in as `admin`, `POST /v1/params/dispatch/dispatch/proposals`
with `{"patch":{"RetryEmpty":"6s"},"note":"why"}`, then sign in as `admin2` and approve
`/v1/params/dispatch/dispatch/versions/<v>/approve`; the service applies it without a restart.

To call a service's gRPC API directly, use your developer certificate (reflection is on locally):

```bash
alias rh-curl='bin/buf curl --cacert data/certs/ca.crt --cert data/certs/developer.crt --key data/certs/developer.key --protocol grpc'
```

Quote a ride with a promo, then book it with the returned quote (trip verifies the signed copy itself if pricing is
down). `pricing seed-promo` creates a campaign and works only with `ENV=local`:

```bash
set -a; . deploy/local/.env; set +a; go run ./services/pricing/cmd/pricing seed-promo -code HELLO20 -kind PERCENT -value 20 -cap 500
rh-curl -d '{"rider_id":"<uuid>","session_id":"s1","promo_code":"HELLO20",
  "pickup":{"lat_e7":31578000,"lng_e7":1017119000},"dropoff":{"lat_e7":31340000,"lng_e7":1016860000}}' \
  https://localhost:9500/rh.pricing.v1.PricingService/CreateQuotes
rh-curl -d '{"request_id":"<uuid>","rider_id":"<same uuid>",
  "quote_id":"<offers[0].quote.quoteId>","payment_method_id":"CASH","signed_quote":"<offers[0].signedQuote>"}' \
  https://localhost:9100/rh.trip.v1.TripService/CreateTrip
```

Surge needs supply: location samples online drivers every `LOCATION_SAMPLE_EVERY`, and pricing's leader recomputes
every `PRICING_SURGE_EVERY`; `rh-curl -d '{"city":"KUL","tier":"car"}' https://localhost:9500/rh.pricing.v1.PricingService/GetSurgeMap` shows it.

A driver app is `tools/deviceapp`: it connects to the gateway with an access token from `VerifyOtp` (see below),
prints every frame as a JSON line, acks the ones that need it, and with `-report` sends the driver's location at the
interval the gateway asks for (4 s, 2 s on a trip). Then query location:

```bash
go run ./tools/deviceapp -target localhost:9700 -insecure -token-file driver.token -report 3.1578,101.7119
rh-curl -d '{"point":{"lat_e7":31578000,"lng_e7":1017119000},"tier":"car"}' \
  https://localhost:9400/rh.location.v1.LocationService/Nearby
```

`-proto h2` uses HTTP/2 instead of HTTP/3. `tools/pingsend` still writes pings straight to Kafka, bypassing the gateway.

A driver is returned by `Nearby` only once driver-supply has put them online and they move at a believable speed:
a jump faster than 200 km/h marks them suspect for 10 minutes.

With all of the services above running and a driver app connected and reporting near the pickup, a booking reaches
the driver as an `OfferCreated` frame within milliseconds; the app acks it, which starts the 15 s countdown. The
frame's `traceparent` and `offerId` go into the accept (`GetActiveOffer` shows the open offer too):

```bash
rh-curl -d '{"driver_id":"<driver_id>"}' \
  https://localhost:9600/rh.dispatch.v1.DispatchService/GetActiveOffer
rh-curl -H 'traceparent: <frame traceparent>' \
  -d '{"offer_id":"<offerId>","driver_id":"<driver_id>","request_id":"<uuid>"}' \
  https://localhost:9600/rh.dispatch.v1.DispatchService/AcceptOffer
```

The trip becomes `DRIVER_ASSIGNED`: the rider's app gets the `TripUpdated` frame and then the driver's position every
2 s, and the driver's app reports every 2 s. Without an answer the offer is withdrawn (`OfferWithdrawn` frame) when
the countdown ends, or after 22 s if the app never acked it, and goes to the next driver; a round with nobody left
ends in `NO_DRIVER_FOUND` after `DISPATCH_SEARCH_TIMEOUT` (3 min). A user who is not connected gets the must-see frames
when they reconnect (and a wake-up push, logged by push-router until notification exists).
`ExplainJob` with `{"job_id":"<trip_id>"}` shows every search's ranked candidates and each offer's outcome.

Sign in locally without a phone (`bin/buf` comes from `make tools`):

```bash
rh-curl -d '{"phone":"+60123456789","role":"RIDER","device_id":"dev-1"}' \
  https://localhost:9200/rh.identity.v1.IdentityService/StartOtp
rh-curl \
  -d '{"challenge_id":"<from StartOtp>","code":"123456","device_id":"dev-1","device":{"platform":"ANDROID"}}' \
  https://localhost:9200/rh.identity.v1.IdentityService/VerifyOtp
```

| Local service | Address | Stands in for |
|---|---|---|
| PostgreSQL 17.11 + PostGIS 3.7 (built locally, native on Apple Silicon) | `localhost:5432` (databases `accounts`, `platform`, `trip`, `ledger`; one role and schema per service) | Aurora PostgreSQL |
| Kafka (KRaft, one broker, topics from `deploy/local/kafka/topics.txt`) | `localhost:9092` | Amazon MSK |
| Valkey | `localhost:6379` | ElastiCache for Valkey |
| Temporal | `localhost:7233`, UI http://localhost:8233 | Temporal |
| `tools/devidp` | http://localhost:8400 | The company IdP (staff sign-in to the ops console) |
| Grafana (Loki, Tempo, Prometheus) | http://localhost:3000, OTLP `localhost:4317` | Managed Grafana, Tempo, CloudWatch Logs, AMP |

`make e2e` is that walk-through as a test (`e2e/`): it builds the services, migrates and starts them with
`deploy/local/.env.example` (logs in a temporary folder it prints, or `E2E_LOGS`), and drives two rides:

- driver sign-up, document review by ops, liveness and going online;
- a rider adding a card on the stand-in provider's page;
- a booking on that card, an idempotent replay and a reused key;
- the offer from the driver's stream, accepted with its `traceparent`;
- arrival, start, a drive at a believable speed and completion with the final fare;
- a second rider refused the trip;
- the card captured, and the driver's earnings and balance in the ledger;
- a second ride on a card that declines captures: the rider is blocked, refused a booking, pays the balance with
  the good card and can book again;
- an ops suspension and reactivation.

Then it checks:

- `ops.audit.v1` has an INTENT and a RESULT record for every ops write;
- Tempo has one trace from rider-bff through trip's outbox, dispatch, push-router and the gateway to driver-bff;
- the service logs carry that trace, with no ERROR lines and no phone number or coordinate.

It takes about a minute (the drives wait for the gateway to ack each 20 m). It needs the ports free (it refuses to start if a `make run-*` service holds one); `E2E_EXTERNAL=1` tests services
that are already running instead.

Every log line is JSON with `trace_id` and `span_id` ([ADR-0014](docs/adr/0014-observability-trace-context-logging.md)).
In Grafana, *Explore → Loki* finds logs by `trace_id`, `trip_id` or service, and each line links to its trace in
Tempo; one booking is one trace from the rider's request through the outbox, Kafka, dispatch and push-router to the
offer frame the gateway writes on the driver's stream (the accept continues it when the app passes on the offer frame's `traceparent`).
Log fields arrive as structured metadata, so filter on them rather than searching the text:
`{service_name="trip"} | trace_id="<id>"` or `{service_name="trip"} | trip_id="<id>"`.

## Code generation

```bash
make tools   # pinned buf and protoc plugins into bin/
make proto   # buf lint + buf generate from api/proto into gen/
```
