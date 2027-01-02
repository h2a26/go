# Observability, SLOs and On-Call

| | |
|---|---|
| Status | **Deferred** (see [Phase 5 index](README.md)). Draft — tracing and metrics backends subject to the ADR-0011 availability gate. Superseded for trace propagation and logging by [ADR-0014](../adr/0014-observability-trace-context-logging.md) (for example, logs are not sampled at launch). |
| Last updated | 2026-12-03 |
| Inputs | [NFR §1, §2, §3, §7](../01-requirements/nfr.md), [conventions §9](../04-tsd/00-service-conventions.md), TSD §9 sections, [failure modes](../02-hla/failure-modes.md) |

Each TSD lists its own metrics and alerts. This document sets what is shared: the pipeline, the SLO catalogue
derived from the NFRs, alerting rules, invariant monitors, logging and PII rules, and how on-call works.

## 0. What can be seen today

Everything from §1 on describes production on AWS and is **not built**. On the local stack, which is all there is:

| Question | Where |
|---|---|
| Which service calls which, and who reads which event? | [System map](../02-hla/system-map.md), [flows](../02-hla/flows.md), [endpoints](../02-hla/endpoints.md): made from the code, checked in `make ci` |
| Is it really so, now? | Grafana, **System overview**: the service graph is drawn from live traces |
| How is one flow doing, e.g. "complete, pay, earn"? | Grafana, **Flow by flow** |
| What happened to one request? | Its trace ID, from the `traceresponse` header, in Tempo; one booking is one trace, over Kafka and Temporal |
| Why did it fail? | The log line links to the trace; `PUT /loglevel` turns on debug for a while (ADR-0014 D5) |
| Business, money and safety numbers; databases, Kafka, Valkey | Grafana, the other three dashboards |
| What is in an event? | `make kafka-tail`, positions hidden |

How to use each: [local stack §6](../06-delivery/local-stack.md#6-grafana-how-the-system-is-working). **No alert is set
up**, no SLO is measured, and identity and driver-supply have only the metrics every service gets (calls, database,
runtime).

## 1. Pipeline

```mermaid
flowchart LR
  APPS["Apps: Crashlytics,<br/>client timings via BFF"] --> BFF["BFFs"]
  SVC["Go services<br/>OTel SDK via internal/obs"] --> AGT["OTel collector<br/>DaemonSet"]
  BFF --> AGT
  AGT --> GWY["OTel collector gateway<br/>tail sampling, PII redaction"]
  GWY --> AMP["Amazon Managed Prometheus<br/>metrics"]
  GWY --> TMP["Grafana Tempo on EKS<br/>traces in S3"]
  GWY --> CWL["CloudWatch Logs<br/>Infrequent Access, 14 days"]
  GWY --> FH["Firehose"] --> S3L["S3 log archive<br/>1 year, Athena"]
  AMP & TMP & CWL --> AMG["Amazon Managed Grafana<br/>dashboards, alerts"]
  AMG --> PG["Paging tool"]
```

| Signal | Backend | Retention | Why this choice |
|---|---|---|---|
| Metrics | Amazon Managed Prometheus (self-hosted Prometheus + Thanos if not in region) | 150 days | PromQL, no cluster to run |
| Traces | Grafana Tempo on EKS, storage in S3 | 14 days | Cheap object storage; tail sampling at our collector; exemplars from metrics |
| Logs | CloudWatch Logs, Infrequent Access class, for search; the collector also writes every log to S3 through Firehose | 14 days in CloudWatch; 1 year in S3 | Managed, Logs Insights for incidents; IA class halves ingest cost. The IA class has no subscription filters, so the archive is fed from the collector, not from CloudWatch |
| Audit | `ops.audit.v1` → S3 Object Lock (bffs TSD §5.5) | Per policy (≥ 7 years for money actions) | Separate from operational logs on purpose |
| Mobile | Firebase Crashlytics; client timings (`POST /v1/client-events`, batched, sampled 10%) | 30 days | Crash-free rate and booking funnel as the user sees it |

**Tail sampling** (collector gateway): keep 100% of traces with an error or slower than the route's p99 budget,
10% of booking-path and active-trip traces, 1% of the rest. Kafka and Temporal hops keep the trace through
`traceparent` in CloudEvents headers and Temporal interceptors (conventions §9).

## 2. SLO catalogue
SLIs are measured at the BFF or gateway (server side), per NFR. "Good" and "valid" define the ratio.
Availability and latency are separate SLOs: the NFR latency targets are p99, so the latency SLOs are 99%, not the
99.95% availability targets. Synthetic probe traffic (§8) is excluded from every SLI.

| SLO | SLI (good / valid) | Target (30 days) | Source |
|---|---|---|---|
| Quote availability | `POST /quotes` non-5xx / all | 99.95% | rider-bff |
| Quote latency | `POST /quotes` < 300 ms / non-5xx | 99% (NFR p99) | rider-bff |
| Booking availability | `POST /trips` non-5xx / all | 99.95% | rider-bff |
| Booking latency | `POST /trips` < 250 ms / non-5xx | 99% (NFR p99) | rider-bff |
| Dispatch speed | jobs with first offer < 2 s / jobs | 99% | dispatch |
| Assignment success | requests assigned or legitimately `NO_DRIVER_FOUND` / requests (excludes internal errors and timeouts) | 99.95% | trip |
| Offer delivery | offers acked by device < 1.5 s / offers to connected devices | 99% | push-router |
| Location freshness | pings indexed < 3 s after the device fix / pings | 99% | location |
| Trip actions | arrived, start, complete, cancel non-5xx / all | 99.95% | driver-bff, rider-bff |
| Tracking to rider | position updates delivered < 3 s / updates | 99% | push-router |
| Fare finalisation | fares final < 5 s after trip end / completed trips | 99% | trip |
| Payment capture | captures settled within 1 h of `FareFinalized` / cashless trips | 99.9% | payments |
| Sign-in | sign-ins verified within 2 min of `StartOtp` / sign-ins where the user entered the correct code | 99.5% | identity, notification |
| SOS handling | SOS acknowledged by an agent < `SAF-P-05` / SOS | 99.9% (paged per event) | trust-safety |
| Ops console | ops-bff non-5xx / all | 99.5% | ops-bff |

The **booking path** SLO in NFR §1 is the composite of quote, booking and assignment; it is reported as one number
on the exec dashboard (minimum of the three availability ratios per 5-minute window).

## 3. Alerting rules
- **Burn-rate alerts only for SLOs** (multi-window, multi-burn-rate):

| Severity | Burn rate | Long window | Short window | Budget used if it continues |
|---|---|---|---|---|
| Page | 14.4× | 1 h | 5 min | 2% in 1 h |
| Page | 6× | 6 h | 30 min | 5% in 6 h |
| Ticket | 1× | 3 days | 6 h | 10% in 3 days |

- **Cause alerts** (consumer lag, outbox age, DLQ messages, shard failover) are tickets unless a TSD marks them as
  paging. Raw CPU or memory never pages.
- Every alert has a runbook link and an owner team; CI rejects an alert rule without both.
- Alerts carry city and tier labels where relevant, so a Penang-only problem reaches the right people.

## 4. Invariant monitors (NFR §3)
Correctness is watched in production, not only tested.

| Invariant | Monitor | Frequency | Action |
|---|---|---|---|
| 1. One active assignment per driver | SQL check on `trip`: drivers with > 1 non-terminal trip | Every minute | Page Marketplace; any hit is SEV2 |
| 2. Exactly-once transitions | Rejected illegal transitions per type; duplicate transition IDs in the trip event log | Continuous | Ticket over baseline |
| 3. Ledger balances to zero | Sum of entries per transaction and per day = 0; hash chain verified (threat model §6) | Hourly, daily | Page Money |
| 4. At most one charge per trip | Captures per `(trip_id, purpose)` > 1 at PSP vs ledger | Hourly reconciliation | Page Money |
| 5. Fares reproducible | Re-run `FinalizeFare` for a 1% sample of yesterday's trips from stored inputs; any difference is a bug | Daily | Ticket, SEV2 if > 0.1% differ |
| 6. Ping order | Pings dropped as older than the stored seq; state written with lower seq (must be 0) | Continuous | Page on any lower-seq write |

## 5. Dashboards (provisioned as code with each service)
- **Exec / booking path:** composite SLO, trips per minute by city, unmet demand, cancellations, ETA error.
- **Marketplace per city:** supply and demand by H3 cell, surge, offer acceptance, time to first offer, no-driver
  rate, ETA error (MAPE by hour), pickup time.
- **Connection plane:** connections by protocol (QUIC vs HTTP/2 fallback), reconnect rate, offer delivery latency,
  wake-ups sent.
- **Money:** authorisation and capture success by PSP and method, outstanding balances, refund volume by reason,
  payout status, reconciliation breaks, ledger watermark.
- **Data stores and Kafka:** per-cluster health, consumer lag per group, outbox age per service, Valkey ops/s and
  slow log, Aurora replica lag.
- **Per service:** RED per RPC and consumer, saturation, deploy markers.
- **Safety:** open cases by priority, SLA breaches, SOS acknowledgement time.

This is the target for the cloud. Five dashboards exist on the [local stack](../06-delivery/local-stack.md#6-grafana-how-the-system-is-working).
An update of the OpenTelemetry library can rename a label, and a panel then stays empty as if nothing had failed: a unit test in
`internal/grpcx` compares the names the dashboards use with those a call really sends.

## 6. Logs and PII
- JSON, one line per event, fields: `ts`, `level`, `service`, `version`, `trace_id`, `span_id`, `msg`, plus domain
  IDs (`trip_id`, `driver_id`, `rider_id` are allowed, being opaque UUIDs).
- Never logged: phone numbers, names, emails, IC numbers, tokens, OTPs, card data, chat text, exact coordinates.
  Coordinates appear only rounded to 3 decimals (~100 m) in debug logs.
- **Two layers of protection:** `internal/obs` removes the value of known PII field names when the line is written (built), and
  the collector gateway runs a redaction processor for Malaysian phone formats (`+60…`, `01x-…`), IC numbers
  (`YYMMDD-PB-####`), emails and long digit runs.
- A daily job scans a sample of yesterday's logs for those patterns; a hit opens a Security ticket (TM-24).
- Info-level logs on the booking path are sampled at 10%; warnings and errors are always kept.
- Per-service log budget (GB/day) is tracked; exceeding it for 3 days opens a ticket to the owner (cost model §5).

## 7. Metric hygiene
- No user, trip, driver or device IDs as metric labels; use exemplars to jump from a metric to a trace.
- Labels limited to bounded sets: `city`, `tier`, `route`, `method`, `result`, `reason`, `psp`.
- Each service declares its expected active series; > 2× its declared count fails the next deploy's check.

## 8. Synthetic monitoring in production
- A synthetic rider and a synthetic driver in each live city book, accept, start and complete a trip every minute.
- They use the `SYNTHETIC` tier (never shown to real riders, never offered real jobs) and the `SYNTHETIC` payment
  method, which never calls a PSP and posts to `test:*` ledger accounts excluded from finance reports.
- Probes also cover sign-in, quotes for every tier and the share-trip page. Sign-in uses a short list of probe phone
  numbers in identity that accept a fixed code from Secrets Manager and send nothing; they can only sign in to
  probe accounts, and every use is logged.
- Synthetic traffic carries `synthetic=true` on its spans and events. It is excluded from SLIs, business metrics,
  the lake's marketplace tables, surge and supply counts, and the nearby-cars snapshots.
- A failed probe in two consecutive runs pages the owning team; probes run from outside AWS too (a small external
  runner), so a CloudFront or DNS problem is caught.

## 9. On-call and incidents

| Rotation | Covers |
|---|---|
| Edge & Identity | BFFs, device-gateway, push-router, identity, notification, CloudFront, NLB |
| Marketplace | trip, dispatch, location, pricing, maps, Valhalla |
| Money | payments, ledger, PSP and bank integrations |
| Platform | EKS, Aurora, MSK, Valkey, Temporal, networking, CI/CD |
| Security | Threat model incidents, breach response (threat model §8) |
| Safety operations (staff, 24/7) | SOS and P1 cases — a human operations rota, paged by trust-safety |

| Severity | Definition | Response |
|---|---|---|
| SEV1 | Booking path or active trips down in a city, money at risk, data breach, SOS handling broken | Page all relevant rotations; incident commander; status page within 15 min |
| SEV2 | SLO burning fast without full outage; any invariant breach | Page owner rotation; incident channel |
| SEV3 | Degraded non-critical feature | Ticket, next business day |
| SEV4 | Cosmetic or internal-only | Backlog |

- Incident commander, communications lead and scribe roles for SEV1/2; the incident flags in use (identity grace,
  Kafka break-glass, emergency surge cap, payment recovery mode) are listed on one runbook page.
- Blameless post-incident review within 5 business days for SEV1/2, with actions tracked to done.
- Error-budget policy: a service that has spent its monthly budget freezes non-reliability releases until the
  budget recovers, unless the CTO waives it in writing.

## 10. Open questions
1. Tempo vs AWS X-Ray: Tempo chosen for cost and tail sampling; X-Ray is the fallback if running Tempo proves costly
   in people time.
2. Status page vendor and what riders see during a city-level incident.
