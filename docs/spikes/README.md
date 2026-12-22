# Validation Spikes (Phase 6)

| | |
|---|---|
| Status | Planned — plans written, harnesses built ([/tools](../../tools/README.md)), spikes not yet run (they need AWS) |
| Last updated | 2026-12-15 |
| Inputs | [ADR index and gates](../adr/README.md), [TSDs](../04-tsd/README.md), [cost model](../05-cross-cutting/cost-model.md), [test strategy](../05-cross-cutting/test-strategy.md) |

A spike answers a question an ADR cannot answer on paper, with a measurement and a pass/fail line written **before**
the work starts. Each spike ends in a decision: the ADR moves to `Accepted`, or its documented fallback is taken.

## Inputs from the Android spikes (go-android, 2026-12-06)

The app repository ran four spikes of its own against the local backend ([results](https://github.com/h2a26/go-android/blob/main/docs/spikes/README.md)).
What they mean for this programme:

- **S-01 (connection plane):** A-1 passed on HTTP/2 through Cronet and connect-kotlin (unary, server streams, drain,
  reconnect), but **HTTP/3 was not shown locally**: Cronet did not negotiate QUIC with the gateway, most likely
  because QUIC in Chromium needs a publicly trusted certificate and the dev CA is private. S-01 must therefore be
  the first place HTTP/3 is shown, with the same spike app pointed at the AWS gateway; the HTTP/2 fallback is already
  proven.
- **S-01 battery budget:** A-3 (battery and data) has not run; it needs two physical phones and the driver app's
  foreground service. S-01's battery line still depends on it.
- **Contracts:** A-2 found eleven defects in the BFF OpenAPI specs, fixed in the backend and now checked by
  `api/openapi/spec_test.go`.
- **H3:** A-4 showed h3-java 4.5.1 on the device gives the same cells as the backend's h3-go, so apps and backend can
  share cell IDs (viewport, surge map).

## 1. Programme

| Spike | Question | Gates | Team | Length | Needs |
|---|---|---|---|---|---|
| [S-00](s00-region-availability.md) | Does ap-southeast-5 offer every managed service we rely on? | ADR-0011, 0003, 0007, 0008; venue for S-01–S-04 | Platform lead | 1 week | AWS account |
| [S-01](s01-connection-plane.md) | Does HTTP/3 over NLB QUIC passthrough work on Malaysian networks, at our scale and battery budget? | ADR-0001 | 2 backend, 1 Android, 1 iOS | 5 weeks | S-00 (NLB QUIC in region) |
| [S-02](s02-maps-valhalla.md) | Can self-hosted Valhalla meet latency, cost and accuracy targets in Malaysia? | ADR-0002 | 2 backend, 1 data, 3 test drivers | 5 weeks | Test-drive kit |
| [S-03](s03-geo-state-valkey.md) | Do Valkey + H3 hold hot cells at 2× peak, through failover? | ADR-0004, ADR-0006 viewport gate | 1 backend, 1 platform | 3 weeks | S-00 |
| [S-05](s05-open-maps.md) | Can our own map, place search and in-app navigation replace Google in the Klang Valley? | ADR-0022, AND-0014 | 1 backend, 1 Android, 1 driver with a helper | 3 weeks, apart from the programme below | The local stack; two phones for the drives |
| [S-04](s04-dispatch-simulator.md) | Does dispatch v1 meet speed and zero-double-assignment targets under chaos, and what parameters should it ship with? | ADR-0009, ADR-0005, ADR-0007 drills | 2 backend, 1 data; platform lead part-time | 6 weeks (weeks 5–10) | S-03 harness; S-02 Valhalla (haversine until then) |

```mermaid
flowchart LR
  S00["S-00 region availability<br/>week 1"] --> S01["S-01 connection plane<br/>weeks 2-6"]
  S00 --> S03["S-03 Valkey and H3<br/>weeks 2-4"]
  S02["S-02 Valhalla and ETA<br/>weeks 1-5"] --> S04["S-04 dispatch simulator<br/>weeks 5-10"]
  S03 --> S04
  S01 & S02 & S03 & S04 --> R["Results review<br/>week 11: ADR decisions"]
```

**Total: about 11 weeks.** S-04 cannot start before S-03 hands over the motion model and Valkey set-up (end of
week 4), so it runs in weeks 5–10; the results review is in week 11. The critical path is S-00 → S-03 → S-04.

**Staffing: 9 people at the peak** (weeks 2–5): 6 backend including the platform lead, 1 data, 1 Android, 1 iOS.
People move between spikes rather than adding headcount: S-03's backend engineer and the platform lead start S-04 in
week 5 (EKS, Istio ambient and Aurora set-up first); S-02's data engineer and one of its backend engineers join from
week 6. S-02's 3 test drivers are contracted, not engineers.

## 2. Other ADR gates and where they are covered

| ADR | Gate | Covered by |
|---|---|---|
| 0003 MSK | Availability in ap-southeast-5 | S-00 |
| 0005 gRPC + mesh | Client-side load balancing on scale-out | S-04 runs services on EKS with Istio ambient; scale-out test in its §4 |
| 0006 BFFs | Viewport cache load test | S-03 §4 (CloudFront distribution in front of the viewport builder) |
| 0007 Aurora | Failover and constraint drills | S-04 chaos (writer failover during matching; unique-constraint guards) |
| 0008 Temporal | Hosting and residency | Legal decision (REG-03), not a spike |
| 0010 Rust rule | Team review | Review meeting |
| 0011 Region and DR | Service availability; REG-03 | S-00; legal review |
| 0012 Ledger | Finance sign-off; REG-04/05/09 | Finance and counsel |
| 0013 Identity | Security review | Threat model, pen test before launch |

## 3. Rules for every spike
1. **Pass/fail first.** Criteria are fixed in the plan before work starts. Changing them needs the Principal
   Architect's sign-off, recorded in the plan with the reason.
2. **Time-boxed.** An inconclusive result gets at most one extra week; after that the decision is made on what is
   known, with the risk written into the ADR.
3. **Synthetic data only.** No personal data. Test drivers and field testers (S-01 carrier runs, NAT and wake-up
   probes) sign a consent form for their GPS logs, device identifiers and public IPs; these are kept only for the
   accuracy suite and the S-01 reachability table, in the `spike` account, and deleted when the results are accepted.
4. **Isolated account.** Spikes run in a dedicated `spike` workload account (AWS Organizations, same SCPs), with a
   budget alarm and weekly teardown of anything not tagged `keep`.
5. **Keep the harnesses, not the prototypes.** Load generators, the fleet simulator and accuracy suites live in
   the monorepo ([`/tools`](../../tools/README.md): `devicesim`, `routebench`, `matchbench`, `fleetsim`) and become the
   test strategy's tools. The tools README lists what they do not cover yet. Prototype service code is reference only; production
   code is written from the TSDs with normal review.
6. **Report.** Each spike ends with a report in this folder (`sNN-results.md`) using the template in §5, and a PR that
   changes the ADR status and any TSD numbers it measured.

## 4. Budget (estimate)

| Item | Amount |
|---|---|
| AWS spend in the `spike` account (load generators, EKS, MSK, Valkey, Valhalla pools) | USD 9–13k over about 11 weeks (most spend is in S-01 and S-04 load runs) |
| Devices and SIM cards (8 Android phones across 4 carriers, 2 iPhones, data plans) | RM 15k |
| Test drives (3 drivers × 5 days, fuel, tolls, OBD-II dongles) | RM 12k |
| Reference routing API calls for the ETA baseline (not Google, ADR-0022 D7; if the terms allow) | USD < 500 |

## 5. Results report template
1. Summary: pass / fail / pass with conditions, per criterion, in one table.
2. What was built and how it was run (versions, instance types, region, dates).
3. Results with charts and raw data location (S3 prefix in the `spike` account).
4. Surprises and what they change (TSD sections, parameters, cost model lines).
5. Decision and ADR status change; follow-up work.
