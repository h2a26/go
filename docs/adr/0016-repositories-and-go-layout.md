# ADR-0016: Repositories and Go code layout

| | |
|---|---|
| Status | Proposed |
| Date | 2026-12-04 |
| Deciders | Principal Architect, platform lead, mobile lead |
| Related | [ADR-0005](0005-internal-rpc-grpc-buf-mesh.md), [ADR-0014](0014-observability-trace-context-logging.md), [ADR-0015](0015-local-development-docker.md), [conventions §1](../04-tsd/00-service-conventions.md), [HLA service catalog](../02-hla/README.md#service-catalog) |

## Context and problem statement

The product is called **go**. The platform has 16 Go deployables (11 domain services and 5 edge components), a
platform kit shared by all of them, Protobuf and OpenAPI contracts, spike and test tools, and native Android
(Kotlin, Jetpack Compose) and iOS apps still to come. Two questions must be settled before the first service is
written, because both are expensive to change later:

1. **How many repositories?** One for everything, one per service, or something in between.
2. **How is the Go code laid out**, so that it is idiomatic Go (what the Go team recommends and what Go tooling
   assumes) and keeps the microservices independent?

"Cloud-native microservices" constrains the second question more than the first. A microservice is an
*independently deployable and independently owned* unit with its own data (ADR-0007, DB-per-service), its own
release and its own scaling; the CNCF definition says nothing about repositories. Independence comes from the build,
deploy and data boundaries, so the repository decision is about team workflow and Go tooling.

## Decision drivers

- **Go tooling works best with one module per repository.** The Go team's guidance (go.dev, "Managing module
  source" and "Organizing a Go module") is that a repository normally holds one module, with more than one only
  when parts must be versioned and released separately. Multi-module repositories need prefixed tags
  (`services/trip/v1.2.0`), `replace` directives or `go.work`, and `go test ./...` stops at module boundaries.
- **Atomic change across a contract.** A Protobuf change, its producer and its consumers (for example
  `TripRequested` used by trip, dispatch and the BFFs) should land in one reviewed change, checked by `buf breaking`.
- **One platform kit, one version.** Every service must use the same tracing, logging and outbox code (ADR-0014);
  versioned library releases across 16 repositories create skew that breaks end-to-end tracing quietly.
- **Team size:** about 6–10 backend engineers in the first year. Coordination cost grows with repositories, and
  the benefits of separate repositories (access control per team, independent toolchains) matter at hundreds of
  engineers.
- **Mobile is a different world:** Gradle and Xcode toolchains, macOS CI runners, app-store release trains,
  different reviewers. Mixing them with Go makes every CI run and checkout heavier for both sides.
- **Independent deployment must still hold:** a change to one service must build, test and deploy only that service.

## Considered options

### Repositories
1. **One repository for everything** (Go, Android, iOS, docs).
2. **One repository per service** (16 Go repositories plus a platform-kit library repository, a contracts
   repository and the mobile ones).
3. **One repository for the Go backend (with docs and contracts), one per mobile platform** (chosen).

Option 1 forces Go, Gradle and Xcode into one CI pipeline and one access model; tools like Bazel or Nx would be
needed to keep builds fast, which is a large cost for a small team. Option 2 is what large organisations with
independent teams do, but for us it means 18+ repositories, a platform kit released as a versioned library, contract
changes spread over many pull requests, and version skew between services that share invariants (one driver per
trip spans trip, dispatch and location). Option 3 keeps everything that changes together in one place and
separates what has a different toolchain and release rhythm.

### Go modules inside the backend repository
- **a. One module for the whole backend** (chosen).
- **b. One module per service in the same repository, tied together with `go.work`.**

Option b gives each service its own dependency versions, which we do not want: the same `grpc`, `pgx` and
OpenTelemetry versions everywhere is a feature (one security upgrade, one behaviour). It also brings the tooling
friction listed above. A service can still be built, tested and deployed on its own in a single module
(`go build ./services/trip/...`).

## Decision

### D1. Repositories

| Repository | Contents | Local folder |
|---|---|---|
| `github.com/h2a26/go` | Go module `github.com/h2a26/go`: all backend services, the platform kit, tools, generated Go code; **the architecture docs**; **the API contracts** (`api/proto`, `api/openapi`); the local Docker stack | `go/` |
| `github.com/h2a26/go-android` | Driver and rider Android apps (Kotlin, Jetpack Compose), with their own ADRs (`AND-NNNN`) and specs in `docs/` | `go-android/` |
| `github.com/h2a26/go-ios` | iOS apps | `go-ios/` (later) |

- The local workspace (`/Users/heinhtetaung/work/go`, where development sessions start) is a plain folder, not a
  repository: it holds the three clones side by side, so one editor or agent session can see backend and mobile
  together while each keeps its own Git history and CI.
- **Docs live in the backend repository** because ADRs and TSDs change in the same pull request as the code they
  govern. Mobile repositories keep their own app-level docs and link to the platform ADRs and FSDs.
- **The backend repository owns the contracts.** Mobile repositories generate their clients from it, pinned to a
  tag: Buf can read a Git input directly (`https://github.com/h2a26/go.git#subdir=api/proto,tag=api/v1.4.0`); a Buf
  Schema Registry module can replace this later without changing the apps' code. Contract releases are tagged
  `api/vX.Y.Z`; `buf breaking` against the last tag runs on every backend pull request.
  `go-android` vendors the files of a tag into its `contracts/` folder with their checksums (its AND-0004 D1), so its
  CI builds without access to this private repository.

### D2. Go layout of the backend repository

```
go.mod                      module github.com/h2a26/go
docs/                       architecture (ADRs, business, requirements, HLA, FSDs, TSDs, spikes)
api/proto/                  Buf module: rh/<domain>/v1/*.proto
api/openapi/                BFF OpenAPI specs
gen/                        Go code generated from api/proto (checked in, never edited)
internal/                   platform kit: obs, config, clock, apperr, grpcx, kafkax, outbox, pgdb, idem, run, ...
services/<name>/            one deployable
  cmd/<name>/main.go        package main: wiring only
  internal/domain/          entities, state machines, rules: no I/O
  internal/app/             use cases, ports (interfaces) and transactions
  internal/adapters/        grpc server, postgres, kafka consumers, clients of other services
  migrations/               versioned SQL
tools/                      spike harnesses and test tools (fleetsim, devicesim, routebench, matchbench)
deploy/local/               Docker Compose stack (ADR-0015)
```

Why this is idiomatic Go:
- **Commands in `cmd/`, packages in `internal/`.** This is the Go team's recommended layout for server projects:
  nothing here is a library for other modules, so shared code goes in `internal/`, which the compiler refuses to let
  any other module import. There is **no `pkg/` directory**: it is a community habit (golang-standards/project-layout
  is not an official standard) that signals "public library", which this code is not.
- **Service boundaries are enforced by the compiler.** Each service keeps its code in `services/<name>/internal/`.
  Go's `internal` rule means `services/dispatch` cannot import `services/trip/internal/...`; services share only
  the platform kit (`internal/`) and the generated contracts (`gen/`). A dependency between services exists only as
  a gRPC call or an event, exactly as in production.
- **Small packages named for what they provide** (`outbox`, `kafkax`, `obs`), no `util` or `common` packages, no
  package-level mutable state, constructors taking their dependencies explicitly, interfaces declared by the
  consumer (in `app`) rather than the implementer.
- **One module, one `go.sum`, one Go version**, upgraded together.

### D3. Independence of services inside one repository
- **Build and test:** CI computes the services affected by a change (their own folder, or `internal/`, `gen/` or
  `api/` for all) and builds, tests and publishes only those images.
- **Release:** each service has its own image, tag, Helm release and rollout; deploying trip never redeploys
  dispatch.
- **Data:** each service owns its schema and role (ADR-0007); no service reads another's tables.
- **Ownership:** `CODEOWNERS` assigns each `services/<name>/` folder to its team.

### D4. When to split
Move a service to its own repository only when one of these holds and CI path filtering cannot solve it: a team
outside the backend group owns it, it needs access control the rest must not have, or its release process differs
(for example a regulated payments component). Because the service's code is already isolated in
`services/<name>/internal/`, moving it is mechanical.

## Consequences

**Positive**
- A contract change and every affected service change in one reviewed pull request, with `buf breaking` and the
  end-to-end trace test (ADR-0014 D8) run against all of them.
- One platform kit version means tracing, logging and the outbox behave the same in every service.
- Mobile teams keep their own toolchains and release trains, and consume versioned contracts.
- Go tooling works without workarounds: `go test ./...`, `go vet ./...`, `gopls` and `govulncheck` cover the whole
  backend.

**Negative / risks**
- CI must do change detection, or every pull request builds everything. Mitigation: path-based filters from day
  one; a build-graph tool only if build times exceed 10 minutes.
- One module means one dependency set: a library one service needs is visible to all. Mitigation: `depguard` rules
  for libraries limited to certain services (for example vendor SDKs only in their adapter packages).
- Contracts used by mobile live in the backend repository; mobile builds depend on backend tags. Mitigation:
  tagged `api/vX.Y.Z` releases and `buf breaking`.

## Validation
- A change to one service's `internal/` builds and deploys only that service in CI.
- An attempt to import another service's `internal/` package fails to compile (checked once by a test package).
- Review trigger: backend engineers above about 50, or a second organisation contributing services.
