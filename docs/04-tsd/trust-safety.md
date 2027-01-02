# TSD — Trust & Safety (`trust-safety`)

| | |
|---|---|
| Status | Built, runs locally; what is missing is in §13.1 |
| FSD | [Safety and trust](../03-fsd/07-safety.md), [Dispatch](../03-fsd/03-dispatch.md) (blocks), [Driver](../03-fsd/06-driver.md) (suspensions), [Payments](../03-fsd/04-payments.md) (holds, refund abuse) |
| ADRs | 0002 D5, 0003, 0013, 0017 (callers), 0018 (parameters) |
| Stores | Aurora `platform`, schema `trust_safety`; `valkey-edge` (block cache, cell speeds) |

## 1. Responsibilities
**Does:** SOS; safety and fraud cases with priorities and SLA timers; the data behind the live P1 view; share-trip
links; ride check (unexpected stop, route deviation); post-trip safety reports; lost items; mutual blocks; risk
decisions (`CheckRisk`); fraud signals (spoofing, promo and refund abuse, card testing); risk actions
(suspend, hold payouts, block promos) sent as events; police data-request log.
**Does not:** suspend drivers itself (driver-supply applies `RiskFlagged`), move money (payments applies holds), send SMS, push
or email (notification). Its only direct output to
apps is the ride check's question on `device.outbound.v1`.

## 2. API (`rh.safety.v1.SafetyService`, gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `RaiseSos(trip_id, user_id, role, point)` | rider-bff, driver-bff | Never rate-limited; P1 case in one transaction (§5.1) |
| `CreateShareLink(trip_id, user_id)` / `ResolveShareLink(token)` | rider-bff | The link's trip, its state and driver; rider-bff adds first name, plate, vehicle and live point for the public page (SAF-FR-04, §13.2) |
| `RespondRideCheck(check_id, user_id, answer)` | BFFs | `OK` / `NEED_HELP` (SAF-FR-05) |
| `ReportIssue(trip_id, reporter, category, text)` | BFFs | Serious categories → priority case (SAF-FR-07) |
| `ReportLostItem(trip_id, rider_id, description)` | rider-bff | SAF-FR-09, SAF-BR-15 |
| `BlockDriver(trip_id, rider_id)` / `GetBlocks(rider_id)` | rider-bff / dispatch | Mutual block list (DSP-BR-06, SAF-FR-08); dispatch calls it on every matching round (p99 < 10 ms from `blk:`) and keeps its copy only as a fallback (§5.5) |
| `CheckRisk(subject, context)` | driver-supply (`GO_ONLINE`), payments (`ADD_CARD`, `REFUND`) | `ALLOW` / `STEP_UP` / `DENY` + reasons; p99 < 30 ms, local data only. Pricing does not call it: promo blocks reach pricing as `RiskFlagged{BLOCK_PROMO}` |
| Case management: `ListCases`, `GetCase`, `AssignCase`, `AckCase`, `AddNote`, `ResolveCase`, `TakeAction`, `GetCaseEvidence` | ops-bff | `safety_agent` (first line) or `safety_lead`; the lead-only actions of SAF-BR-12 are refused to agents here as well as in ops-bff; every action and every evidence read audited |
| `PlaceLegalHold(case_id, reason, authority_ref)` / `RenewLegalHold(hold_id, note)` / `LiftLegalHold(hold_id, reason)` / `ListLegalHolds(review_due, case_id)` | ops-bff | `safety_lead` only (SAF-BR-13); a hold stops the case's purge |
| `RecordDataRequest(authority, reference, scope, case_id?, note)` / `MarkDisclosed(request_id)` / `ListDataRequests()` | ops-bff | SAF-BR-11 disclosure log; `safety_lead` only, the recording lead is the approver (§13.8) |

## 3. Data model

The tables are in `services/trust-safety/migrations`.

| Table | Holds | Rules |
|---|---|---|
| `cases` | Kind (`SOS`, `RIDE_CHECK`, `SAFETY_REPORT`, `LOST_ITEM`, `FRAUD`, `QUALITY_REVIEW`), priority, state, trip and people, times promised, who works on it, result, when it may be deleted | One open SOS and one open lost item per trip; one open quality review per driver; one open fraud case per people and signal |
| `case_events` | The timeline: every action, by whom | Only added to, until the purge |
| `evidence_tasks`, `case_evidence`, `evidence_objects` | What must still be copied; what was copied, with its hash; the copies themselves (S3 in AWS) | Never logged |
| `legal_holds` | Reason, authority, next review | An active one stops the purge |
| `risk_flags` | Subject, flag, action, the case, cleared by | Kept after the purge |
| `share_links` | Hash of the token, trip, owner, end | One live link per trip and owner |
| `ride_trips`, `ride_checks` | Trips under way with their planned road; questions asked and the answers | – |
| `reports`, `blocks`, `data_requests` | Reports; pairs of rider and driver kept apart; requests by the police | One report per person and trip |
| `trip_signals`, `pair_cancels`, `risk_attempts`, `signups` | Counts for the fraud rules: ids and times only | Deleted after 90 days |

`valkey-edge`: `blk:{rider_id}` (blocked drivers, 10 min, deleted when a block is added) and `cellspd:{cell}:{minute}` (speeds
per cell, 3 min).

## 4. Events

Written through the outbox: `SosRaised`, `CaseOpened`, `CaseResolved`, `RideCheckEscalated` and `RiskFlagged` in
`safety.case.lifecycle.v1`; `RideCheckPrompted` to both phones; `RideTripStarted` and `RideTripEnded` in the internal topic
`safety.ridecheck.trips.v1`. `RiskFlagged` names what its owner has to do: `SUSPEND_DRIVER` (driver-supply), `HOLD_PAYOUT`
(payments), `BLOCK_PROMO` (pricing). Each owner does it alone, so nobody waits for trust-safety.

Read:

| Group | From | For |
|---|---|---|
| `ts-share` | trip: a trip ended | The end of a share link; a second copy of the evidence |
| `ts-trip-router` | trip: started, ended, cancelled | The ride check's trips, by driver (§5.3); far ends and cancel patterns (§13.10) |
| `ts-ridecheck` | pings and `safety.ridecheck.trips.v1` | Ride check (§5.3) |
| `ts-integrity` | pings | False locations, impossible speed |
| `ts-identity` | identity: `AccountCreated` | New accounts per device and number range |
| `ts-sos-import` | `safety.sos.fallback.v1`, written by the BFFs | An SOS that could not be delivered |

All topics: [system map](../02-hla/system-map.md#2-events).

## 5. Key algorithms

### 5.1 SOS (SAF-FR-03, SAF-BR-08..10)
```mermaid
sequenceDiagram
  autonumber
  participant APP as Rider or driver app
  participant BFF as rider-bff or driver-bff
  participant TS as trust-safety
  participant K as Kafka
  participant NOT as notification
  participant OPS as Safety agent via ops-bff
  APP->>APP: show Call 999 at once (local, no network needed)
  APP->>BFF: POST /trips/{id}/sos (point)
  BFF->>TS: RaiseSos
  Note over TS: one transaction - P1 case, share link row, outbox SosRaised, and RiskFlagged for the driver when a rider raised it
  TS-->>APP: case id, share link
  TS->>K: SosRaised
  K-->>NOT: not built - SMS share link to emergency contacts
  TS->>OPS: page on-call queue, ack SLA SAF-P-05
  OPS->>TS: AckCase, the case, trip and evidence
  OPS-->>NOT: not built - masked call to the user
```
- The app retries `RaiseSos` until it is acknowledged; a second SOS on the trip returns the open case. A fallback by text
  message without data is not built.
- Ack not within `SAF-P-05` → escalate to the safety lead and the incident pager; the case view shows a running timer.
- **SAF-BR-10:** an SOS raised by the rider counts as an allegation against the driver until the agent classifies it,
  so the driver gets `RiskFlagged{SUSPEND_DRIVER, reason=SOS_PENDING_REVIEW}` at once: no new trips. If the agent finds
  no allegation (for example a road accident or a medical emergency), they clear the flag and the driver is reactivated
  automatically. The active trip is never cut off automatically — the agent decides. An SOS raised by the driver does
  not flag the driver.
- **Paging is a log line and a counter today** (`rh_safety_pages_total{target}`): the on-call tool is not chosen. While
  trust-safety is down nobody is paged; the SOS waits in the fallback topic.
- An agent's **live view** of the car (SAF-BR-09) is not built: the case shows the trip and its evidence.

### 5.2 Share links (SAF-FR-04)
128-bit random token, stored only as a hash in `share_links`; page served by rider-bff `/s/{token}` with
`Cache-Control: no-store` and a rate limit per IP; shows first name, plate, vehicle and arrival time (refresh every
5 s), and later the live point on our map (§13.14); no phone numbers. Expires `SAF-P-02` after trip end; revocable by
the rider. An SOS keeps a live link (SAF-BR-17).

### 5.3 Ride check (SAF-FR-05)
- **Joining pings and trips.** Pings are keyed by `driver_id`, trip events by `trip_id`, so they cannot be joined
  directly. `ts-trip-router` reads trip events, fetches the planned polyline from `trip.GetTrip` (quote snapshot, or
  the latest re-quote after a destination change) and re-publishes start and end keyed by `driver_id` to
  `safety.ridecheck.trips.v1`. That topic has the same partition count as the ping topic, and `ts-ridecheck` is
  assigned the same partition numbers of both, so each instance holds the trip state for exactly the drivers whose
  pings it reads. State: polyline and last points, for drivers on a trip only.
- **Cell speeds.** Every instance also sums the speeds of all pings it reads per H3 res-9 cell and every 10 s adds
  its sum and count to `cellspd:{cell}` (`HINCRBYFLOAT`, one hash per minute bucket). Each instance sees a hash-sample
  of drivers, and adding sums and counts merges them into an average for the whole cell. maps' live traffic (traffic-builder
  stage 2) can replace this later.
- **Route deviation:** distance from the polyline > `SAF-P-04` for 2 consecutive minutes.
- **Long stop:** speed < 3 km/h for > `SAF-P-03`, unless the cell is jammed (`cellspd` below 10 km/h).
- On detection: `ride_checks` row, `RideCheckPrompted` to both apps ("Are you OK?"); no answer within 60 s, or
  `NEED_HELP` → P1 or P2 case (P1 if `NEED_HELP`, or silence at night). On a daytime long stop an `OK` from either
  person is an answer; at night and off the road only the rider's is (SAF-BR-18). `NEED_HELP` counts at any time
  (SAF-BR-19).
- Per trip at most one prompt per kind per 10 min to avoid alarm fatigue.

### 5.4 Fraud and integrity signals (SAF-BR-01..07)

| Rule | Found by | What happens | State |
|---|---|---|---|
| SAF-BR-01 | Pings marked as false; a failed attestation in the driver's token | Suspended pending review, P3 case; cannot go online | Built; rooted phones are not seen |
| SAF-BR-02 | Faster than `SAF-P-11` between two points, twice | P3 case. The fare falls back by itself (PRC-BR-04) | Built |
| SAF-BR-03 | Rider and driver share a device or card, or ride together again and again | `HOLD_PAYOUT`, case | Not built: a nightly job over the lake. Payments applies the hold |
| SAF-BR-04 | A selfie that does not match: driver-supply suspends | P3 case | The suspension is built, the case not |
| SAF-BR-05 | New accounts per device and number range | `BLOCK_PROMO` before the first ride, P4 case | Built; by card not |
| SAF-BR-06 | Tries to add a card per rider and device | From the third 3-D Secure, from the sixth refused, P4 case | Built |
| SAF-BR-07 | Detours and far ends per driver in 30 days | P3 quality review | Built |
| SAF-BR-16 | Refunds asked per rider | An agent decides | Built |
| TM-10 (threat model) | The same pair cancelled three times in a week | P3 case, the pair is blocked | Built |

- `CheckRisk` reads only its own tables, so it stays fast and calls nobody.
- Everything can be undone: clearing a flag tells the owner, who lifts exactly what that flag did.

### 5.5 Blocks
A rider blocks a driver from a past trip; an agent or a rule blocks a pair. The block after one star (DSP-BR-06) waits for
ratings. Adding a block deletes `blk:{rider_id}`. `GetBlocks(rider)` returns the rider's set; dispatch
calls it on each matching round (deadline 50 ms) so a block made a minute ago is already honoured, and falls back to
its own copy (up to 1 h old) only when trust-safety is slow or down.

### 5.6 Case queue, staffing and SLAs (SAF-BR-12)
Priority from kind and category (SOS = P1, `NEED_HELP` ride check = P1, serious reports = P2, fraud = P3, quality and
lost items = P4). `sla_ack_by` and `sla_resolve_by` come from `SAF-P-05` and `SAF-P-06` when the case opens, with the
parameter version recorded on the case. Agents cannot work cases about themselves or related accounts (OPS-BR-05,
enforced in ops-bff and re-checked here).

Two staff roles: `safety_agent` (the outsourced first line) and `safety_lead` (in-house, on call).
- **Paging:** every P1 pages the first-line on-call queue and the safety lead when it opens. A P1 not acknowledged in
  `SAF-P-05`, or a P2 not acknowledged in its target, pages the safety lead and the incident pager. Other breaches go
  to the partner's supervisor queue and `rh_safety_sla_breaches_total{priority}`.
- **Lead-only actions:** resolving a P1, permanent deactivation, clearing an allegation's suspension (SAF-BR-10),
  legal holds and approving a data request (`RecordDataRequest` is `safety_lead` only; the caller is the approver).
- **Agents' access:** contact details and evidence only on cases assigned to them, with a reason code; no export and
  no search beyond the case queue.

### 5.7 Evidence and retention (SAF-BR-13)
- **Capture:** opening a case with a trip writes an evidence task in the same transaction; the leader-elected job
  `ts-evidence` copies the trip (`trip.GetTrip`) and its trace (`location.GetTrace`) into `case_evidence`, each object
  hashed. Chat and calls will join them with notification. For a trip still running, `TripCompleted`/`TripCancelled` for a
  trip with an open case adds a second task, which waits for the trace's final point. A failed copy is retried with backoff
  until it succeeds (a task table rather than a consumer of `CaseOpened`, which would give up to its DLQ after a few
  attempts); a task older than an hour counts in `rh_safety_evidence_missing` and alerts. Reports and photos are evidence
  from the start.
- **Purge:** `ResolveCase` sets `purge_after = resolved_at + SAF-P-07`; reopening clears it. The leader-elected job
  `ts-retention` (nightly) takes cases with `purge_after < now`, no active legal hold and `purged_at IS NULL`, deletes
  their evidence objects and `case_evidence` rows, their `case_events` timeline and `ride_checks` rows, nulls
  `trip_id`, `subject_rider_id`, `subject_driver_id` and `assignee`, and sets `purged_at`. The purge is the only
  delete path on these tables. `data_requests` are kept: they are the disclosure log.
- **Legal holds:** a hold made by a safety lead stops the purge however old the case is. Holds past `review_by` are
  listed by `ListLegalHolds(review_due)` and counted in `rh_safety_legal_holds_review_due`; a review renews
  `review_by` or lifts the hold. Lifting the last hold on a resolved case past its `purge_after` lets the next run
  purge it.

## 6. Failure modes

| Failure | Behaviour |
|---|---|
| trust-safety down during an SOS | The app has already shown Call 999; BFF retries; if still failing, the BFF writes the SOS to `safety.sos.fallback.v1` and answers `202`; `ts-sos-import` opens the case when trust-safety is back. Paging meanwhile needs notification |
| trust-safety slow or down during matching | dispatch uses its fallback copy of the block list (§5.5) |
| Kafka lag on pings | Ride checks delayed; alert if lag > 30 s (ride check is a safety feature, not best effort) |
| `CheckRisk` unavailable | Callers' documented fallback (driver-supply §6: fail open only without open flags) |

## 7. SLOs, capacity and scaling
- `RaiseSos` p99 < 300 ms, availability 99.95% (booking-path class); `CheckRisk` p99 < 30 ms.
- Ping consumers read 17.5k pings/s at peak, but keep state only for drivers on a trip (~20–25k); 6–12 pods.
- Cases: hundreds per day at launch; the queue lives in Postgres.

## 8. Configuration (parameters owned)
Two sets in `internal/params`: `trust-safety` (`SAF-P-01..10`, one person: these are targets and limits that must change
fast) and `trust-safety.risk_rules` (`SAF-P-11..16`, two people: these rules stop people by themselves). A case keeps the
version of its targets.

## 9. Observability
`rh_safety_sos_total{role}`, `rh_safety_sos_ack_seconds`, `rh_safety_pages_total{target}`,
`rh_safety_sla_breaches_total{priority}`, `rh_safety_ridecheck_prompts_total{kind}`,
`rh_safety_ridecheck_escalations_total`, `rh_safety_fraud_cases_total{signal}`, `rh_safety_evidence_missing`,
`rh_safety_legal_holds_review_due`, `rh_safety_cases_purged_total`. Must page: an SOS not acknowledged within `SAF-P-05`;
the ride check more than 30 s behind.

## 10. Security and privacy
- Case data is P1/P0 (locations, allegations); access by safety and fraud roles only, every read audited. Partner
  agents see a case's personal details only while it is assigned to them (§5.6).
- Evidence is deleted `SAF-P-07` after resolution unless held (§5.7).
- Police requests follow SAF-BR-11: the approval is recorded before the disclosure.
- Ride-check and integrity state is held in memory and in `ride_checks`; raw pings are not copied into this service.

## 11. Testing
Built, against Postgres, Kafka and Valkey: an SOS from tap to resolution and through the fallback topic; ride checks with
jams, silence, late answers and both kinds; reports, lost items, blocks with dispatch's copy; evidence with retries, purge
and holds; every fraud rule and its undoing. The e2e test does the same through the apps' API and the ops API. To do: a
drill with real people; ride checks on recorded drives to find false alarms.

## 12. Open questions
1. ~~24/7 safety staffing~~ — decided 2026-12-16: hybrid (SAF-BR-12, §5.6).
2. ~~Retention of case data and chat~~ — decided 2026-12-16: 2 years after resolution with legal hold (SAF-BR-13,
   §5.7); counsel to confirm [REG-03].
3. Whether ride check should use maps' matched route instead of the planned polyline (fewer false deviations on
   reasonable alternative roads).

## 13. What is built, and the details by part

### 13.1 Built and not built
Built: everything above that is not marked. `trust-safety serve | migrate`, gRPC `:9930`, admin `:9931`, `make
run-trust-safety`.

| Not built | Needs |
|---|---|
| Texts to emergency contacts, masked calls, chat as evidence, real paging, an SOS by text message (SAF-FR-03, 06, 09) | notification and its providers; an on-call tool |
| Live position of a P1 for the safety team (SAF-BR-09) | A call for ops and the ops web app |
| The block after one star (SAF-FR-08) | Ratings |
| `LOCK_RIDER`: stopping a rider's account | A decision, and identity's `RevokeSessions` |
| `ts-pay`: chargebacks and many refunds as a signal; SAF-BR-03; counts per card | A reader of payments' events; the lake |
| A case for a selfie that does not match (SAF-BR-04); rooted phones | The liveness vendor; the phone's own check |
| Trip PIN (SAF-FR-02) | trip and both apps (M3, part 8) |
| Opening a closed case again; evidence in S3; a database role for the purge only | Ops; AWS phase |

The parts below say how each was decided. Their numbers are used in the code.

### 13.2 Cases and SOS (2026-12-16)
- **SOS:** `RaiseSos(trip_id, user_id, role, point)` reads the trip with `trip.GetTrip` (1 s deadline) to check the
  caller is its rider or driver and to find the driver. If trip cannot answer, the P1 case still opens with the trip ID
  and the reporter, without the driver flag, and the timeline records `TRIP_LOOKUP_FAILED`; the agent can suspend
  with `TakeAction`. A second SOS on the same trip returns the open case. The answer carries the case ID and a share
  link (token and expiry); `SosRaised` carries no token (a token is a bearer secret and stays out of the event log),
  so notification will ask for a link when it is built.
- **Share links:** only a token's hash is kept, so `CreateShareLink` (and an SOS) replaces the owner's live link for
  the trip with a new one and returns its token; the consumer `ts-share` on `trip.trip.lifecycle.v1` sets
  `expires_at` to the trip's end + `SAF-P-02` on `TripCompleted` and `TripCancelled`;
  `RevokeShareLink(trip_id, user_id)`; `ResolveShareLink(token)` returns the trip ID, expiry, trip state and driver
  ID. trust-safety reads the trip with its own identity: the page has no signed-in user and trip refuses rider-bff
  calls without the rider's token (`USER_TOKEN_REQUIRED`), which stays so. rider-bff adds the driver's first name,
  plate and vehicle (driver-supply) and, while the trip is live, the driver's point (`location.GetPosition`, rider-bff
  now an allowed caller). The arrival time came on 2026-12-30 (§13.14). `GET /v1/s/{token}` is public, a
  `Browser` route (no app version gate), limited to 120 a minute per IP, and answered `Cache-Control: no-store`.
- **Flags:** `RiskFlagged{flag_id, case_id, subject_type, subject_id, flag, action, reason, cleared, actor, at_ms}`,
  key `case_id` (a flag and its clearing share the key). `SUSPEND_DRIVER` comes from a rider's SOS
  (`SOS_PENDING_REVIEW`) and from `TakeAction`. `ClearFlag(flag_id, reason)` is lead-only for an allegation's
  suspension (SAF-BR-12).
- **Case actions:** `ListCases(state, limit)`, `GetCase` (case, timeline, flags), `AssignCase`, `AckCase`,
  `AddNote`, `ResolveCase(resolution_code)` (P1 lead-only; an open `SUSPEND_DRIVER` flag must be cleared or kept by
  an explicit `keep_suspension`), `TakeAction(case_id, action=SUSPEND_DRIVER, reason)`. Actor and roles come from
  the staff token; every action is a timeline entry and an ops-bff audit record.
- **Escalation and paging:** a `Pager` port; locally it logs the page (case ID and priority only) and counts
  `rh_safety_pages_total{target}`. The job `ts-sla` (every 10 s, one pod) escalates acknowledgement breaches once
  (`cases.escalated_at`).
- **CheckRisk (GO_ONLINE):** `DENY` while the driver or the device has an uncleared flag with action
  `SUSPEND_DRIVER`; `ALLOW` otherwise. driver-supply's `sup-safety` consumer keeps `risk_flags_local`, suspends with
  the case reference (reason from the flag, evidence `SAFETY_CASE`, actor `trust-safety`) and reactivates when the
  flag is cleared; a driver on a trip finishes it (driver-supply's pending offline).
- **Fallback:** rider-bff and driver-bff write `SosFallback{trip_id, user_id, role, point, at_ms}` to
  `safety.sos.fallback.v1` when `RaiseSos` fails after retries, and answer `202` with no case; `ts-sos-import`
  raises the SOS from it (idempotent on the trip).

### 13.4 Evidence, purge and holds (2026-12-16)
- **Evidence tasks:** `evidence_tasks(case_id, phase, final_seq, due_at, attempts, created_at)`, primary key
  `(case_id, phase)`; phase `OPEN` (written with the case) or `TRIP_END` (written by `ts-share` for each open case on
  the trip, with `TripCompleted.final_seq`). `ts-evidence` (every 10 s, one pod) takes due tasks with `SKIP LOCKED`,
  captures, and deletes the task; a failure sets `due_at` with doubling backoff up to 10 min. A trip that trip does
  not know ends the task with a timeline entry `EVIDENCE_UNAVAILABLE`.
- **Sources:** `TRIP` (the `rh.trip.v1.Trip` as JSON) and `TRACE` (the `GetTraceResponse` as JSON; for
  `TRIP_END` it waits up to 5 s for `final_seq`). 
- **Objects:** an `EvidenceStore` port (`Put`, `Get`, `Delete` by object key `case/{case_id}/{phase}/{source}`, so a
  retried capture overwrites rather than duplicates); in AWS S3 under
  the trust-safety KMS key, locally the table `evidence_objects`. `case_evidence` gains `phase`. Evidence holds
  coordinates and IDs: it is never logged.
- **Reading:** `GetCaseEvidence(case_id)` (safety agent or lead) returns each item's source, phase, hash, size,
  capture time and JSON content, and appends `EVIDENCE_READ` with the reader to the timeline; ops-bff audits the read
  (`safety.evidence.read`). A purged case answers with no items and its `purged_at`.
- **Purge:** `ResolveCase` sets `purge_after = resolved_at + SAF-P-07`. `ts-retention` (`TRUST_SAFETY_RETENTION_EVERY`,
  24 h, one pod, batches of 200) purges as §5.7 says, deleting objects before rows; `risk_flags` stay (they are the
  enforcement record driver-supply mirrors). `Case` gains `purge_after_ms`, `purged_at_ms` and `legal_hold`.
- **Legal holds** (safety lead only): `PlaceLegalHold(case_id, reason, authority_ref)` (refused on a purged case,
  `CASE_PURGED`), `RenewLegalHold(hold_id, note)` (the review: `review_by = now + SAF-P-08`), `LiftLegalHold(hold_id,
  reason)`, `ListLegalHolds(review_due, case_id)`. Each is a timeline entry and an ops-bff audit record. The gauge
  `rh_safety_legal_holds_review_due` and `rh_safety_evidence_missing` are set by the `ts-sla` job.

### 13.6 Ride check (2026-12-17)
- **Trip router:** `ts-trip-router` on `trip.trip.lifecycle.v1`: on `TripStarted` it reads the trip and its planned
  route with `GetTrip(trip_id, include_route=true)`: `Trip.planned_polyline` is the stored signed quote's
  `route.polyline` (precision 6), filled only on request (`GetFareInputs` was not used: it answers only once the fare
  is final). In one transaction it upserts `ride_trips(driver_id, trip_id, rider_id,
  polyline, started_at)` and writes `RideTripStarted{driver_id, trip_id, rider_id, polyline, at_ms}` to
  `safety.ridecheck.trips.v1` through the outbox, key `driver_id`. On `TripCompleted`/`TripCancelled` it deletes the
  row and writes `RideTripEnded`. An empty polyline (maps' straight-line fallback) skips the deviation check only.
- **Co-partitioning:** `safety.ridecheck.trips.v1` has the ping topic's partition count (12 locally); both are keyed
  by `driver_id` with the same murmur2 partitioner. `ts-ridecheck` consumes both topics with range assignment, so an
  instance owns partition *p* of both. It refuses to start if the counts differ. On assignment it loads the
  `ride_trips` rows whose driver hashes to its partitions, so a restart or rebalance keeps the drivers already on a
  trip; the topic then delivers starts and ends live, applied idempotently.
- **Detection** (per ping, in memory, drivers on a trip only): *route deviation* when the distance to the planned
  route stays above `SAF-P-04` for 2 minutes; *long stop* when speed stays below 3 km/h for longer than `SAF-P-03`,
  unless the cell is jammed. Speed is the device's; a ping without one (0) uses the distance from the previous ping
  over the time between, so a phone with no speed reading never looks stopped while it moves. At most one prompt per
  trip and kind in 10 minutes (also checked in `ride_checks`). A jammed cell snoozes the stop for another `SAF-P-03`;
  mock-location pings are left to §13.10.
- **Cell speeds:** each instance sums the speeds of moving pings (speed above 0) per H3 res-9 cell and every 10 s
  adds sum and count to `cellspd:{cell}:{minute}` in Valkey (`HINCRBYFLOAT`/`HINCRBY`, 3 min expiry). A cell is
  jammed when the current and previous minute hold at least 10 moving samples averaging under 10 km/h. Stopped pings
  are left out, so one stopped car never makes its own cell look jammed.
- **Prompt:** a `ride_checks` row (`answer_by = detected_at + 60 s`, rider, driver, kind) and, through the outbox,
  an `OutboundMessage` to each party on `device.outbound.v1` (trust-safety added as a producer) with envelope type
  `RideCheckPrompted` and payload `rh.safety.v1.RideCheckPrompted{check_id, trip_id, kind, answer_by_ms}`, must-see,
  expiring at `answer_by`. A typed envelope replaces the generic `Notice`, which has no contract yet.
- **Answers:** `RespondRideCheck(check_id, user_id, answer)` from rider-bff and driver-bff (`OK` or `NEED_HELP`; the
  caller must be the check's rider or driver, otherwise not found); the first answer per party stands. `NEED_HELP`
  escalates at once.
- **Escalation:** the leader-only job `ts-ridecheck-sweep` (every 5 s) escalates checks past `answer_by` with no
  answer from either party. Escalation opens a `RIDE_CHECK` case (P1 for `NEED_HELP` or silence at night, P2
  otherwise), schedules its evidence, writes `CaseOpened` and `RideCheckEscalated{check_id, case_id, trip_id, kind,
  priority, reason}`, and pages as an SOS does by priority. Night is `SAF-P-01`'s hours in Malaysia time. A ride check
  raises no risk flag: it is not an allegation.
- **Parameters:** `SAF-P-03` and `SAF-P-04` are bounded (1–15 min; 200 m–10 km); the 60 s answer
  window and the 10 min repeat limit are fixed by SAF-FR-05 and §5.3.

### 13.8 Reports, lost items, blocks, disclosures (2026-12-17)
The owner decided the report categories, the driver hold for P2 reports and the lost-item threshold on 2026-12-17
(SAF-BR-14, SAF-BR-15, `SAF-P-09`, `SAF-P-10`).
- **Reports:** `ReportIssue(trip_id, user_id, category, text)` from rider-bff and driver-bff. The caller must be the
  trip's rider or driver (otherwise `TRIP_NOT_FOUND`), the trip must have ended (completed or cancelled,
  `REPORT_TOO_EARLY` otherwise; a live trip has SOS) and ended within `SAF-P-09` (`REPORT_WINDOW_CLOSED`). Text is
  1–4000 characters. A `SAFETY_REPORT` case at the category's priority (SAF-BR-14), its evidence task and
  `CaseOpened`; P2 pages like a ride check. `reports(trip_id, reporter_id, role, category, case_id, created_at,
  UNIQUE(trip_id, reporter_id))`: a second report by the same person adds `REPORT_TEXT` to the case's timeline and,
  if its category is more serious, raises the case's priority (and its SLA) to it. A P2 report by the rider raises
  `RiskFlagged{SUSPEND_DRIVER, flag=REPORT_PENDING_REVIEW}` exactly as a rider's SOS does (SAF-BR-10); only a safety
  lead clears it. The report text lives in the case timeline, so it is purged with the case (SAF-BR-13).
- **Lost items:** `ReportLostItem(trip_id, rider_id, description)` from rider-bff: the trip's rider, an ended trip;
  a P4 `LOST_ITEM` case (one open per trip, `one_open_lost_item_per_trip`; a repeat adds the text). Closing a
  `LOST_ITEM` case needs `RETURNED` or `NOT_RETURNED`. On `NOT_RETURNED`, if the driver now has `SAF-P-10`'s count of
  `NOT_RETURNED` cases resolved within its window and no open `QUALITY_REVIEW` case, a P3 `QUALITY_REVIEW` case about
  the driver opens. The masked call to the driver waits for notification.
- **Blocks:** `BlockDriver(trip_id, rider_id)` from rider-bff (the trip's rider blocks its driver, "from trip
  history", source `RIDER`); the case action `BLOCK_PAIR` (agent or lead) blocks the case's rider and driver, source
  `SAFETY`. Blocks are mutual and permanent (no unblock in the FSD). `GetBlocks(rider_id)` (dispatch only) reads
  `blk:{rider_id}` in Valkey (a set with a sentinel member so an empty list is cached too, 10 min expiry) and
  otherwise `blocks`; adding a block deletes the key after the commit. The 1-star block (DSP-BR-06) waits for trip
  ratings (`TripRated`), which trip does not have yet.
- **Dispatch:** each search round calls `GetBlocks` with a 50 ms deadline and marks blocked candidates `BLOCKED` in
  `Rank` (they stay in the decision log). Answers are kept per rider in memory; when trust-safety is slow or down the
  copy is used if it is at most 1 h old (§5.5), otherwise the round goes ahead unfiltered and
  `rh_dispatch_blocks_unavailable_total` counts it, because stopping all matching is worse for riders than a rare
  missed block, and the copy covers a rider who searched in the last hour.
- **Disclosures (SAF-BR-11):** `RecordDataRequest(authority, reference, scope, note)`, `MarkDisclosed(request_id)`,
  `ListDataRequests()` from ops-bff, safety lead only (SAF-BR-12): the lead who records the request is its approver.
  `scope` is the requested data in words plus an optional case ID; a request naming a case appends
  `DATA_REQUEST`/`DATA_DISCLOSED` to its timeline. The `data_requests` table keeps no personal data beyond the
  scope text; rows are kept as the disclosure log, not purged with cases.

### 13.10 Signs in the pings and trips (2026-12-17)
- **Risk rule set:** a second parameter set, `trust-safety.risk_rules`, four-eyes: `MockSuspends` (true),
  `SpeedMaxKmh` 200 and `SpeedHits` 2 within `SpeedWindow` 10 min (`SAF-P-11`), `FlaggedTrips` 5 within
  `FlaggedWindow` 30 days and `FarEndM` 1000 (`SAF-P-12`), `CancelPairs` 3 within `CancelWindow` 7 days (`SAF-P-13`).
- **`ts-integrity`** (its own consumer group on `location.driver.ping.v1`, keyed by driver, so one instance sees a
  driver's pings in order). State per driver in memory: the last good point and recent speed hits; it is dropped on
  rebalance (a few pings' hits are lost, never doubled).
  - *Mock location:* a ping with `is_mock` opens a P3 `FRAUD` case with signal `MOCK_LOCATION` and, with
    `MockSuspends`, a `SUSPEND_DRIVER` flag `MOCK_LOCATION` on the driver (driver-supply suspends it; `CheckRisk`
    denies going online). One open case per driver and signal; the consumer asks at most once a minute per driver.
  - *Impossible speed:* between consecutive non-mock points (by `seq`, at least 1 s apart by device time), the
    distance less both accuracies over the time; above `SpeedMaxKmh` it is a hit. `SpeedHits` hits within the window
    open a P3 `FRAUD` case, signal `IMPOSSIBLE_SPEED`, no action. Device time is used because buffered points arrive
    together.
- **SAF-BR-07:** `trip_signals(trip_id, driver_id, kind, at)`, kinds `ROUTE_DEVIATION` (written when a ride check
  prompts for one) and `FAR_END` (on `TripCompleted`, the final point more than `FarEndM` from the trip's dropoff,
  read with `GetTrip`). `FlaggedTrips` within the window open the driver's P3 `QUALITY_REVIEW` (one open per driver,
  shared with SAF-BR-15).
- **TM-10:** `pair_cancels(trip_id, rider_id, driver_id, at)` from `TripCancelled` with actor `RIDER` and a driver.
  `CancelPairs` within the window open a P3 `FRAUD` case (signal `CANCEL_TO_LOCATE`, both subjects) and add a block,
  source `SAFETY`, with the case.
- **Cases:** `cases.signal` names a fraud case's signal; one open `FRAUD` case per driver, rider and signal.
- **Retention:** `trip_signals` and `pair_cancels` hold only IDs and times and are deleted after 90 days by the purge.

### 13.12 Cards, refunds and new accounts (2026-12-17)
- **Rule set:** `trust-safety.risk_rules` gains `CardStepUp` 3, `CardDeny` 6 within `CardWindow` 24 h (`SAF-P-14`);
  `RefundStepUp` 3 within `RefundWindow` 30 days (`SAF-P-15`); `DeviceAccounts` 3 within `DeviceWindow` 30 days and
  `RangeAccounts` 20 within `RangeWindow` 24 h (`SAF-P-16`).
- **`CheckRisk` contexts:** `subject_type` `RIDER` for these.
  - `ADD_CARD` (payments, on `CreateSetupSession`, with the device the BFF forwards): each call is recorded in
    `risk_attempts(context, key_type RIDER|DEVICE, key, at)`; the higher of the rider's and the device's counts within
    the window decides `ALLOW`, `STEP_UP` (≥ `CardStepUp`) or `DENY` (≥ `CardDeny`, reason `CARD_TESTING`). The first
    `DENY` opens a P4 `FRAUD` case about the rider (signal `CARD_TESTING`). A device stays denied until its count in the
    window falls below `CardDeny`, so no separate block is kept.
  - `REFUND` (payments, on a rider's own new refund request; requests by agents are not checked): recorded the same
    way per rider; ≥ `RefundStepUp` within the window answers `STEP_UP` (reason `MANY_REFUNDS`). Never `DENY`.
- **payments:** `CreateSetupSessionRequest.device_id`. `STEP_UP` asks the PSP for 3-D Secure on the setup
  (`psp.SetupOptions.ThreeDS`; the stand-in page asks for a code after the card), and `ConfirmMethod` refuses a card
  the PSP did not authenticate (`CARD_NOT_AUTHENTICATED`). `DENY` refuses the setup, `FailedPrecondition`
  `CARD_ADD_LIMITED`. When trust-safety does not answer: `ADD_CARD` is treated as `STEP_UP`, `REFUND` as `STEP_UP`
  (both safe defaults: 3-D Secure, an agent). `REFUND` `STEP_UP` sends the request to an agent (`IN_REVIEW`) with the
  reason in its review.
- **identity:** `AccountCreated` gains `device_id` and `phone_range` (identity's `NumberPrefix`, the range its OTP
  velocity alarm already uses: country code and first four national digits; not personal data by itself, never
  logged).
- **`ts-identity`** (group on `identity.account.lifecycle.v1`): `signups(user_id, device_id, phone_range, at)` for
  riders; over either limit, a `RiskFlagged` `BLOCK_PROMO` flag on the rider (flag `MULTI_ACCOUNT`) attached to one
  open P4 `FRAUD` case per device or range (signal `MULTI_ACCOUNT_DEVICE:` or `MULTI_ACCOUNT_RANGE:` and a hash, so
  the case keeps no device ID or number).
- **pricing:** `prc-promo` (group on `safety.case.lifecycle.v1`) keeps `promo_blocks(rider_id, flag_id)`; a blocked
  rider's promo code answers `PROMO_NOT_ELIGIBLE`; clearing the flag removes it.
- **Cases:** the open-fraud index treats a missing driver like a missing rider, so a rider-only case is open once.
- **Retention:** `risk_attempts` and `signups` are deleted after 90 days by the purge.

### 13.14 Changes for the apps' safety screens (approved 2026-12-30)
Found while designing the M2 screens (Figma page "4 Safety"). Approved by the owner with
SAF-BR-17 to 21, and **built on 2026-12-30**. All changes fit the contracts as
additions, released as `api/v1.5.0`.

| # | Before | Change |
|---|---|---|
| 1 | `RaiseSos` calls `ReplaceLink`, so an SOS, and each retry of it, cancels the link the rider had sent | An SOS makes a link only when none is live. When one is, the answer has no `share_link` and the app uses the one it kept (SAF-BR-17) |
| 2 | `RespondRideCheck` closes the check on the first `OK` from either person | The driver's `OK` leaves the check open for the rider at night and for `ROUTE_DEVIATION`; the sweep then escalates it like silence (SAF-BR-18) |
| 3 | `NEED_HELP` on a check that already has a case only adds a line to its timeline | It also raises the case to P1, with P1's times, and pages (SAF-BR-19) |
| 4 | `SafetyReport.text` needs at least one character | Optional (SAF-BR-21) |
| 5 | `RideCheckPrompted` is defined in `rh.safety.v1`, which the apps do not copy | The same message, with the same field numbers, in `device.proto` (screens.md N10) |
| 6 | `SharedTrip` has no arrival time, though SAF-FR-04 asks for it | `arrives_at_ms`, from the live route |
| 7 | `GET /v1/s/{token}` answers JSON. **A shared link opens no page** | A small web page at `/s/{token}` on rider-bff, on our own map: car, plate, model, first name, arrival time, refreshed every 5 s. `no-store`, `noindex`, no referrer, nothing loaded from other companies, no destination and nothing about the rider |

**As built**
- **SOS:** `share_link` is unset when the caller has a live link. An app that lost its token makes a new link with
  `share-link`, which replaces the old one.
- **Ride check:** "night" is judged when the check starts. When only the rider was silent, the case's timeline shows the
  driver's answer. `NEED_HELP` after an `OK` counts too. On a case the team has already closed it opens a new P1 case.
  A repeated `NEED_HELP` from the same person does not page again.
- **Arrival time:** trust-safety asks trip's `GetLiveRoute` with its own identity (a new allowed caller), because the
  page has no signed-in user. It keeps each answer for 30 s and waits at most 500 ms; without one the page shows no time.
  `DRIVER_ASSIGNED` gives the time at the pickup, `ON_TRIP` at the destination.
- **Page:** `services/rider-bff/internal/sharepage` serves `/s/{token}` and `/s/assets/`. The page is the same for every
  link; its script reads `GET /v1/s/{token}`. A strict `Content-Security-Policy` allows this server and our map server only.
  It pauses while nobody looks at it, and asks less often after failures.
- **In production** the edge must route `/s/*` to rider-bff, and must not log these addresses: they hold the link's
  secret. The map's bucket must allow reads from other origins (CORS, with `Range`), as `basemap/nginx.conf` does.

- **The page's map** comes after the words, about 0.4 MB compressed, and the page is complete without it: when the map
  cannot load, or `RIDER_BFF_MAP_URL` is not set, there is no empty box. The car glides to each new position, fades when
  its position is over a minute old, and stays in the middle until someone moves the map; 15 s later the map follows it
  again. The page shows no destination and no route.
- **Its look** is the rider app's, with one small radish at the top ([colours](../design/colour.md) §3). A test compares
  every colour of the page and its map with `design/figma/tokens.json`.
- **Its files** are in `sharepage/www`: MapLibre GL JS 6.23.1 and the PMTiles reader 4.5.0, unchanged from npm (both
  BSD-3-Clause, `lib/licences.txt`); `map.json`, the layers of the rider's light look exported from the Android app's
  `MapStyle.kt`, to export again when that look changes (last on 2027-01-01, for the Radish colours); and the sedan
  seen from above in the eight colours. A new version of a library gets a new file name, because browsers keep these
  files for a year.
