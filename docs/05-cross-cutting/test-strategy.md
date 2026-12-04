# Test Strategy

| | |
|---|---|
| Status | **Deferred** (see [Phase 5 index](README.md)). Draft |
| Last updated | 2026-12-03 |
| Inputs | [NFRs](../01-requirements/nfr.md), [conventions §10](../04-tsd/00-service-conventions.md), TSD §11 sections, [failure modes](../02-hla/failure-modes.md), [threat model](threat-model.md) |

## 1. Principles
1. **Invariants first.** The six correctness invariants (NFR §3) get the most test effort, in code and in production.
2. **Test where the risk is.** Concurrency, money and flaky mobile networks break ride-hailing; UI polish rarely does.
3. **Every failure mode is a test.** Each row F1–F18 has an automated fault-injection test (§6).
4. **Fast feedback.** Pull-request checks finish in under 15 minutes; slower suites run after merge.
5. **No production personal data outside production.** Test data is synthetic (§10).

## 2. Test levels

| Level | What | Tools | Runs |
|---|---|---|---|
| Unit | Domain rules, pure functions (eligibility, `FinalizeFare`, posting templates) | Go `testing`, table tests | Every PR |
| Property | State machines and invariants with random event sequences | `pgregory.net/rapid` | Every PR |
| Mutation | Pricing and ledger domain packages: tests must kill ≥ 80% of mutants | `go-mutesting` | Nightly |
| Component | One service with real Postgres, Valkey, Kafka and Lua scripts | testcontainers | Every PR |
| Contract | gRPC and event schemas; BFF OpenAPI; consumer field usage | `buf breaking`, OpenAPI diff, consumer contract files | Every PR |
| Integration | Several services in an ephemeral namespace in `dev` | Helm, Go test harness | After merge |
| End-to-end scenarios | Full trips through apps' API with the fleet simulator (§4) | Simulator + scenario DSL | Staging, per release |
| Performance | NFR §2 latencies at Year 3 load and 2× headroom | k6, ghz, simulator | Staging, per release and weekly |
| Fault injection | F1–F18 (§6) | AWS FIS, Chaos Mesh | Staging weekly; game days |
| Security | §7 | Several | Every PR and scheduled |
| Mobile | Devices, networks, battery, data use, version matrix (§8) | Device lab, network shaping | Per app release |

**Contract tests for events:** each consumer keeps a small file listing the fields it reads from each event type;
CI fails a producer change that removes or retypes one. `buf breaking` alone catches wire breaks, not meaning.

## 3. Invariant tests (NFR §3)

| Invariant | Pre-production tests | Production check |
|---|---|---|
| 1. One active assignment per driver | Property test of the driver state machine; concurrency test: 1,000 parallel `AcceptOffer` and `AssignDriver` calls on one driver, with Valkey failover and pod kills in the middle → at most one trip | Observability §4 monitor |
| 2. Exactly-once transitions | Property tests on the trip state machine; duplicate and reordered events into every consumer | Rejected-transition metric |
| 3. Ledger balances | Property test: any sequence of money events, in any order and duplicated, keeps every transaction balanced and the trial balance at zero | Hourly check, daily hash chain |
| 4. At most one charge per trip | Kill payment workers between "PSP accepted" and "state saved"; replay webhooks; double-tap booking | Reconciliation |
| 5. Reproducible fares | Golden fare cases per FSD rule; re-run of all fares from a staging day, compared bit for bit | Daily 1% replay |
| 6. Ping order | Shuffled and duplicated pings per driver; old `seq` never wins | Lower-seq write metric |

## 4. The KL fleet simulator
One tool serves load tests, dispatch quality (spike S-04), end-to-end scenarios and game days.
- **Drivers:** agents that sign in, go online, move along Valhalla routes at realistic speeds, accept or decline
  offers with configurable behaviour, and complete trips, using the real driver API and device protocol.
- **Riders:** demand generated per H3 cell and minute from a demand curve (synthetic at first, later fitted to real
  anonymised data), with quote, book and cancel behaviour.
- **Network:** per-agent impairment profiles: good 4G, congested, tunnels (30 s loss), UDP blocked (F17).
- **Scenarios:**

| Scenario | What it stresses |
|---|---|
| Friday evening rain in KL | Demand ×2, slower traffic, surge, long ETAs |
| Concert end at Bukit Jalil | 20k requests from a few cells in 30 minutes: hot cells (ADR-0004), dispatch region load |
| KLIA arrivals wave | Airport zone queue rules (REG-14), long trips |
| Iftar hour in Ramadan | Demand falls sharply then spikes; driver supply drops |
| Gateway rolling restart | 150k reconnects within 60 s |
| Eve of a public holiday | Sustained Year 3 peak for 4 hours |

- **Outputs:** NFR §2 latencies, dispatch quality (pickup ETA, acceptance, unmet demand), invariant monitors,
  cost per simulated trip.

## 5. Performance tests

| Test | Load | Pass |
|---|---|---|
| Baseline (every release candidate) | Year 3 peak for 30 min | NFR §2 p99s; no SLO burn |
| Headroom (monthly) | 2× Year 3 peak | p99 within 1.5× of target; no errors from saturation |
| Soak (monthly) | Year 1 peak for 24 h | No memory growth, no lag growth, outbox age flat |
| Spike | 3× in 60 s (concert scenario) | Load shedding works in the documented order (DR doc §6); trip actions unaffected |
| Connection storm | 150k reconnects in 60 s | Gateway recovers; offers delivered after reconnect |
| Viewport | 40k req/s through its CloudFront distribution (2× the adaptive peak), plus cache-miss storms and requests for unserved cells | Origin < 2k req/s; unserved cells answered at the edge; p99 within NFR |

## 6. Fault injection (F1–F18)

| F | Fault | How | Where, how often | Pass |
|---|---|---|---|---|
| F1 | Driver disconnects mid-offer | Network profile drops the driver's connection for 10–30 s | Simulator, every release | Offer kept or passed on correctly; no lost assignment |
| F2 | Dispatch pod crash | Chaos Mesh pod kill during matching | Weekly | Jobs resume < 15 s; no double offers |
| F3 | `valkey-geo` shard failover | ElastiCache test failover | Weekly | Drivers back < 30 s; no double booking |
| F4 | One MSK broker lost | Broker reboot | Monthly | No lost acknowledged messages |
| F5 | Kafka down | Block MSK with security-group change | Quarterly game day | Break-glass works; replay on recovery |
| F6 | Geo indexer lag | Throttle consumer | Weekly | Stale drivers excluded; autoscaling catches up |
| F7 | Push-router lag | CPU limit on push-router | Weekly | Offer expiry rules hold (DSP-BR-03) |
| F8 | Valhalla routing pool down | Scale to zero | Monthly | Haversine fallback; quotes flagged as estimates |
| F9 | Places down | Adapter fault flag | Monthly | Saved, recent and pickup points still work |
| F10 | PSP timeout | PSP sandbox fault mode / proxy delays | Weekly | Trips complete; no double charge |
| F11 | Aurora writer failover | RDS failover | Monthly | Booking retries succeed exactly once |
| F12 | Ledger consumer down | Scale to zero for 1 h | Monthly | Payout waits for watermark |
| F13 | Temporal unavailable | Block Temporal endpoint | Monthly | Workflows resume |
| F14 | Identity down | Scale to zero | Quarterly | Grace flag, no sign-outs |
| F15 | AZ lost | AWS FIS AZ power interruption | Monthly staging; quarterly prod from Year 1 | Booking SLO held |
| F16 | Region lost | DR rehearsal | Twice a year | RTO met; ledger reconciles (DR doc §8) |
| F17 | UDP blocked | Network profile | Every release | HTTP/2 fallback within 3 s |
| F18 | Duplicate events | Producer duplicates 10% of events | Weekly | No duplicate effects |

Each test is code in the repository with its pass criteria as assertions; results feed the reliability dashboard.

## 7. Security testing
- Every PR: `gosec` and Semgrep rules (including "no PII in logs" and "every resource RPC calls the ownership
  helper", conventions §5.1); `govulncheck`; secret scanning; Terraform policy checks (checkov); OpenAPI security lint.
- Images: vulnerability scan on push (ECR/Inspector); high or critical findings block promotion to prod unless
  waived with an expiry.
- Staging weekly: authenticated DAST (OWASP ZAP) on the three BFF APIs, with two test users per role to catch IDOR.
- Before launch and yearly: external pen test (APIs, apps with OWASP MASVS, ops console), ASVS L2 review.
- After launch: private bug bounty (threat model §6).

## 8. Mobile and network
- **Device lab:** the most common Android models in Malaysia in the low and mid range, plus two recent iPhones.
- **Network profiles:** as in §4, plus captive Wi-Fi and carrier-grade NAT with short UDP timeouts.
- **NFR §8 checks per driver-app release:** battery ≤ 8% per hour online, data ≤ 5 MB per hour, 30 s connection
  loss without losing an offer or trip.
- **Version matrix:** the backend is tested against the current and two previous app versions (ADR-0006);
  versions below the minimum get `426`, but SOS still works (bffs TSD §3).

## 9. Money, maps and data quality
- **Money:** PSP sandbox end-to-end suites (authorise, capture, refund, chargeback, webhook replay); payout runs
  against the bank rail's test environment; reconciliation with seeded breaks must find every one.
- **Fares:** golden cases per pricing rule (PRC-BR-xx), including tolls, waiting, destination change and
  low-confidence map matching.
- **ETA and routing:** offline evaluation of each new tile build and ETA model on held-out trips (error by hour and
  road class) before the canary (maps TSD); model changes ship in shadow mode first.
- **Data pipeline:** schema checks on lake tables; row-count reconciliation between Kafka sinks and the lake.

## 10. Test data and environments
- `dev` and `staging` use synthetic people only: generated Malaysian names; phone numbers from a test list that
  notification refuses to send to (non-production providers also run in sandbox mode); IC numbers with an
  unassigned place-of-birth code (MyKad numbers have no checksum, so this is what marks them as fake); PSP test cards.
- Analytics on production data happens in production accounts only, on pseudonymised tables.
- Production synthetic monitoring uses the `SYNTHETIC` tier and payment method (observability §8): these must be
  implemented in dispatch (never matched with real riders or drivers), pricing (a test fare table) and payments (no
  PSP call, `test:*` ledger accounts).

## 11. Release gates

| Gate | Required to pass |
|---|---|
| Pull request | Unit, property, component, contract, lint, security checks; < 15 min |
| Merge to main | Integration suite in `dev` |
| Staging candidate | End-to-end scenarios, performance baseline, migration test (upgrade and roll back on a prod-sized copy of synthetic data), weekly fault tests green |
| Production | Canary analysis (DR doc §7); synthetic probes green |
| A service joins the booking path | All of the above plus F-rows that touch it passed twice, runbooks for every alert, dashboards and SLOs live |

**Flaky tests** are quarantined within 24 hours and fixed or deleted within a week; quarantine count is on the
engineering dashboard. Coverage is measured on domain packages only (target 80%), not as a global number.

## 12. Open questions
1. Whether to buy a hosted device farm or run an in-house lab for the low-end Android range.
2. Source of realistic demand curves before launch (public transport data, competitor-free proxies, or synthetic).
