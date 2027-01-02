# TSD 0 — Service Conventions

Every Go service follows this unless its own TSD says otherwise. Refs: ADR-0003, 0005, 0006, 0007, 0010.

## 1. Repository and code layout

[ADR-0016](../adr/0016-repositories-and-go-layout.md) decides the repositories and explains why this layout is
idiomatic Go. The backend repository `github.com/h2a26/go` is one Go module, `github.com/h2a26/go`; the mobile apps
live in `go-android` and `go-ios`.

```
go.mod  go.sum  Makefile  README.md  buf.gen.yaml  .golangci.yml
docs/                       architecture docs (this tree)
api/proto/                  Buf module: rh/<domain>/v1/*.proto (gRPC, Connect, events); tagged api/vX.Y.Z for mobile
api/openapi/                OpenAPI specs for rider-bff, driver-bff, ops-bff
gen/                        Go code generated from api/proto (checked in; `make proto`)
internal/                   platform kit, shared by all services; the compiler keeps it inside this module
  obs/        slog JSON logger, OpenTelemetry tracer and meter set-up, PII-safe attributes (ADR-0014)
  config/     environment-variable configuration with local defaults (ADR-0015)
  clock/      injectable clock (no time.Now() in domain code)
  apperr/     domain error kinds and stable reasons, free of transport types (§5)
  grpcx/      server and client set-up: otel, recovery, access log, error mapping, keepalive, health; clients connect at start
  kafkax/     franz-go wrapper: CloudEvents and trace headers, producer, consumer loop with retries and DLQ (Quiet for high-rate topics)
  outbox/     outbox writer (in the business transaction, stores traceparent) + relay (leader lock, LISTEN/NOTIFY + poll)
  pgdb/       pgx pool with query tracing, transaction helper, embedded SQL migration runner, leader-elected periodic jobs
    pgtest/   throwaway schema per integration test
  kafkax/kafkatest/  throwaway topics per integration test
  idem/       idempotency records for mutating RPCs, processed_events for consumers
  run/        process lifecycle: signals, readiness, ordered graceful shutdown (§8)
  valkeyx/    Valkey client set-up: traced commands (names only, no values), ping at start; leader-elected periodic jobs by lease
    valkeytest/  integration-test client on the local Valkey
  authn/      access-token verification: ES256 via cached JWKS, deny-list, incident grace, gRPC interceptor
  driverstate/  drv:{id} in valkey-geo: ping indexing, state compare-and-set, reconciler force and attribute scripts
  svctypes/   the service type registry reader (ADR-0020 r2): IDs and tier_mask bits from pricing, last-known and default fallback, unknown IDs skipped
  carpics/    car picture keys and colours, kept equal to design/cars/models.json by a test
  fieldcrypt/ field encryption and blind indexes for personal data (local keys; KMS in production)
  rpcpolicy/  who may call which RPC, whose data a request may name, who may write which event (ADR-0017)
  params/     versioned business values with approval (§7, ADR-0018)
  bffkit/ edge/  what the three BFFs share: idempotency, limits, version gate, problems; the client address
  geo/ mapmatch/ valhalla/  distances, cells and points on the wire; matching a trace; the Valhalla client
  devca/      local mTLS certificates
services/<name>/            one deployable
  cmd/<name>/main.go        package main: wiring only (config, obs, adapters, app, servers); no logic
  internal/domain/          entities, state machines, rules: no I/O, no logging, no transport types
  internal/app/             use cases; ports (interfaces) for what they need; transactions
  internal/adapters/        grpc server, postgres, kafka consumers, clients of other services, fakes for local runs
  migrations/               versioned SQL, embedded in the binary
tools/                      sysmap (draws docs/02-hla from the source), meshpolicy, postmangen; stand-ins (devidp, devca, driverphone);
                            spike harnesses (fleetsim, devicesim, routebench, matchbench)
deploy/local/               Docker Compose stack for local development (ADR-0015)
bin/, data/                 local tool binaries and data (ignored)
```

- **One Go module** for all backend code: one dependency graph, one Go version, atomic changes across contracts and
  services, one CI pipeline that builds and deploys only the services a change affects (ADR-0016 D3).
- **No `pkg/`.** Nothing here is a library for other modules, so shared code lives in `internal/`.
- **Service isolation is compiler-enforced:** a service's code is under `services/<name>/internal/`, which no other
  service can import. Services share only `internal/` (the kit) and `gen/` (contracts); they talk to each other only
  through gRPC and events.
- Dependency direction inside a service: `adapters → app → domain`; `domain` imports nothing from the service's
  other layers or from any I/O library. Interfaces are declared where they are used (in `app`), not next to their
  implementations.
- `cmd/<name>/main.go` builds everything explicitly (constructor injection, no DI container, no `init()` side
  effects, no package-level mutable state) and runs until a signal, then shuts down in the §8 order. It has two
  subcommands, `serve` and `migrate`.

## 2. Standard libraries

| Concern | Choice |
|---|---|
| Go toolchain | Current stable release, pinned via `toolchain` in `go.mod`; upgraded quarterly |
| Internal RPC | `google.golang.org/grpc` + Buf-generated stubs |
| Device API | `connectrpc.com/connect` on `quic-go` HTTP/3 + `net/http` HTTP/2 |
| BFF HTTP | `go-chi/chi` + `oapi-codegen` strict server |
| PostgreSQL | `jackc/pgx/v5`; SQL in the postgres adapter (`sqlc` once queries outgrow hand-written code); versioned SQL migrations embedded in each service and applied by `internal/pgdb` (`<service> migrate`, advisory-locked) |
| Kafka | `twmb/franz-go` |
| Valkey | `valkey-io/valkey-go` |
| H3 | `uber/h3-go/v4` ≥ v4.6 (pure Go since v4.6; ADR-0004) |
| Workflows | Temporal Go SDK |
| Telemetry | OpenTelemetry Go; `log/slog` JSON through `internal/obs` (ADR-0014) |
| Linting | `golangci-lint` with `sloglint` (context methods, snake_case keys) and `forbidigo` (no `fmt.Print*`, no `log` package in services) |
| Tests | stdlib `testing`; `pgregory.net/rapid` for property tests; integration tests run against the local Compose stack (`make up`), enabled by `TEST_DATABASE_URL` / `TEST_KAFKA_BROKERS` and skipped when unset |

## 3. Identifiers, time and money
- Entity IDs: **UUIDv7** (time-ordered, index-friendly). Human-facing trip code: 8-char base32 derived, shown in apps and CS.
- Large tables are range-partitioned **by UUIDv7 boundaries per month**, so the primary key stays `(id)` and
  lookups by ID prune to one partition. Any **other** uniqueness rule (e.g. one active trip per rider) goes in a
  small non-partitioned table, because PostgreSQL unique indexes on partitioned tables must include the partition key.
- Timestamps: `timestamptz` in UTC; display in Asia/Kuala_Lumpur. Domain code reads time only through `internal/clock`.
- Money: `int64` sen + currency `MYR`; never floats. Rounding per FSD conventions.
- Coordinates on the wire: `int32` degrees × 1e7 (≈ 1 cm); in PostGIS `geography(Point, 4326)` where spatial queries need it.

## 4. Transactions, outbox and idempotency

```sql
-- in every service that emits domain events
CREATE TABLE outbox (
  id          uuid PRIMARY KEY,           -- UUIDv7, also CloudEvents ce_id
  topic       text NOT NULL,
  msg_key     bytea NOT NULL,
  partition   int,                        -- explicit partition when required (dispatch regions)
  ce_type     text NOT NULL,
  payload     bytea NOT NULL,             -- protobuf
  headers     jsonb NOT NULL DEFAULT '{}',-- traceparent etc.
  created_at  timestamptz NOT NULL DEFAULT clock_timestamp(), -- not now(): see below
  published_at timestamptz
);
CREATE INDEX outbox_unpublished ON outbox (created_at, id) WHERE published_at IS NULL;

-- for consumers needing explicit dedupe
CREATE TABLE processed_events (
  consumer text NOT NULL, event_id uuid NOT NULL, processed_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (consumer, event_id)
);

-- for mutating RPCs that must be idempotent across retries
CREATE TABLE idempotency_keys (
  scope text NOT NULL, key text NOT NULL, request_hash bytea NOT NULL,
  response bytea, status text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (scope, key)
);
```

- **Rule:** a state change and its outbox rows commit in one transaction (`internal/outbox.Write(tx, ...)`).
- `created_at` is `clock_timestamp()` at insert, not the transaction start time `now()`: two transactions that change
  the same row are serialised by its lock, so the later one's rows sort after the earlier one's even when it began
  first. Per-key order therefore holds; order across keys is not promised.
- Relay: one leader per service (session advisory lock keyed by the service's schema), woken by `NOTIFY outbox` from
  an `AFTER INSERT` trigger, polls every 500 ms as a safety net, publishes in `(created_at, id)` order, marks rows
  published up to the first failure (so a failed row and everything after it retry in order).
  Each record gets CloudEvents headers (`ce_id` = row id, `ce_type`, `ce_source`, `ce_time`) and a producer span that
  continues the writer's stored trace context. On shutdown it publishes one last round.
- The relay's leader also cleans up every hour: published outbox rows after 72 hours, `processed_events` and
  `idempotency_keys` after 30 days (each table has an index on its age).
- Idempotency: BFFs hold client `Idempotency-Key`s (ADR-0006); domain RPCs that can be retried take an explicit
  `request_id` and store the result in `idempotency_keys` inside the same transaction.

## 5. Errors and deadlines

| Domain situation | gRPC code | Retry? |
|---|---|---|
| Validation failed | `INVALID_ARGUMENT` | No |
| Not found | `NOT_FOUND` | No |
| Illegal state transition / stale version | `FAILED_PRECONDITION` (+ `ErrorInfo.reason`) | No — re-read and decide |
| Duplicate create with same key | `ALREADY_EXISTS` (returns existing resource) | No |
| Dependency timeout / overload | `UNAVAILABLE` / `DEADLINE_EXCEEDED` | Yes, if method is idempotent |
| Auth | `UNAUTHENTICATED` / `PERMISSION_DENIED` | No |

`ErrorInfo.reason` values are stable, `SCREAMING_SNAKE_CASE`, documented per service, and mapped by BFFs to RFC 9457 `type` URIs.

### 5.1 Caller identity and object-level authorisation
Added by the [threat model](../05-cross-cutting/threat-model.md) (TM-07). A BFF check alone does not stop one user
reading another user's trip by changing an ID.
- BFFs and the device gateway forward the end user's access token in gRPC metadata (`authorization`); staff calls
  carry `x-staff-*` instead (bffs TSD §5.5). Service-to-service calls with no end user (consumers, workflows) carry
  neither and are authorised by the caller's SPIFFE ID alone.
- Services verify with the same `internal/authn` as the BFFs, so the identity-outage grace (identity TSD §5.8) and the
  SOS exception for recently expired tokens (bffs TSD §3) apply identically (the grace has no switch yet: it comes with AppConfig on AWS); a BFF never accepts a token that a
  domain service would then reject.
- Staff calls (only from ops-bff's SPIFFE ID) skip the ownership check and are checked against the staff roles for
  that RPC instead.
- Every domain RPC that takes a user-owned resource verifies the token locally with `internal/authn` and checks that
  the subject owns or takes part in it (the trip's rider or current driver, the method's owner, the case's reporter).
  A mismatch returns `NOT_FOUND`, never `PERMISSION_DENIED`, so IDs cannot be probed.
- The check lives in the service's application layer, one helper per resource type, and every such RPC has a test
  that calls it as a second user.

**As built (hardening round 1, ADR-0017).** Every service serves gRPC over mTLS with a certificate naming its SPIFFE
ID, and `grpcx` refuses a caller its RPC is not listed for in `internal/rpcpolicy` (`CALLER_NOT_ALLOWED`) and staff
metadata from anyone but ops-bff (`STAFF_NOT_ALLOWED`). The ownership rule for a request field is declared once per
RPC (`rpcpolicy.SubjectsFor`: the field that must equal the token's subject and the role it needs) and enforced by
`authn.SubjectInterceptor`; ownership that needs the stored resource (a trip's rider or driver, a charge's rider)
uses `authn.Owns` in the application layer. `TestEveryUserRPCRefusesASecondUser` calls every listed RPC as a second
user. A call without a user token is a service call, except that rider-bff and driver-bff always forward one: a call
from them without it is refused (`USER_TOKEN_REQUIRED`).

## 6. Consumers
- Consumer loop from `internal/kafkax`: fetch → handle → commit offsets **after** the effect is durable.
- Retries: 3 in-process with backoff, then DLQ topic `<topic>.dlq.<consumer>`; alert on any DLQ message.
- Handlers are idempotent: natural (version/seq checks) or `processed_events`.
- Ordering assumptions are stated per consumer (per key only — never across keys).
- **Producer check (TM-22):** a consumer accepts a record only if its CloudEvents source is listed for the topic in
  `internal/rpcpolicy.EventProducers`; anything else goes to the DLQ unapplied. A new topic or producer is added there
  in the same change that adds the producer.

## 7. Business parameters (`internal/params`)
FSD parameters live in the **owning** service's database as versioned sets (ADR-0018):
`PENDING_APPROVAL → SCHEDULED → ACTIVE → SUPERSEDED`, or `REJECTED`. Proposer and approver must differ when the set
requires four-eyes (OPS-BR-01), and a proposal made against a version that is no longer active cannot be approved
(`PARAMS_PROPOSAL_STALE`). Activation supersedes the previous version, sends `NOTIFY param_sets` to the owning
service's pods and writes `ParamsActivated` to `platform.params.activated.v1` through the outbox, in one transaction.
Pods hold the active version in memory and reload on the `NOTIFY` and every 60 s; if the database is unreachable the
last loaded version stays in use. A set with no stored version is seeded from the code defaults as version 1.
Versions are never edited or deleted (a trigger refuses it), so every decision can record the version it used
(`<name>@<scope>/v<n>`) and be replayed with it.

How a service adopts it: copy `internal/params/schema.sql` as its next migration (a test checks the copies), register
its set with a default, a validator (`params.Validator` refuses negative values first) and optionally `Stamp` to
copy the version into the struct, call `Store.Start` before serving and run `Store.Run`, serve
`rh.params.v1.ParamsService`, and read the set once per decision (`Set.Get`), recording the version in the decision's
row (`params_version`; ADR-0018 "As built" lists them).

Checks against the active version or another service's data go in `Def.Change`, which runs only on a proposal and
its approval; `Validate` runs on every stored version too, so it must not depend on anything that can change after
the version was approved. A stored version must always load (ADR-0020 r2: a set naming a service type the registry
no longer has still loads, and the type is skipped).

**Configuration owned by another service** is read in the background, never on a request path: at start with a short
budget, then polled by every pod, keeping the last good answer, or a built-in default at a cold start, when the owner
cannot be reached (`internal/svctypes.Reader` is the pattern). Activation events go to one pod per consumer group, so
they cannot replace the poll.

## 8. Runtime and deployment
- Distroless arm64 images; one process per container; `GOMEMLIMIT` set from the container limit.
- Graceful shutdown order: fail readiness → stop consuming → drain RPCs (deadline 20 s) → flush producers → close pools.
- HPA on CPU and RPS; PodDisruptionBudget `maxUnavailable: 1`; topology spread across 3 AZs.
- Health: `grpc.health.v1` + `/livez`, `/readyz`; readiness fails when a hard dependency (own DB) is unreachable.
- **Periodic jobs** (sweepers, expiry, weekly runs, the outbox relay) run on one pod at a time: `pgdb.Periodic` with a
  Postgres advisory lock, or `valkeyx.Periodic` with a Valkey lease for services without a database. A job that must
  not be skipped (document expiry, the weekly service-type run) checks what is due rather than assuming it ran on
  time, so a missed run catches up. Jobs stop before the pools close.

## 9. Observability baseline
[ADR-0014](../adr/0014-observability-trace-context-logging.md) is the rule set; [NFR §7](../01-requirements/nfr.md)
the targets. In short:
- Trace context (`traceparent`) propagates app → BFF/gateway → gRPC → outbox → Kafka headers → consumers →
  Temporal → device frames, and back on the driver's answer. Services never handle it by hand: `internal/obs`,
  `internal/grpcx`, `internal/kafkax`, `internal/outbox` and the BFF middleware do. Work with no caller (each round
  of a `pgdb.Periodic` or `valkeyx.Periodic` job) runs in a root span `job <name>` (`obs.RunJob`), so its queries,
  logs and events share a trace ID too.
- Error messages to callers: `grpcx` sends `INTERNAL` as "internal error" and an upstream `UNAVAILABLE` as
  "dependency unavailable"; the cause goes to the access-log line, never to the caller.
- Logs: JSON on stdout through `internal/obs`, always with `*Context` methods so `trace_id` and `span_id` are on every
  line; fields and levels per ADR-0014 D5; domain IDs (`trip_id`, `driver_id`, `rider_id`, `request_id`) on every
  line that concerns them; no PII; an error is logged once, where it is handled.
- One access-log line per RPC, HTTP request and consumed event, written by the shared middleware.
- RED metrics per RPC and per consumer (`rate`, `errors`, `duration`), consumer lag, outbox age (oldest unpublished).
- A single service can log more for a while without a restart: `PUT /loglevel?level=debug&for=15m` on its admin port. It goes
  back by itself.
- Every answer of the BFFs and the gateway carries the trace's number in `traceresponse`, so a person's report leads to its trace.
- Business metrics named `rh_<service>_<thing>_<unit>` (e.g. `rh_dispatch_time_to_first_offer_seconds`).
- Dashboards are code (`deploy/local/observability/grafana/generate.py`); a new endpoint, RPC, event or job shows up in the
  [system map](../02-hla/system-map.md) by `make sysmap`, and a new flow is added to `tools/sysmap/flows.go`. `make ci` refuses a
  stale map. Burn-rate alerts come with the first deploy.

## 10. Testing baseline
- Unit tests for domain rules; **property tests for every state machine** (random event sequences never reach an illegal state or break an invariant).
- Integration tests against the Compose stack for SQL, Lua scripts and consumers (`make test-integration`); CI starts the same stack.
- Contract tests: `buf breaking`; OpenAPI diff on BFF specs.
- Load tests (ghz/k6) and chaos experiments in staging before a service joins the booking path.
