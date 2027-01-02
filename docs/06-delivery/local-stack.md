# The local stack: run it, look inside it, call it

How to run the whole platform on a Mac, browse its databases, topics and caches in GUI tools, watch it work in
Grafana, and call every feature step by step from Postman. Everything here is for a laptop only: the passwords are
local, and the services trust a stand-in IdP, a fixed OTP and a simulated payment provider.

## 1. Start everything

```bash
make up
```

```bash
make dev-up
```

- **`make up`** starts the containers (compose project `rh`):
  - Postgres with PostGIS, Kafka, Valkey and Temporal;
  - Valhalla, which needs `make maps-tiles` once;
  - the map the apps draw, which needs `make maps-basemap` once, after `maps-tiles` (~2.5 GB of downloads, ~5 min);
  - Photon for place search, which needs `make maps-search` once, after `maps-tiles` (~540 MB of downloads, ~8 min);
  - Grafana with Prometheus, Loki and Tempo;
  - Kafka UI and Redis Insight.
- **`make dev-up`** runs [tools/scripts/dev.sh](../../tools/scripts/dev.sh):
  1. builds devidp and the 15 services into `build/dev/bin`;
  2. applies every schema;
  3. starts them as background processes with [`deploy/local/.env.example`](../../deploy/local/.env.example) and
     JSON logs;
  4. waits until each answers `/readyz`, which takes about 15 s once built.
- **The rest of the `dev-*` commands:**
  - `make dev-status`: which services are up, and their ports;
  - `make dev-logs S=payments`: follow one service's log;
  - `make dev-restart S=payments`: rebuild and restart one service after a code change;
  - `make dev-down`: stop all of them. `make down` stops the containers, and the data stays in volumes.
- **Logs** are in `build/dev/logs/<service>.log` and in Grafana (Loki).

The e2e test can run against this stack instead of starting its own: `E2E_EXTERNAL=1 make e2e`.

## 2. Where everything is

| What | Address | Sign in |
|---|---|---|
| Postgres (PostGIS) | `localhost:5432`, databases `accounts`, `platform`, `trip`, `ledger` | `postgres` / `postgres`; each service's role uses its own name as the password (e.g. `payments` / `payments`) |
| Kafka | `localhost:9092` (plaintext); `kafka:29092` inside the compose network | none |
| Valkey | `localhost:6379` | none |
| Temporal | gRPC `localhost:7233`; UI <http://localhost:8233> | none |
| Valhalla | <http://localhost:8002> | none |
| Map tiles and label fonts | <http://localhost:8090/malaysia.json>, which names the current map file | none |
| Place search (Photon) | <http://localhost:2322/api?q=kl+sentral&lang=en> | none |
| Grafana | <http://localhost:3000>, folder **Go** | none (anonymous admin) |
| Kafka UI | <http://localhost:8080> | none |
| Redis Insight | <http://localhost:5540> | accept its terms the first time you open it |
| rider-bff, driver-bff, ops-bff | <http://localhost:8100/v1>, <http://localhost:8200/v1>, <http://localhost:8300/v1> | apps: phone OTP `123456`; console: devidp |
| devidp (staff IdP stand-in) | <http://localhost:8400> | pick a user: `reviewer`, `cs1`, `cs2`, `admin`, `admin2`, `cityops`, `finance`, `finance2`, `safety`, `safetylead` |
| Simulated PSP and bank | <http://localhost:9912> | none; card and checkout pages, `/sandbox/...` controls |
| Photos of drivers' papers | `localhost:9302`, files in `data/driver-documents`, sealed | signed links only, from driver-bff and ops-bff |
| Domain services (gRPC, mTLS) | trip 9100, identity 9200, driver-supply 9300, location 9400, pricing 9500, dispatch 9600, device-gateway 9700, ledger 9900, payments 9910, maps 9920, trust-safety 9930 | the developer certificate (§7) |
| Each service's admin port | main port + 1 (push-router 9801): `/readyz`, `/healthz` | none |

## 3. Databases in pgAdmin 4

1. In pgAdmin, choose **Tools → Import/Export Servers**, then **Import**.
2. Pick [`deploy/local/pgadmin/servers.json`](../../deploy/local/pgadmin/servers.json).
3. A group **Go local** appears, holding:
   - **postgres**, the superuser, which sees all four databases;
   - one server per service role, which sees only what that service may touch.
4. When asked, use the password from §2 (`postgres`, or the role's own name).

Each service keeps its tables in its own schema, for example `payments.charges` in the `ledger` database. Browse a
service's data through its own role, to see exactly what it can see. Change data only through the APIs: the
services cache some of it, and the outbox tables drive Kafka.

## 4. Kafka: Kafka UI and `kafka-tail`

- **Kafka UI** (<http://localhost:8080>) lists topics, partitions, consumer groups and their lag, and messages. The
  values are protobuf, so they show as bytes. The headers say what each one is (`ce_type`, `ce_id`, `ce_source`,
  `ce_time`, `traceparent`).
- **`kafka-tail`** decodes them:

```bash
make kafka-tail TOPIC=payment.charge.lifecycle.v1
```

```bash
make kafka-tail TOPIC=trip.trip.lifecycle.v1 ARGS="-from-start -n 20"
```

- **How it decodes:** [tools/kafkatail](../../tools/kafkatail/main.go) reads every partition without a consumer
  group, so it never moves a service's offsets. It decodes each record by its `ce_type` and prints JSON lines.
- **Locations are hidden** (`"[location]"`): coordinates, polylines and H3 cells are personal data. `ARGS=-locations`
  shows them, for your own debugging only; never paste that output anywhere.

## 5. Valkey in Redis Insight

Open <http://localhost:5540>, accept the terms once, and the **valkey (local)** database is already connected.

| Keys | Owner | Holds |
|---|---|---|
| `idem:<bff>:*` | BFFs | idempotency records of app and console writes |
| `rl:<bff>:*`, `{rl:otp:*}` | BFFs, identity | rate-limit counters (OTP limits per phone, device and number prefix) |
| `staff:sess:*` | ops-bff | console sessions |
| `dseq:*`, `inbox*` | device-gateway | per-device sequence numbers and the must-see inbox |
| `trace:{trip}`, `sup7:{cell}` | location | a trip's recorded trace; supply per H3 cell |
| `dem7:*`, `dem7h:*`, `q:*`, `prq:*`, `surge:<city>`, `vch:*` | pricing | demand per cell, quotes, surge, voucher holds |
| `blk:*`, `cellspd:*` | trust-safety | riders' blocked drivers; speeds per cell for the ride check |
| `drv:*` | location | where each online driver is, and their state |
| `cep:*` | device-gateway | which gateway a phone is connected to |
| `deny:*` | identity | sessions ended before their token |
| `carry:*` | pricing | fees carried to the next quote |
| `lease:*` | every service | which instance runs a periodic job |

## 6. Grafana: how the system is working

Open <http://localhost:3000> → **Dashboards → Go**. The dashboards are generated by
[`generate.py`](../../deploy/local/observability/grafana/generate.py) (`make dashboards`; `make generated` checks
them). To know **what should happen** in a flow, read it first in [flows](../02-hla/flows.md); then watch it here.

| Dashboard | What it answers |
|---|---|
| **System overview** | Is everything up? Service graph (from traces: who calls whom, rate, latency); app requests by BFF and route, 5xx, slowest routes and problems returned; gRPC calls, latency and non-OK codes by service; events handled, outbox lag, consumer lag; recent warnings and errors (Loki) |
| **Booking, money and safety** | Quotes, surge, offers, time to first offer, trip transitions, final fare vs quote; phones, gateway frames, push, location pings, Valhalla; payment engine (charges, captures, refunds, instructions), ledger posting lag, reconciliation, payouts; safety cases and fraud signals |
| **Flow by flow** | One row per flow of the [flow list](../02-hla/flows.md), from sign-in to payout: its calls between services, how long they take, errors ("No errors" when there are none), its events and what is waiting to be read |
| **Infrastructure** | Postgres (connections, commits, rows written, size, the services' pools, largest tables); Kafka (messages in by topic, lag by group, dead-letter topics with records); Valkey (ops, memory, clients, keys); Temporal; the collector |
| **Service detail** | Pick a service: its RPCs (served and called), Go runtime (goroutines, heap, GC), database pool, logs, and its slowest traces |

- **From a panel to the cause:**
  - a log line links to its trace (`trace_id`);
  - in **Explore → Tempo**, search by service or trace ID; one booking is one trace, from the rider's request to
    the driver's accept;
  - **Explore → Loki** with `{service_name="payments"} | detected_level="error"` shows one service's errors.
- **Where the data comes from:**
  - the services send traces, logs and metrics over OTLP to the collector in the Grafana container;
  - the collector also reads Postgres, Kafka, Valkey and Temporal itself
    ([`otelcol-config.yaml`](../../deploy/local/observability/otelcol-config.yaml)).
- **Following one request:** every answer of a BFF and of the gateway carries a `traceresponse` header; its trace ID opens the whole
  way in Tempo, across Kafka and Temporal too.
- **More detail from one service**, for 15 minutes and without a restart (admin port, main port + 1):

```bash
curl -X PUT 'localhost:9911/loglevel?level=debug&for=15m'
```

- **Panels with no data:** some stay empty until something happens. For example, payouts run on the payout
  schedule, and dead-letter topics fill only when an event fails.

## 7. Calling the APIs

### Postman: every feature, step by step
1. **Import** both files from [`api/postman`](../../api/postman) into Postman:
   - `go-local.postman_collection.json`;
   - `go-local.postman_environment.json`. Select the environment **Go local**.
2. **Start the driver's phone** in its own terminal:

```bash
make driver-phone
```

   [tools/driverphone](../../tools/driverphone/main.go) is the driver app's stream. It holds the device gateway
   connection, reports positions, waits for offers and drives a trip along the road. It listens on
   `127.0.0.1:9799` and prints frames without coordinates. The collection's "Phone:" requests call it.
3. **Run the collection** in order. Either:
   - use the Collection Runner;
   - or, from a terminal, `make postman-run` (Newman 6.2.3 through `npx`; needs Node).

   The whole run takes about 90 s and makes a new rider and driver each time, so it can be repeated.

| Folder | Steps |
|---|---|
| 00 Setup | every service ready; every staff login signed in through devidp (cookie and CSRF token kept) |
| 01 Driver signs up and onboards | OTP sign-in, profile, car from the catalog, seven documents, submit |
| 02 Ops reviews the documents | review queue, the driver, approve each document |
| 03 Driver goes online | training, terms, refused before liveness, liveness, refresh, online, the phone connects, held service types |
| 04 Rider signs up, adds a card and books | OTP sign-in, service types, the car nearby, card on the hosted page, quote, book, share link |
| 05 Driver takes and drives the trip | offer on the stream, accept in the booking's trace, public share page, arrived, start, drive by road, complete at the final fare |
| 06 Payment and earnings | captured and paid, the driver's earnings and balance, receipt |
| 07 Refunds and vouchers | refund request, CS approves part, four-eyes parameter change, agent refund as a voucher, the next quote uses it |
| 08 Unpaid balance and checkout | a card that declines captures, the trip ends UNPAID, booking refused, FPX fails, DuitNow pays, unblocked |
| 09 Driver's money | payout account in their own name with an OTP step-up, payouts, weekly statement, nothing due |
| 10 Finance | trial balance, journal, settlement batch and bank credit, reconciliation, a break cleared from suspense four-eyes, statements, a payout hold released by two, a chargeback contested and won |
| 11 Ops: parameters and enforcement | read-only city ops, propose and approve (four-eyes), suspend and reactivate |
| 12 Trust and safety | SOS hold and clear, P1 resolved by the lead, evidence, legal hold, reports, lost item, block, mock location, card testing with 3-D Secure |
| 13 Wrap up | the driver goes offline and the phone hangs up |

- **Requests that depend on earlier ones:** each request saves the IDs the next ones need, so after one full run any
  request can be sent again on its own. Requests that wait for something asynchronous (a capture, a voucher, a
  suspension) ask again once a second for up to 30 s, in the Runner and Newman.
- **How the headers are added:** the collection's script reads two markers.
  - `X-Go-App: rider|driver` sends the app headers (`X-Platform`, `X-App-Version`, `X-Device-Id`, the bearer token).
  - `X-Go-Staff: <login>` sends that login's session cookie and, on writes, its CSRF token.
  - Every write gets a fresh `Idempotency-Key`.
  To send a request as someone else, change the marker.
- **Change steps in [tools/postmangen](../../tools/postmangen/main.go)**, then run `make postman`. Don't edit the
  JSON by hand; `make generated` fails if the two differ.
- **Full API reference:** import `api/openapi/rider.yaml`, `driver.yaml` and `ops.yaml` into Postman.

### gRPC: calling a domain service directly
- **Who may call:** the domain services accept only mTLS from known callers. `ENV=local` also accepts the
  developer certificate made by `make certs`, for every RPC and for reflection.
- **With `buf curl`** (`make tools` installs it in `bin/`):

```bash
bin/buf curl --cacert data/certs/ca.crt --cert data/certs/developer.crt --key data/certs/developer.key --protocol grpc --list-methods https://localhost:9500
```

```bash
bin/buf curl --cacert data/certs/ca.crt --cert data/certs/developer.crt --key data/certs/developer.key --protocol grpc -d '{}' https://localhost:9500/rh.pricing.v1.PricingService/GetServiceTypeRegistry
```

- **In Postman** (New → gRPC):
  1. Open the request's TLS settings and add a client certificate for `localhost:9500`: `developer.crt`,
     `developer.key`, and `ca.crt` as the CA.
  2. Use **server reflection** to list the methods.

## 8. When something is wrong

| Symptom | Look at |
|---|---|
| `make dev-up` says a port is busy | a service started another way (`make run-*`, the e2e test, go-android's `backend.sh`) is still running: stop it |
| A service is not ready | `make dev-logs S=<service>`; `make dev-status` |
| The first quote answers 503 | Valhalla is slow on its first routes after `make up`: try again in a minute |
| Postman's "Phone:" requests fail to connect | `make driver-phone` is not running |
| Staff requests answer 401 | the console session ended (it expires, and `make reset` clears Valkey): run folder 00 Setup again |
| A panel is empty | the time range (top right); whether the flow behind it has run (§6) |
