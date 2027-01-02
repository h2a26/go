# TSD — Trust & Safety (`trust-safety`)

| | |
|---|---|
| Status | Draft — 24/7 safety staffing model open (SAF open question 1) |
| FSD | [Safety and trust](../03-fsd/07-safety.md), [Dispatch](../03-fsd/03-dispatch.md) (blocks), [Driver](../03-fsd/06-driver.md) (suspensions), [Payments](../03-fsd/04-payments.md) (holds, refund abuse) |
| ADRs | 0002 D5, 0003, 0013, 0017 (callers), 0018 (parameters) |
| Stores | Aurora `platform`, schema `trust_safety` (role and schema exist in the local stack); `valkey-edge` (share links, block cache); Kafka consumers; lake (batch fraud jobs) |

## 1. Responsibilities
**Does:** SOS; safety and fraud cases with priorities and SLA timers; the data behind the live P1 view; share-trip
links; ride check (unexpected stop, route deviation); post-trip safety reports; lost items; mutual blocks; risk
decisions (`CheckRisk`); fraud signals (spoofing, collusion, promo and refund abuse, card testing); risk actions
(suspend, lock, hold payouts, block promos) sent as events; police data-request log.
**Does not:** suspend drivers itself (driver-supply applies `RiskFlagged`), revoke sessions itself beyond calling
identity, move money (payments applies holds), send SMS, push or email (notification). Its only direct output to
apps is the in-app ride-check `Notice` on `device.outbound.v1`.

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

```sql
CREATE TABLE cases (
  id uuid PRIMARY KEY, kind text NOT NULL,      -- SOS | RIDE_CHECK | SAFETY_REPORT | LOST_ITEM | FRAUD | QUALITY_REVIEW | APPEAL_REVIEW
  priority smallint NOT NULL,                   -- 1 (P1) .. 4
  state text NOT NULL,                          -- OPEN | ACKED | IN_PROGRESS | WAITING | RESOLVED
  trip_id uuid, subject_rider_id uuid, subject_driver_id uuid,
  sla_ack_by timestamptz, sla_resolve_by timestamptz, assignee text,
  opened_at timestamptz NOT NULL, acked_at timestamptz, resolved_at timestamptz, resolution_code text
);
-- SAF-BR-13: purge_after = resolved_at + SAF-P-07, set at resolution; purged_at once the evidence and personal
-- fields are gone (the row keeps kind, priority, timings and resolution_code for statistics).
ALTER TABLE cases ADD COLUMN purge_after timestamptz, ADD COLUMN purged_at timestamptz;
CREATE INDEX cases_queue ON cases (priority, opened_at) WHERE state <> 'RESOLVED';
CREATE INDEX cases_purge_due ON cases (purge_after) WHERE purged_at IS NULL AND purge_after IS NOT NULL;

-- Evidence copied into the case when it opens (and again when a live trip ends), so it outlives each owning
-- service's routine retention. Objects in S3 under the trust-safety KMS key (locally a bytea column).
CREATE TABLE case_evidence (case_id uuid NOT NULL, seq int NOT NULL, source text NOT NULL,  -- TRACE | CHAT | CALLS | TRIP | REPORT | PHOTO
  object_key text NOT NULL, sha256 bytea NOT NULL, size_bytes bigint NOT NULL, captured_at timestamptz NOT NULL,
  PRIMARY KEY (case_id, seq));

CREATE TABLE legal_holds (id uuid PRIMARY KEY, case_id uuid NOT NULL, reason text NOT NULL, authority_ref text,
  placed_by text NOT NULL, placed_at timestamptz NOT NULL, review_by timestamptz NOT NULL,   -- placed_at + SAF-P-08, renewed on review
  lifted_by text, lifted_at timestamptz);
CREATE INDEX legal_holds_active ON legal_holds (case_id) WHERE lifted_at IS NULL;
CREATE UNIQUE INDEX one_open_sos_per_trip ON cases (trip_id) WHERE kind = 'SOS' AND state <> 'RESOLVED';

CREATE TABLE case_events (case_id uuid NOT NULL, seq int NOT NULL, type text NOT NULL, actor text NOT NULL,
  payload jsonb, at timestamptz NOT NULL, PRIMARY KEY (case_id, seq));     -- append-only timeline

CREATE TABLE blocks (rider_id uuid NOT NULL, driver_id uuid NOT NULL, source text NOT NULL,  -- LOW_RATING | RIDER | SAFETY
  created_at timestamptz NOT NULL, PRIMARY KEY (rider_id, driver_id));

CREATE TABLE risk_flags (
  id uuid PRIMARY KEY, subject_type text NOT NULL, subject_id text NOT NULL,   -- DRIVER | RIDER | DEVICE | PAYMENT_FINGERPRINT
  flag text NOT NULL, severity smallint NOT NULL, source text NOT NULL, case_id uuid,
  action text, expires_at timestamptz, cleared_by text, created_at timestamptz NOT NULL
);
CREATE INDEX risk_flags_subject ON risk_flags (subject_type, subject_id) WHERE cleared_by IS NULL;

CREATE TABLE share_links (token_hash bytea PRIMARY KEY, trip_id uuid NOT NULL, owner_user_id uuid NOT NULL,
  expires_at timestamptz, revoked_at timestamptz, created_at timestamptz NOT NULL);
  -- source of truth; `share:` in valkey-edge is a cache. expires_at is set to trip end + SAF-P-02 when the trip ends

CREATE TABLE ride_checks (id uuid PRIMARY KEY, trip_id uuid NOT NULL, kind text NOT NULL,  -- LONG_STOP | ROUTE_DEVIATION
  detected_at timestamptz NOT NULL, rider_answer text, driver_answer text, escalated_case_id uuid);

CREATE TABLE data_requests (id uuid PRIMARY KEY, authority text NOT NULL, reference text NOT NULL, scope jsonb NOT NULL,
  approved_by text NOT NULL, disclosed_at timestamptz, created_at timestamptz NOT NULL);
-- plus outbox, processed_events
```

`valkey-edge`: `share:{token_hash}` → `trip_id`, owner, expiry (read-through cache of `share_links`);
`blk:{rider_id}` → set of blocked driver IDs (read-through cache for `GetBlocks`; deleted when a block is added);
`cellspd:{h3_res9}` → recent average speed of all drivers in the cell (§5.3, TTL 2 min).

## 4. Events

| Produces (outbox) | Topic | Consumers |
|---|---|---|
| `SosRaised`, `CaseOpened`, `CaseResolved`, `RideCheckEscalated` | `safety.case.lifecycle.v1` | notification (SOS contacts), lake |
| `RiskFlagged{subject, flag, action}` with `action ∈ SUSPEND_DRIVER, LOCK_RIDER, HOLD_PAYOUT, BLOCK_PROMO, NONE` | `safety.case.lifecycle.v1` | driver-supply (suspend), payments (payout hold), pricing (promo block), lake |
| `RideCheckPrompted` to both parties (typed envelope, §13.6) | `device.outbound.v1` | push-router |
| `RideTripStarted{driver_id, trip_id, rider_id, polyline}`, `RideTripEnded{driver_id, trip_id}` | `safety.ridecheck.trips.v1` (internal, key `driver_id`, same partition count as the ping topic) | `ts-ridecheck` only (§5.3) |

| Consumes | Group | Use |
|---|---|---|
| `location.driver.ping.v1` | `ts-integrity` | Mock-location flag, impossible speed or teleport (SAF-BR-01/02) |
| `trip.trip.lifecycle.v1` `TripStarted`, `TripCompleted`, `TripCancelled` | `ts-trip-router` | Fetch the planned polyline (`trip.GetTrip`), re-key by driver to `safety.ridecheck.trips.v1` |
| `location.driver.ping.v1` + `safety.ridecheck.trips.v1` (co-partitioned) | `ts-ridecheck` | Ride check (§5.3); cell speeds |
| `trip.trip.lifecycle.v1` `TripRated` (1 star) | `ts-blocks` | Mutual block (DSP-BR-06) |
| `trip.trip.lifecycle.v1` `TripCompleted` with flags (`LOW_MATCH_CONFIDENCE`, `UNPLANNED_TOLL`) | `ts-trip` | Detour and end-far-from-destination patterns (SAF-BR-07) |
| `supply.driver.status.v1` `DriverQualityFlagged`, `DriverSuspended{reason=SELFIE_MISMATCH}` | `ts-supply` | `QUALITY_REVIEW` case; `FRAUD` case for a selfie mismatch (SAF-BR-04) |
| `payment.charge.lifecycle.v1` `Refunded`, `ChargebackOpened` | `ts-pay` | Refund and chargeback abuse signals |
| `identity.account.lifecycle.v1` `AccountCreated` (device, phone prefix) | `ts-identity` | Accounts per device and per number range (SAF-BR-05) |
| `safety.sos.fallback.v1` | `ts-sos-import` | On recovery, turn fallback SOS records into cases (deduplicated on the trip) |

Rider locks are applied by calling `identity.RevokeSessions(user, reason=SUSPENDED, lock=true)` directly
(trust-safety is an allowed caller, identity TSD §10); everything else is applied by the owning service from
`RiskFlagged`. That keeps a single direction: trust-safety never calls driver-supply or payments synchronously,
while driver-supply and payments may call `CheckRisk` (no sync cycle, context map rule 1).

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
  K->>NOT: SMS share link to emergency contacts
  TS->>OPS: page on-call queue, ack SLA SAF-P-05
  OPS->>TS: AckCase, live view - trip and location.GetPosition every 3 s
  OPS->>NOT: StartCall dial-out to the user, or call 999 for them
```
- The app retries `RaiseSos` until acknowledged (idempotent on trip: `one_open_sos_per_trip`); if the network is down,
  an SMS fallback to a safety short code is shown.
- Ack not within `SAF-P-05` → escalate to the safety lead and the incident pager; the case view shows a running timer.
- **SAF-BR-10:** an SOS raised by the rider counts as an allegation against the driver until the agent classifies it,
  so the driver gets `RiskFlagged{SUSPEND_DRIVER, reason=SOS_PENDING_REVIEW}` at once: no new trips. If the agent finds
  no allegation (for example a road accident or a medical emergency), they clear the flag and the driver is reactivated
  automatically. The active trip is never cut off automatically — the agent decides. An SOS raised by the driver does
  not flag the driver.
- Paging uses the on-call tool's API from trust-safety; the BFF fallback topic is paged by notification
  (`ntf-sos-fallback`), so paging still works when trust-safety is down.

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
  of drivers, and adding sums and counts merges them into an average for the whole cell. maps' live traffic (traffic-builder stage 2) can replace this later.
- **Route deviation:** distance from the polyline > `SAF-P-04` for 2 consecutive minutes.
- **Long stop:** speed < 3 km/h for > `SAF-P-03`, unless the cell is jammed (`cellspd` below 10 km/h).
- On detection: `ride_checks` row, `RideCheckPrompted` to both apps ("Are you OK?"); no answer within 60 s, or
  `NEED_HELP` → P1 or P2 case (P1 if `NEED_HELP`, or silence at night). On a daytime long stop an `OK` from either
  person is an answer; at night and off the road only the rider's is (SAF-BR-18). `NEED_HELP` counts at any time
  (SAF-BR-19).
- Per trip at most one prompt per kind per 10 min to avoid alarm fatigue.

### 5.4 Fraud and integrity signals (SAF-BR-01..07)

| Rule | Detection | Where | Action |
|---|---|---|---|
| SAF-BR-01 | `is_mock` pings, failed attestation, rooted device | `ts-integrity` stream + `CheckRisk(GO_ONLINE)` | `DENY` going online; case |
| SAF-BR-02 | Speed > 200 km/h between points, jumps inconsistent with time | `ts-integrity` | Trip flagged; case. The fare already falls back to the upfront fare through the map-match confidence check (PRC-BR-04, `PRC-P-17`), which does not wait for this signal |
| SAF-BR-03 | Shared device or payment fingerprint between rider and driver; repeated pairs with short trips | Nightly lake job (Athena) | `HOLD_PAYOUT` for the driver (payments holds the payout), promo clawback request, case |
| SAF-BR-04 | Selfie mismatch | driver-supply suspends directly and emits `DriverSuspended{SELFIE_MISMATCH}` | `FRAUD` case only (no second `SUSPEND_DRIVER`) |
| SAF-BR-05 | Many accounts per device, payment method or number range | `ts-identity` counters at sign-up + nightly job | `BLOCK_PROMO` before the first trip, rider restriction |
| SAF-BR-06 | Card testing: many card-add attempts per device or user | `CheckRisk(ADD_CARD)` — each call is counted, so attempts are the signal | `STEP_UP` (3-D Secure) above a low count, `DENY` and device block above a high one |
| SAF-BR-07 | Repeated detours or trips ended far from destination | `ts-trip` counts per driver over 30 days | `QUALITY_REVIEW` case; the rider's fare is corrected through a refund with the driver liable (PRC-BR-09, PAY-BR-15) |

- **Extra rule from the threat model (TM-10, not an FSD rule):** a rider who books and cancels after assignment
  with the same driver 3 times in 7 days gets a `FRAUD` case (possible attempt to locate the driver) and the pair is
  blocked (source `SAFETY`).
- `CheckRisk` reads only local tables (`risk_flags`, counters) so it stays fast and has no downstream calls.
- Every action is reversible: clearing a flag emits `RiskFlagged{action=NONE, cleared=true}` and owners undo holds or
  suspensions per their own rules (SAF §2 last line).

### 5.5 Blocks
1-star `TripRated` → `blocks` row both ways (source `LOW_RATING`); rider-initiated block from trip history; safety
blocks after cases. Adding a block deletes `blk:{rider_id}`. `GetBlocks(rider)` returns the rider's set; dispatch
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
  `ts-evidence` copies the trip (`trip.GetTrip`), its trace (`location.GetTrace`), chat (`notification.ListChat`) and
  call metadata (`notification.ListCalls`) into `case_evidence`, each object hashed. For a trip still running,
  `TripCompleted`/`TripCancelled` for a trip with an open case adds a second task, which waits for the trace's final
  point. A failed copy is retried with backoff until it succeeds (a task table rather than a consumer of
  `CaseOpened`, which would give up to its DLQ after a few attempts); a task older than an hour counts in
  `rh_safety_evidence_missing` and alerts. Reports and photos are evidence from the start.
- **Purge:** `ResolveCase` sets `purge_after = resolved_at + SAF-P-07`; reopening clears it. The leader-elected job
  `ts-retention` (nightly) takes cases with `purge_after < now`, no active legal hold and `purged_at IS NULL`, deletes
  their evidence objects and `case_evidence` rows, their `case_events` timeline and `ride_checks` rows, nulls
  `trip_id`, `subject_rider_id`, `subject_driver_id` and `assignee`, and sets `purged_at`. The purge is the only
  delete path on these tables and runs under its own role. `data_requests` are kept: they are the disclosure log.
- **Legal holds:** a hold made by a safety lead stops the purge however old the case is. Holds past `review_by` are
  listed by `ListLegalHolds(review_due)` and counted in `rh_safety_legal_holds_review_due`; a review renews
  `review_by` or lifts the hold. Lifting the last hold on a resolved case past its `purge_after` lets the next run
  purge it.

## 6. Failure modes

| Failure | Behaviour |
|---|---|
| trust-safety down during an SOS | The app has already shown Call 999; BFF retries; if still failing, the BFF writes the SOS to `safety.sos.fallback.v1`; notification (`ntf-sos-fallback`) pages on-call and texts the emergency contacts; `ts-sos-import` creates the case on recovery |
| trust-safety slow or down during matching | dispatch uses its fallback copy of the block list (§5.5) |
| Kafka lag on pings | Ride checks delayed; alert if lag > 30 s (ride check is a safety feature, not best effort) |
| `CheckRisk` unavailable | Callers' documented fallback (driver-supply §6: fail open only without open flags) |
| Nightly fraud job fails | Retried; no real-time impact; alert |

## 7. SLOs, capacity and scaling
- `RaiseSos` p99 < 300 ms, availability 99.95% (booking-path class); `CheckRisk` p99 < 30 ms.
- Ping consumers read 17.5k pings/s at peak, but keep state only for drivers on a trip (~20–25k); 6–12 pods.
- Cases: hundreds per day at launch; the queue lives in Postgres.

## 8. Configuration (parameters owned)
`SAF-P-01..08` via `internal/params` (SAF-P-01 is read by trip for PIN defaults; SAF-P-06 targets per priority;
SAF-P-07 retention, at least 1 year; SAF-P-08 hold review). Fraud thresholds and the risk rule set
are versioned config owned by the Trust & Safety team, four-eyes for rules that suspend automatically.

## 9. Observability
`rh_safety_sos_total`, `rh_safety_sos_ack_seconds` (SLO), `rh_safety_ridecheck_prompts_total{kind}`,
`rh_safety_ridecheck_escalations_total`, `rh_safety_cases_open{priority}`, `rh_safety_sla_breaches_total{priority}`,
`rh_safety_checkrisk_decisions_total{context,decision}`, `rh_safety_flags_active{flag}`.
Alerts: any SOS not acked within `SAF-P-05` (page); ride-check consumer lag > 30 s; auto-suspension rate spike
(possible bad rule).

## 10. Security and privacy
- Case data is P1/P0 (locations, allegations); access by safety and fraud roles only, every read audited. Partner
  agents see a case's personal details only while it is assigned to them (§5.6).
- Evidence is deleted `SAF-P-07` after resolution unless held (§5.7); the purge job's runs and counts are audited.
- Police requests follow SAF-BR-11: legal approval recorded before disclosure; exports watermarked.
- Ride-check and integrity state is held in memory and in `ride_checks`; raw pings are not copied into this service.

## 11. Testing
- SOS game day: end-to-end from app tap to agent ack, including the fallback topic with trust-safety stopped.
- Ride-check replay on recorded traces (jams, toll queues, petrol stops) to tune false positives.
- Rule tests per SAF-BR row with synthetic event streams; reversibility test for every action.
- Co-partitioning test: change the consumer count mid-trip; every driver on a trip keeps exactly one ride-check owner.
- Block test: 1-star rating, then an immediate rebooking at the same spot never offers the blocked driver.

## 12. Open questions
1. ~~24/7 safety staffing~~ — decided 2026-12-16: hybrid (SAF-BR-12, §5.6).
2. ~~Retention of case data and chat~~ — decided 2026-12-16: 2 years after resolution with legal hold (SAF-BR-13,
   §5.7); counsel to confirm [REG-03].
3. Whether ride check should use maps' matched route instead of the planned polyline (fewer false deviations on
   reasonable alternative roads).

## 13. Build readiness (checked against the conventions, 2026-12-15)

T1 and T2 are built (§13.3, §13.5); the list below was the readiness check before it. Before code, in the docs-first order:
1. **FSD decisions:** SAF open questions 1 (staffing) and 2 (retention) are decided (2026-12-16: SAF-BR-12, SAF-BR-13,
   `SAF-P-06..08`); §5.6 and §5.7 carry them. The staff role `safety_lead` is new: identity's staff sign-in and the
   ops-bff role claim need it, and `internal/rpcpolicy` a `SafetyLead` role.
2. **Contracts to write:** `rh.safety.v1` (service and events) does not exist yet. `safety.case.lifecycle.v1`,
   `safety.ridecheck.trips.v1` and `safety.sos.fallback.v1` need protos, entries in `internal/rpcpolicy.EventProducers`
   (trust-safety; the BFFs for the fallback topic), and trust-safety added as a producer of `device.outbound.v1`.
3. **Caller allowlists:** every RPC in §2 gets its callers in `internal/rpcpolicy` (the mesh policy is generated from
   it); trust-safety becomes an allowed caller of `trip.GetTrip`, `location.GetPosition`, `location.GetTrace` (evidence),
   `notification.ListChat` and `ListCalls` (evidence; notification is not built) and `identity.RevokeSessions` (the
   last is not built in identity yet).
4. **Parameters:** `SAF-P-01..08` as a `trust-safety` set with `internal/params` (its `param_sets` migration makes
   eight owners; `TestSchemaIsEveryServicesMigration` counts them). The risk rule set is a second, four-eyes set.
5. **Dependencies not built elsewhere:** payments' `Refunded` and `ChargebackOpened` (consumed by `ts-pay`), the
   driver-supply risk consumer that applies `RiskFlagged` (its table `risk_flags_local` exists), dispatch's call to
   `GetBlocks`, and notification for SOS contacts. Today driver-supply calls a stand-in `CheckRisk` that allows
   everyone.

### 13.1 Build slices (approved 2026-12-16)
Backend only: the apps' safety screens follow their Figma flows. Each slice is tested (unit, Postgres and Kafka
integration, an e2e step) and committed before the next.

| Slice | Builds | Waits on, stays out |
|---|---|---|
| **T1 Cases and SOS** | `services/trust-safety` and `rh.safety.v1`; the `trust-safety` parameter set (`SAF-P-01..08`); cases with SLA timers from `SAF-P-05/06`, the case queue and actions for `safety_agent` and the new `safety_lead` (§5.6, lead-only actions); `RaiseSos` with its P1 case, share link and `RiskFlagged{SUSPEND_DRIVER}` for a rider's SOS (§5.1, SAF-BR-10); share links (§5.2); paging through a stand-in pager port (log and metric locally); the BFF fallback topic and `ts-sos-import`; driver-supply applying `RiskFlagged` (suspend, reactivate on clear) into `risk_flags_local`, and a real `CheckRisk` from open flags in place of the allow-everyone stand-in; routes in rider-bff, driver-bff (SOS, share link) and ops-bff (queue, case, actions) | SMS to emergency contacts and dial-out (notification is not built): the app's Call 999 stays the user's first step |
| **T2 Evidence and retention** | `case_evidence` capture of the trip and trace (`location.GetTrace`) at case open and trip end; `ts-retention` purge; legal holds and their review (§5.7) | Chat and call evidence until notification has `ListChat`/`ListCalls` |
| **T3 Ride check** | `ts-trip-router`, `ts-ridecheck` (co-partitioned), cell speeds, `RideCheckPrompted` through push-router, `RespondRideCheck`, escalation to P1/P2 (§5.3) | Built (§13.7) |
| **T4 Reports and blocks** | `ReportIssue`, `ReportLostItem`, `BlockDriver`/`GetBlocks` with the `blk:` cache, dispatch calling `GetBlocks` with its fallback copy (§5.5), rider block from trip history; `RecordDataRequest` | Built (§13.9). The 1-star block (DSP-BR-06) until trip ratings exist; lost-item masked calls (notification) |
| **T5a Integrity on existing inputs** (split 2026-12-17) | `ts-integrity` (mock location, impossible speed), the SAF-BR-07 trip count, the TM-10 cancel pattern, the four-eyes risk rule set (§13.10) | Built (§13.11). Selfie mismatch (driver-supply has no face match yet); device flags; rooted or failed-attestation devices |
| **T5b Cross-service fraud** (was the rest of T5) | `CheckRisk` rules for `ADD_CARD` and `REFUND` (payments), `ts-identity` sign-up counters (identity's `AccountCreated` with the device and number range), `BLOCK_PROMO` applied by pricing (§13.12) | Built (§13.13). `HOLD_PAYOUT` is applied by payments since E3b (consumer `pay-risk`, payments TSD §5.14); `ts-pay` waits for chargebacks (E4); the nightly lake jobs (SAF-BR-03 pairs, SAF-BR-05 nightly part): no lake locally |

### 13.2 T1 contract decisions (2026-12-16)
- **Service:** `services/trust-safety`, gRPC `:9930`, admin `:9931`, schema `trust_safety` in the `platform`
  database; mesh identity `trust-safety`.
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
  key `case_id` (a flag and its clearing share the key). T1 raises `SUSPEND_DRIVER` only: from a rider's SOS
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
- **Parameters:** the `trust-safety` set holds `SAF-P-01..10` (not four-eyes; the risk rule set, §13.10, is).

### 13.4 T2 contract decisions (2026-12-16)
- **Evidence tasks:** `evidence_tasks(case_id, phase, final_seq, due_at, attempts, created_at)`, primary key
  `(case_id, phase)`; phase `OPEN` (written with the case) or `TRIP_END` (written by `ts-share` for each open case on
  the trip, with `TripCompleted.final_seq`). `ts-evidence` (every 10 s, one pod) takes due tasks with `SKIP LOCKED`,
  captures, and deletes the task; a failure sets `due_at` with doubling backoff up to 10 min. A trip that trip does
  not know ends the task with a timeline entry `EVIDENCE_UNAVAILABLE`.
- **Sources in T2:** `TRIP` (the `rh.trip.v1.Trip` as JSON) and `TRACE` (the `GetTraceResponse` as JSON; for
  `TRIP_END` it waits up to 5 s for `final_seq`). `CHAT` and `CALLS` wait for notification. trust-safety becomes an
  allowed caller of `location.GetTrace`.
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
- **Not in T2:** `RecordDataRequest` (SAF-BR-11 disclosure log) moves to T4 with reports; reopening a case (which
  would clear `purge_after`) has no RPC yet.

### 13.6 T3 contract decisions (2026-12-17)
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
  mock-location pings are left to integrity (T5).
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
- **Parameters:** `SAF-P-03` and `SAF-P-04` as built in T1, now bounded (1–15 min; 200 m–10 km); the 60 s answer
  window and the 10 min repeat limit are fixed by SAF-FR-05 and §5.3.
- **Open question 3** (maps' matched route instead of the planned polyline) stays open: T3 uses the planned route.
  trip does not yet replace the quote on a destination change (TRP-FR-06 not built), so until it does the route is
  the original quote's.

### 13.8 T4 contract decisions (2026-12-17)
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
- **Parameters:** `SAF-P-09` `ReportWindow` (30 days, 1–365 days) and `SAF-P-10` `LostNotReturned` (3) within
  `LostWindow` (90 days) join the `trust-safety` set.

### 13.10 T5a contract decisions (2026-12-17)
T5 is split (owner, 2026-12-17): **T5a** uses inputs trust-safety already receives; **T5b** needs other services to
change (identity sign-up counters, payments `ADD_CARD`/`REFUND` checks and `HOLD_PAYOUT`, pricing applying
`BLOCK_PROMO`). Chargebacks wait for payments phase 2.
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
- **Not in T5a:** device flags (a second account on the same phone), rooted or failed-attestation devices (identity's
  attestation result does not reach trust-safety), selfie mismatch (no face match in driver-supply).

### 13.12 T5b contract decisions (2026-12-17)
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
- **Not in T5b:** SAF-BR-03 (the lake; `HOLD_PAYOUT` itself is applied by payments since its E3b); SAF-BR-05's nightly part and the
  payment-method count (the lake); `LOCK_RIDER`.

### 13.3 Implementation status (T1, 2026-12-16)
Built in `services/trust-safety` (gRPC `:9930`, admin `:9931`; `trust-safety serve` or `migrate`) as §13.2 says, with
`make run-trust-safety` / `migrate-trust-safety` and its settings in `deploy/local/.env.example`:
- **Store:** migrations `0001_init` (cases with `escalated_at` and `params_version`, `case_events`, `risk_flags`,
  `share_links` with one live link per trip and owner, outbox, `processed_events`) and `0002_param_sets`. One open SOS
  case per trip (a partial unique index); a second SOS returns it.
- **Jobs and consumers:** `ts-sla` (leader-only, `TRUST_SAFETY_SLA_EVERY`, 10 s) escalates acknowledgement breaches
  once; `ts-share` sets link expiry on `TripCompleted`/`TripCancelled`; `ts-sos-import` raises an SOS from
  `safety.sos.fallback.v1` and drops records it can never raise (unknown trip, bad IDs).
- **Paging:** the `Pager` port's local adapter logs the case ID and priority and counts `rh_safety_pages_total{target}`;
  every P1 pages the on-call queue and the lead. Metrics `rh_safety_sos_total{role}`, `rh_safety_sos_ack_seconds`,
  `rh_safety_sla_breaches_total`.
- **driver-supply:** the `sup-safety` consumer applies `RiskFlagged` (migration `0005_risk_flag_actions` links the
  flag to its suspension): it suspends with the case reference, ignores redeliveries, and reactivates exactly that
  suspension when the flag is cleared, leaving any other suspension in place. `GoOnline` calls the real `CheckRisk`
  (`SUPPLY_TRUST_SAFETY_ADDR`); only `DENY` refuses.
- **BFFs:** rider-bff `POST /v1/trips/{id}/sos`, `POST`/`DELETE /v1/trips/{id}/share-link`, public
  `GET /v1/s/{token}`; driver-bff `POST /v1/trips/{id}/sos`. SOS and share-link routes are safety routes (no version
  gate, rate limit or idempotency key). `internal/bffkit/sos` retries `RaiseSos` three times within the route's 8 s and
  then writes `SosFallback` and answers `202 {queued: true}`; a refusal (not found, invalid) is returned as is.
  ops-bff `GET /v1/safety/cases`, `GET /v1/safety/cases/{id}`, `POST .../assign`, `/ack`, `/notes`, `/resolve`,
  `/actions` for `safety_agent` and `safety_lead`, `POST /v1/safety/flags/{id}/clear` for `safety_lead`; every write
  is audited, with note text kept in the case timeline, not in the audit record. `trust-safety` is in the parameter
  endpoints. `tools/devidp` has a `safetylead` user.
- **Tests:** Postgres and Kafka integration tests (SOS through resolution, SOS without a driver flag, share links,
  escalation, fallback import; driver-supply `TestRiskFlaggedSuspends`), domain and `bffkit/sos` unit tests, and two
  e2e steps: the rider shares the trip on a public page; an SOS holds the driver until the safety lead clears it (agent
  acknowledges, cannot resolve the P1 or clear the flag; the lead clears and resolves; the driver is active again).

Not built in T1 (later slices, §13.1): evidence capture and retention (T2), ride check (T3), reports and blocks (T4),
fraud rules (T5), SMS to emergency contacts and identity session revocation.

### 13.5 Implementation status (T2, 2026-12-17)
Built as §13.4 says:
- **Store:** migration `0003_evidence_retention` (`purge_after`/`purged_at` on cases, `evidence_tasks`,
  `case_evidence` unique per case, phase and source, `evidence_objects` as the local object store, `legal_holds`).
- **Jobs:** `ts-evidence` (`TRUST_SAFETY_EVIDENCE_EVERY`, 10 s) captures the trip and trace per task with backoff from
  10 s doubling to 10 min; `ts-share` adds the `TRIP_END` task with the trace's final seq; `ts-retention`
  (`TRUST_SAFETY_RETENTION_EVERY`, 24 h) purges on the locked case row, so a hold placed meanwhile wins; `ts-sla` sets
  the two gauges. Counter `rh_safety_cases_purged_total`.
- **Adapters:** `internal/evidencesrc` (trip `GetTrip` and location `GetTrace` as JSON; `TRUST_SAFETY_LOCATION_ADDR`),
  `internal/objects` (the `evidence_objects` table; S3 with KMS is the AWS adapter, not built).
- **ops-bff:** `GET /v1/safety/cases/{id}/evidence` (agent or lead, audited as `safety.evidence.read`),
  `POST /v1/safety/cases/{id}/holds`, `GET /v1/safety/holds`, `POST /v1/safety/holds/{id}/renew` and `/lift` (lead);
  safety cases show `purge_after_ms`, `purged_at_ms` and `legal_hold`.
- **Tests:** `TestEvidenceCapture` (retry with backoff, trip-end capture, unknown trip, the read in the timeline) and
  `TestRetentionAndLegalHolds` (purge date at resolution, hold placement lead-only, no purge under a hold, review,
  lift, purge keeps statistics and drops personal fields and objects, no hold on a purged case); e2e step "the case
  keeps its evidence and a legal hold stops its purge".

Not built in T2: chat and call evidence (notification), the S3 adapter and the purge's own database role (AWS),
`RecordDataRequest` (T4), reopening a case.

### 13.7 Implementation status (T3, 2026-12-17)
Built as §13.6 says:
- **Contracts:** `RespondRideCheck`; events `RideCheckPrompted`, `RideCheckEscalated`, `RideTripStarted`,
  `RideTripEnded`; trip's `GetTripRequest.include_route` and `Trip.planned_polyline`; trust-safety may produce to
  `device.outbound.v1` and `safety.ridecheck.trips.v1`. `safety.ridecheck.trips.v1` has 12 partitions locally, like the
  ping topic, and every trust-safety consumer now has its DLQ topic.
- **Store:** migration `0004_ride_check` (`ride_trips`, `ride_checks`); the retention purge also deletes a purged
  case's ride checks.
- **Consumers and jobs:** `ts-trip-router`; `ts-ridecheck` on both topics with `kafkax.ConsumerOptions.CoPartitioned`
  (range balancer) and `OnAssigned` (loads `ride_trips` for the owned partitions, `kafkax.PartitionFor`); the service
  refuses to start when the two topics' partition counts differ (`kafkax.PartitionCount`). Cell speeds are flushed every
  10 s by every instance; `ts-ridecheck-sweep` (`TRUST_SAFETY_RIDECHECK_SWEEP_EVERY`, 5 s) is leader-only. Counters
  `rh_safety_ridecheck_prompts_total`, `rh_safety_ridecheck_escalations_total`.
- **BFFs:** `POST /v1/ride-checks/{checkId}/answer` on rider-bff and driver-bff, safety routes like SOS.
- **Tests:** monitor unit tests (long stop, snooze, retry, speed from positions, deviation); `TestJammed` (Valkey);
  `TestNight`; `TestRideTrips`, `TestRideCheckAnswers`, `TestRideCheckSilence` (Postgres); `TestPartitionForMatchesTheProducer`;
  trip `TestPlannedRoute`; e2e step "a long stop asks both parties and NEED_HELP reaches the safety team" inside the
  first ride (SAF-P-03 lowered to 1 min through the ops parameter API, then set back).

Not built in T3: the apps' "Are you OK?" screens (they wait for their Figma flow); SMS to emergency contacts on a ride
check (notification); maps' live traffic in place of cell speeds (traffic-builder stage 2).

### 13.9 Implementation status (T4, 2026-12-17)
Built as §13.8 says:
- **Contracts:** `ReportIssue`, `ReportLostItem`, `BlockDriver`, `GetBlocks`, `RecordDataRequest`, `MarkDisclosed`,
  `ListDataRequests`; `TakeAction` accepts `BLOCK_PAIR`. Parameters `ReportWindow` (`SAF-P-09`), `LostNotReturned`
  and `LostWindow` (`SAF-P-10`).
- **Store:** migration `0005_reports_blocks` (`reports`, `blocks`, `data_requests`; one open lost item per trip, one
  open quality review per driver). `InsertCase` now returns the open case for any kind that may be open once. The
  purge also deletes a purged case's reports; the disclosure log and blocks are kept.
- **Cache:** `internal/blockcache`, `blk:{rider_id}` in Valkey with a sentinel member, 10 min expiry, dropped after a
  block commits.
- **dispatch:** `Blocks` port (`internal/adapters/safetyclient`, `DISPATCH_SAFETY_ADDR`); `Rank` filters `BLOCKED`
  (kept in the decision log); answers kept per rider and used up to 1 h old when trust-safety does not answer in
  50 ms; `rh_dispatch_blocks_unavailable_total{used=copy|none}`.
- **BFFs:** rider-bff `POST /v1/trips/{id}/safety-report`, `/lost-item`, `/block-driver`; driver-bff
  `POST /v1/trips/{id}/safety-report`; ops-bff `GET`/`POST /v1/safety/data-requests` and
  `POST /v1/safety/data-requests/{id}/disclosed` (safety lead, audited), and `BLOCK_PAIR` as a case action.
- **Tests:** `TestReports`, `TestLostItems`, `TestBlocks`, `TestDataRequests` (Postgres), blockcache `TestCache`
  (Valkey), dispatch `TestBlockedFallsBackToItsCopy` and `TestRank` with a block; e2e step "reports, a lost item and a
  block reach the safety team and dispatch" (the blocked driver appears in the rider's next search as `BLOCKED`, read
  from `ExplainJob`).
- **Fixed on the way:** the public share page counted `IN_PROGRESS` as live, but trip's state is `ON_TRIP`, so the
  driver's position was hidden during the ride itself (T1).

Not built in T4: the 1-star mutual block (trip has no ratings yet); the masked call for lost items (notification);
an unblock (not in the FSD).

### 13.11 Implementation status (T5a, 2026-12-17)
Built as §13.10 says:
- **Rule set:** `trust-safety.risk_rules` (four-eyes) with `SAF-P-11..13`; every window is at most the signals'
  90-day retention.
- **Store:** migration `0006_integrity` (`cases.signal` with one open `FRAUD` case per driver, rider and signal;
  `trip_signals`; `pair_cancels`). `ts-retention` also deletes signals and cancels older than 90 days.
- **`ts-integrity`:** consumer group on `location.driver.ping.v1` (DLQ `location.driver.ping.v1.dlq.trust-safety-integrity`),
  `internal/integrity` keeps each driver's last point and speed hits; mock pings are reported at most once a minute.
  Mock location opens the case and the `MOCK_LOCATION` suspension flag; driver-supply suspends the driver and
  `CheckRisk(GO_ONLINE)` denies until a safety lead clears it. Metric `rh_safety_fraud_cases_total{signal}`.
- **SAF-BR-07:** a ride check's route-deviation prompt and a completion more than `FarEndM` from the dropoff (from
  `GetTrip`) count against the driver; the count opens the driver's `QUALITY_REVIEW`.
- **TM-10:** `ts-trip-router` records riders' cancels after assignment; the count opens the `FRAUD` case and blocks
  the pair (source `SAFETY`, the `blk:` cache dropped).
- **Tests:** `TestMockIsPaced`, `TestImpossibleSpeed`, `TestJumpWithinAccuracyIsNotSpeed` (unit);
  `TestMockLocation`, `TestImpossibleSpeed`, `TestFlaggedTrips`, `TestCancelToLocate` (Postgres); `TestRiskRules`;
  e2e step "mock location suspends the driver until the safety lead clears it". The e2e now reuses staff sessions
  across steps, since ops-bff limits sign-ins per address.

Not built in T5a: T5b (§13.1); device flags; selfie mismatch; rooted or failed-attestation devices.

### 13.13 Implementation status (T5b, 2026-12-17)
Built as §13.12 says:
- **Rule set:** `trust-safety.risk_rules` holds `SAF-P-11..16`.
- **`CheckRisk`:** `ADD_CARD` and `REFUND` for riders, counted in `risk_attempts` (migration `0007`, which also makes
  a rider-only or subject-less `FRAUD` case open once); card testing opens a P4 case at the first `DENY`.
- **`ts-identity`:** consumer group on `identity.account.lifecycle.v1` (DLQ
  `identity.account.lifecycle.v1.dlq.trust-safety-identity`), `signups`; over a limit, `BLOCK_PROMO` flag
  `MULTI_ACCOUNT` on the new rider under one P4 case per hashed device or range. A safety agent may clear a promo
  block; clearing a suspension stays lead-only.
- **Other services:** identity's `AccountCreated` fields; payments' risk checks, 3-D Secure step-up and the stand-in
  page's code step; rider-bff forwarding the device; pricing's promo blocks (each in its TSD).
- **Retention:** `risk_attempts` and `signups` purged after 90 days with the other signals.
- **Tests:** `TestCardTesting`, `TestRefundChecks`, `TestSignups` (trust-safety); `TestCardSetupRisk`, the risk cases
  of `TestFareReview` (payments); `TestPromoBlock` (pricing); e2e step "repeated card adds need 3-D Secure, then are
  refused".

Not built in T5b: SAF-BR-03 and chargebacks (the lake, payments E4); payments applies `HOLD_PAYOUT` since its E3b; SAF-BR-05's nightly part
and payment-method counts (the lake); `LOCK_RIDER`; an e2e step for promo blocks and refund step-up (integration
tests cover them).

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
  link; its script reads `GET /v1/s/{token}`. A strict `Content-Security-Policy` allows this server and our map server only. It pauses while
  nobody looks at it, and asks less often after failures.
- **In production** the edge must route `/s/*` to rider-bff, and must not log these addresses: they hold the link's
  secret. The map's bucket must allow reads from other origins (CORS, with `Range`), as `basemap/nginx.conf` does.
- **Tests:** trust-safety's database tests had a build tag that `make test-integration` does not set, so that command
  skipped them. The tag is gone.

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

Still missing, and not part of this: texts to emergency contacts and the text-message fallback without data (both need
notification), trip PIN, masked calls.

**Tests to add:** an SOS after sharing leaves the first link working; the driver's `OK` with a silent rider escalates at
night and off the road, and not on a daytime stop; a late `NEED_HELP` raises a P2 case; a report without words; the page
shows no destination.
