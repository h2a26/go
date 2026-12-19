# Ride-Hailing Platform — Architecture Documentation

Docs-as-code for a Malaysia-first, multi-vertical-ready ride-hailing platform on AWS.
Everything that matters before the first line of production code lives here and is reviewed via git.

## Status

| Phase | Area | Status |
|---|---|---|
| 0 | Foundations: business scope, regulatory register, glossary, NFRs, capacity model | **Draft** |
| 1 | Architecture Decision Records (ADRs) | **Drafted** — 0014, 0017, 0018, 0021 `Accepted`; 0019 `Accepted` for CI; 0001–0013, 0015, 0016, 0020 `Proposed` (gates and local evidence in [adr/README.md](adr/README.md)) |
| 2 | High-Level Architecture (C4 L1/L2, context map, AWS topology, key flows) | **Draft** — see [02-hla/](02-hla/README.md) |
| 3 | Functional Specification (FSD) per domain | **Draft** — 9 specs in [03-fsd/](03-fsd/README.md); amounts are placeholders; open owner questions listed in its index |
| 4 | Low-Level Architecture / Technical Specification (TSD) per service | **Draft** — conventions + 12 TSDs covering all 16 deployables in [04-tsd/](04-tsd/README.md) |
| 5 | Cross-cutting: threat model, observability, DR, cost, test strategy | **Deferred** — drafts kept for reference in [05-cross-cutting/](05-cross-cutting/README.md); essentials the build needs moved into ADR-0014, NFR §7 and the conventions |
| 6 | Validation spikes (region check, connection plane, Valhalla, Valkey+H3, dispatch sim) | **Planned** — 5 spike plans in [spikes/](spikes/README.md); harnesses built in [/tools](../tools/README.md); AWS runs happen in short measurement windows after the local build ([ADR-0015](adr/0015-local-development-docker.md) D3) |
| 7 | Build: platform kit and services on the local Docker stack | **Built** — 14 deployables end to end (`make e2e`): booking, service types (ADR-0020 r2), trust and safety (T1–T5b), the payment engine on simulated rails (ADR-0021: ledger of record, reconciliation, payouts, checkout, chargebacks); gaps per TSD §12; exploring the stack locally in [06-delivery/local-stack.md](06-delivery/local-stack.md) |
| 8 | Delivery: hardening, status, CI/CD | **Round 1 done** — [06-delivery/hardening.md](06-delivery/hardening.md); what is built and what is left in [06-delivery/status.md](06-delivery/status.md) |
| 9 | Mobile: `go-android` (Kotlin, Jetpack Compose) | **Skeleton runs, prototype next** — docs, spikes A-1, A-2, A-4 and the walking skeleton are done in the `go-android` repository; a Figma prototype of both apps comes before more app code ([design](design/README.md), [plan](06-delivery/app-prototype.md), [status.md §6](06-delivery/status.md#6-next-the-android-apps-go-android)) |

**Source of truth.** The core documents are ADRs, `00-business`, `01-requirements`, `02-hla`, `03-fsd` and `04-tsd`.
ADRs decide and NFRs set targets; HLA, FSDs and TSDs must agree with them, and a change to a decision starts with
its ADR. Phase 5 documents are reference only while deferred: where they disagree with a core document, the core
document wins.

## Repository map

This repository is `github.com/h2a26/go` (Go module `github.com/h2a26/go`): backend services, the platform kit,
contracts and these docs. The mobile apps live in their own repositories (`go-android`, `go-ios`); see
[ADR-0016](adr/0016-repositories-and-go-layout.md).

```
go.mod  Makefile  README.md
├── docs/            architecture documents (this tree)
├── api/proto/       contracts (Buf module), also consumed by the mobile repositories at a tag
├── gen/             Go code generated from api/proto
├── internal/        platform kit shared by all services (not importable from outside this module)
├── services/<name>/ one deployable per folder: cmd/, internal/{domain,app,adapters}, migrations/
├── e2e/             end-to-end test of the booking path (`make e2e`)
├── tools/           spike harnesses and test tools
├── deploy/local/    Docker Compose stack for local development (ADR-0015)
├── deploy/docker/   the service image (distroless, non-root, arm64; ADR-0019)
├── deploy/k8s/mesh/ Istio AuthorizationPolicy generated from internal/rpcpolicy (ADR-0017)
└── .github/         CI workflows (ADR-0019); renovate.json, .golangci.yml, .gitleaks.toml at the root
```

docs/
├── 00-business/
│   ├── business-scope.md         What we build, for whom, MVP vs 3-year
│   ├── regulatory-register.md    Malaysian legal/regulatory items and their architecture impact
│   └── glossary.md               Shared vocabulary (use these terms in every other doc)
├── 01-requirements/
│   ├── nfr.md                    SLOs, availability, latency, security, observability, data NFRs
│   └── capacity-model.md         Back-of-envelope sizing that every design must satisfy
├── adr/                          Architecture Decision Records (MADR format)
├── 02-hla/                       (Phase 2)
├── 03-fsd/                       (Phase 3)
├── 04-tsd/                       (Phase 4) service conventions and one TSD per service
├── 05-cross-cutting/             (Phase 5, deferred) threat model, observability, DR, cost, tests
├── design/                       App design shared by Android and iOS: research, UX rules, screens, design system
├── spikes/                       (Phase 6) S-00 to S-04 plans, later their results
└── 06-delivery/                  hardening, delivery status, local stack, app prototype plan
```

## Guiding principles

1. **Correctness and latency over raw throughput.** At Malaysian national scale the load is modest
   (see [capacity model](01-requirements/capacity-model.md)); the hard problems are no double-assigned
   drivers, a consistent trip state machine, flaky mobile links, ETA accuracy in KL traffic and money correctness.
2. **Few, well-bounded services.** 11 Go domain services plus 5 edge components at launch, aligned to bounded contexts
   (see the [service catalog](02-hla/README.md#service-catalog)). Split later on evidence.
3. **Vertical-agnostic platform core.** Dispatch, pricing, payments and location model a generic *job*, not a *ride*,
   so food and parcel can plug in without a rewrite.
4. **Contracts first.** Protobuf (Buf-managed) for internal APIs and events; OpenAPI for BFFs. Breaking changes fail CI.
5. **Every contested decision gets an ADR.** No HLA box without a backing ADR or NFR.
6. **Spike before commit.** Decisions marked *Proposed* are validated by a spike with stated pass/fail criteria.

## How to contribute

**Order of work.** Every change moves through the documents in this order, and each step is reviewed before the
next starts:

1. Business and requirements (scope, regulatory items, NFRs), if they change.
2. FSD: requirements, rules, parameters, acceptance criteria; open decisions listed for the owner.
3. HLA: context map, container view, and a flow when services interact in a new way.
4. ADR when a contested choice is made, with its gate written before the work.
5. TSD: API, data, events, algorithms, failure modes, tests.
6. For an app screen: its row in the [screen list](design/screens.md), then its flow **approved in Figma**
   ([steps](design/README.md#order-of-work-for-a-screen)).
7. Contracts (`api/proto`, `api/openapi`), then code and tests, then the TSD's implementation status (§12).
8. [06-delivery/status.md](06-delivery/status.md).

The app repositories follow the same order in their own `docs/`, for what is specific to their platform.

No code starts while the governing ADR's gate or the FSD's owner decisions are open. The next feature comes from
the queue in [status.md §3.2](06-delivery/status.md): trust and safety, then payments phase 2 (scoping first), with
notification, places and receipts as the apps need them.

- New decision → copy [adr/template.md](adr/template.md), next number, status `Proposed`, open a PR.
- Use terms from the [glossary](00-business/glossary.md); add new ones there first.
- Diagrams in Mermaid inside Markdown so they diff and review like code.
