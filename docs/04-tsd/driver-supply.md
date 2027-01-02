# TSD — Driver Supply (`driver-supply`)

| | |
|---|---|
| Status | Built, runs locally; what is missing is in §12. The list of papers and the rules for a car depend on REG-02 and REG-06 |
| FSD | [Driver app and supply](../03-fsd/06-driver.md), [Payments](../03-fsd/04-payments.md) (debt), [Safety](../03-fsd/07-safety.md) (fraud actions), [Ops console](../03-fsd/08-ops-console.md) (review, actions) |
| ADRs | 0004, 0007, 0008, 0013 |
| Stores | Aurora `accounts`, schema `driver_supply`; photos in an object store (S3 `driver-documents` in AWS, files on disk locally); `valkey-geo` (driver state via `internal/driverstate`) |

## 1. Responsibilities
**Does:** driver profile; onboarding state machine; documents, automated checks and the review queue; vehicles and
which service types a driver holds; the online-eligibility decision; go online and offline; online sessions and hours; document
expiry; selfie liveness (periodic, random, new device); suspensions, reactivations, deactivations and appeals.
**Does not:** sign-in or tokens (identity), live position and operational state beyond online/offline (location),
offers (dispatch), money and debt policy (payments), fraud scoring and safety cases (trust-safety).

## 2. API (`rh.driversupply.v1.DriverSupplyService`, gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `GetDriver(driver_id)` / `GetDriverCard(driver_id)` | driver-bff, ops-bff / rider-bff | Card = what a rider may see: first name, plate, model, colour, picture of the car (SAF-FR-01; photo and rating of the driver are not built) |
| `GetOnlineStatus(driver_id)` | location reconciler, dispatch (the car), device-gateway `Sync` | `online`, `vehicle_id`, `tier_mask`, `cash_ok`, `pending_offline` |
| `GoOnline(request_id, driver_id, vehicle_id, device_id)` | driver-bff | Eligibility (§5.2) → `ONLINE`, `LIVENESS_REQUIRED`, or refused with reasons |
| `GoOffline(driver_id)` / `SetOffline(driver_id, reason)` | driver-bff / dispatch (DSP-BR-05), system | Pending if on a trip (§5.3) |
| `StartLiveness(driver_id, purpose)` / `CompleteLiveness(session_id)` | driver-bff | Purpose `PERIODIC`, `RANDOM`, `NEW_DEVICE`; vendor SDK session (§5.5) |
| `UpsertProfile`, `SubmitForReview` | driver-bff | DRV-FR-01. The city is a three-letter code; legal name and IC number can change only before review |
| `ListDocumentKinds()`, `CreateUploadUrl(driver_id, kind, page, vehicle_id?, size, sha256)`, `SubmitDocument(…, upload_ids)` | driver-bff | Photos of papers (§5.8): a signed PUT for 5 minutes, with type, size and checksum pinned |
| `CheckLegalName(driver_id, holder_name)` | payments | Payments slice E3a (PAY-BR-27): whether a bank's account-holder name is the driver's legal name (`domain.SameName`); answers `match` only, so the legal name never leaves driver-supply. `LEGAL_NAME_MISSING` before the profile has one |
| `AddVehicle`, `ListVehicles`, `SetPreferences(accept_cash)` | driver-bff | DRV-FR-04/05 |
| `GetTraining(lang)`, `CompleteTraining(version, answers)`, `GetTerms(lang)`, `AcceptTerms(version)` | driver-bff | DRV-FR-03, DRV-BR-16 (§5.10) |
| `GetServiceTypes(driver_id)` / `SetServiceTypeOff(driver_id, tier, off)` | driver-bff | Held or not per type, with the failing rule and the driver's value (SVC-FR-05); switching a type off where `SVC-P-10` allows it for that city and type, else `CANNOT_SWITCH_OFF` (SVC-FR-06) |
| `SearchVehicleModels(query, limit)`, `ListColours()` | driver-bff | Make and model pickers for `AddVehicle` (SVC-FR-04); every word of the query must start a word of make or model ("toyota v" finds Veloz and Vios) |
| `ListReviewQueue`, `ReviewDocument(doc_id, decision, reason_code)` | ops-bff | Onboarding reviewer role |
| `GetDocumentPhotos(doc_id)` | ops-bff | Onboarding reviewer; signed GETs for 5 minutes; every call audited |
| `RejectDriver(driver_id, reason, evidence category)` | ops-bff | Onboarding reviewer; DRV-BR-14 |
| `SuspendDriver`, `ReactivateDriver`, `DeactivateDriver` (reason, evidence category, case_id) | ops-bff | DRV-BR-08: reason and appeal path always recorded |
| `SubmitAppeal(driver_id, action_id, text)` / `ListAppeals`, `DecideAppeal(appeal_id, uphold, note)` | driver-bff / ops-bff | Within `DRV-P-09`; safety lead decides (§5.9) |

`ErrorInfo.reason` (for `GoOnline`): `NOT_ACTIVE`, `DOCUMENT_EXPIRED`, `VEHICLE_NOT_ELIGIBLE`, `ATTESTATION_FAILED`,
`ATTESTATION_STALE`, `DEBT_OVER_LIMIT`, `LIVENESS_REQUIRED`, `DAILY_HOURS_REACHED`, `RISK_DENIED`, `TRAINING_REQUIRED`. Each
reason has a driver-facing message and next step (DRV-BR-08 transparency). `GoOnline` reads `att`, `att_at` and `dev_ok`
from the driver's access token, which driver-bff forwards; `dev_ok=false` answers `LIVENESS_REQUIRED` with purpose
`NEW_DEVICE`. Driver-facing calls with a token must name the token's own driver (`DRIVER_NOT_FOUND` otherwise, conventions
§5.1), and so must a liveness session. Other reasons: `DOCUMENTS_INCOMPLETE`, `IC_ALREADY_REGISTERED`, `PLATE_TAKEN`,
`ALREADY_ONLINE` (open session on another vehicle), `ACTION_NOT_FOUND`, `LIVENESS_VENDOR_DOWN`, `PHOTOS_INCOMPLETE`,
`UPLOAD_NOT_FOUND` (never sent, too old, used, or not this driver's), `UPLOAD_MISMATCH`, `QUIZ_NOT_PASSED`,
`TRAINING_OUTDATED`, `TERMS_OUTDATED`, `APPEAL_EXISTS`, `APPEAL_CLOSED`, `APPEAL_NOT_FOUND`, `APPEAL_OWN_ACTION`,
`SAFETY_CASE_OPEN`, `UNKNOWN_REASON`.

## 3. Data model

The tables are in `services/driver-supply/migrations`.

| Table | Holds | Rules |
|---|---|---|
| `drivers` | Status, city, names, IC number, cash preference, active car, lesson and terms versions, last selfie | Id = identity's user. Names and IC sealed (P0), with a blind index: one account per person unless deactivated |
| `vehicles` | Plate, model from the catalog or as typed, colour, year, seats, state (`PENDING`, `ACTIVE`, `INACTIVE`), the types the car qualifies for | One active car per plate |
| `vehicle_models` | The catalog: make, model, body, seats, picture; 23 models | Changed by migration only (§12) |
| `documents`, `document_photos`, `document_reminders` | Papers with last day and state; their photos (an upload until it has a document); reminders sent | One reminder per paper and day count |
| `driver_service_types`, `service_type_runs` | Held or not per driver and type with the failing rules; the weekly runs | One run per due time |
| `driver_quality` | Average rating, rated trips, cancellation rate | Read by the rules, **written by nobody yet** (§12) |
| `online_sessions`, `online_hours_daily` | Sessions with car, device, mask, reason of the end; seconds per day | One open session per driver |
| `driver_actions`, `appeals` | Suspensions, deactivations, refusals and what resolved them, never changed; appeals (text sealed) | A driver is `ACTIVE` again when no suspension is open; one appeal per action |
| `liveness_checks` | Purpose, result, vendor reference | – |
| `driver_debt`, `risk_flags_local` | Copies of what payments and trust-safety last said | Used when the sync check fails (§6) |

### Valkey (`valkey-geo`, via `internal/driverstate`)
driver-supply writes `offline ↔ available` and the attributes `tier_mask`, `cash_ok` and `pending_offline` on `drv:{id}`
([who writes what](../02-hla/context-map.md)), only through the scripts `state_cas.lua` and `set_attrs.lua`.

## 4. Events

Written to `supply.driver.status.v1`, in the transaction of the change: `DriverApproved`, `DriverSuspended`,
`DriverReactivated`, `DriverDeactivated`, `DriverWentOnline`, `DriverWentOffline`, `DriverAttributesChanged` (type mask or
cash, while online), `ServiceTypesChanged`, `DocumentExpiring`, `DocumentExpired`. `ShiftEnded` goes to the driver's phone
when the server, not the driver, ended the session (DRV-BR-19); for a suspension it says only `ACCOUNT_STOPPED`.

Read, each in its own group:

| From | Group | Effect |
|---|---|---|
| identity: `AccountCreated` of a driver | `driver-supply-identity` | A `SIGNED_UP` profile |
| trip: a trip ended, or the driver was taken off it | `driver-supply-session` | Closes a session that waits to go offline |
| payments: `DriverDebtStatusChanged` | `driver-supply-debt` | `driver_debt`; cash trips stop or start at once; an online block stops the **next** go-online |
| trust-safety: `RiskFlagged` (also when a flag is cleared) | `sup-safety` | `risk_flags_local`; `SUSPEND_DRIVER` suspends with the case reference (SAF-BR-01, 10), clearing it lifts that suspension only |

Every topic with all its readers: [system map](../02-hla/system-map.md#2-events).

## 5. Key algorithms

### 5.1 Onboarding
```mermaid
flowchart LR
  U["profile, car, photos of papers"] --> S["SubmitForReview<br/>IN_REVIEW"]
  S --> M["review queue<br/>ReviewDocument"]
  M -->|a paper is sent back| R["reason to the driver<br/>DOCUMENTS_PENDING"]
  R --> U
  M -->|all approved| T["APPROVED<br/>lesson and terms"]
  M -->|RejectDriver| X["REJECTED"]
  T --> ACT["ACTIVE<br/>DriverApproved"]
```
- `Advance` runs after every change, in the same transaction. A car added before approval replaces the one before it
  (DRV-BR-18).
- A car is `ACTIVE` when all its papers are approved. Which types it may drive comes from §5.7.
- One person cannot hold two accounts (`drivers_ic`); a match with a `DEACTIVATED` driver goes to review.
- People check every paper: there is no OCR and no identity vendor yet. With them, onboarding becomes a Temporal workflow
  whose vendor calls are activities.

### 5.2 Eligibility (protects DRV-BR-01)
Pure function in `internal/domain/eligibility`:
`Eligible(driver, approved_docs, vehicle, debt, attestation, risk, hours_today, params) → (ok, reasons[])`.
The reasons come in the order of DRV-BR-17, longest first: `NOT_ACTIVE`, `RISK_DENIED`, `DOCUMENT_EXPIRED`,
`VEHICLE_NOT_ELIGIBLE`, `DAILY_HOURS_REACHED`, `DEBT_OVER_LIMIT`, `TRAINING_REQUIRED`, `ATTESTATION_FAILED`,
`ATTESTATION_STALE`. The first is `ErrorInfo.reason`.

| Check | Source |
|---|---|
| `status = ACTIVE`, training and current terms accepted | own tables |
| Every tracked document `APPROVED` and `expires_on > today (MYT)` — a document is invalid **on** its expiry date (DRV-BR-02) | own tables |
| Active vehicle `ACTIVE`, tier set not empty | own tables |
| Device attestation passed and fresh (< 24 h) | access-token claims `att` and `att_at`, forwarded by driver-bff (identity TSD §2); stale → `ATTESTATION_STALE`, the app refreshes its token with a new attestation and retries |
| `driver_debt.online_blocked = false` | local copy (PAY-BR-09) |
| `trust-safety.CheckRisk(driver, device, context=GO_ONLINE)` = allow | sync, 100 ms deadline (§6) |
| `hours_today < DRV-P-10` when set (off today) | `online_hours_daily` |
| Liveness not due (§5.5) | `last_liveness_at`, random draw |

### 5.3 Go online / go offline
```
GoOnline: eligibility → (liveness if due) → tx { SELECT drivers FOR UPDATE; re-check status = ACTIVE;
          insert online_sessions (unique open session; existing open → idempotent OK), outbox DriverWentOnline }
          → state_cas(offline → available, tier_mask, cash_ok)
          → re-read the session row; if it was closed meanwhile (forced offline raced us) → state_cas(available → offline)
GoOffline: tx { mark session } → state_cas(available → offline); if state ∈ {offered, en_route_pickup, arrived, on_trip}
          → set_attrs(pending_offline=1) and keep the session open; location (trip end) or dispatch (offer released)
          completes it, and sup-session closes the session when the trip ends.
```
- Suspensions and other forced-offline paths take the same `drivers` row lock, so a status change and a session
  start are serialised in Postgres; the post-CAS re-read closes the remaining gap between the commit and the Valkey write.
  For that to hold, a forced offline **closes the session in Postgres before** it sets `drv:{id}` offline: whichever
  Valkey write lands last, the driver ends offline (the integration test races the two with delays injected).
- Going online with a car makes it the driver's active car, so the choice is remembered on every phone, and service
  types and expiry follow the car in use.
- `cash_ok = accept_cash AND driver_debt.cash_allowed`; recomputed on either change and written with `set_attrs`.
- **Forced offline** (a paper ran out, suspended, too many missed offers, risk action): as `GoOffline` with a reason; an
  active trip always finishes (DRV-BR-02).
- **Retry while online.** `GoOnline` with an open session answers `ONLINE` again and writes the driver's cash right **as it
  is now**, not as it was when the session began. A session that waits to go offline still ends after the trip.
- **No-signal sweeper** (every minute): an open session whose driver is `available` with no ping for 5 min goes offline,
  reason `NO_SIGNAL`. The same pass closes sessions whose state is already `offline` (dispatch or the reconciler completed
  it), reason `PENDING_OFFLINE` or `RECONCILED`.
- A session's time is added to `online_hours_daily` when it closes. Taking a driver offline when `DRV-P-10` is reached is
  not built; the limit is off and would only refuse the next go-online (DRV-BR-09).

### 5.4 Document expiry (DRV-BR-02, DRV-FR-10)
A job every 5 minutes, so it catches up after a stop: papers with `expires_on` = today + 30/7/1 → `DocumentExpiring`, once
per paper and day count; `expires_on ≤ today` → document `EXPIRED`, driver `SUSPENDED` with reason `DOCUMENT_EXPIRED`,
forced offline (§5.3). A renewed document approved by review **reactivates automatically** when expiry was the only open
suspension reason (`driver_actions.resolves_action_id`, §3).
- **The paper that counts** (DRV-BR-15): per kind, an `APPROVED` paper that is valid today, else the newest one that is
  not `SUPERSEDED`. A renewal waiting for review, or sent back, does not stop the driver. A new upload supersedes an
  earlier one still waiting; approval supersedes the rest.
- **A car's paper** (DRV-BR-02): an `ACTIVE` car goes back to `PENDING` (a car that was replaced stays so). If it was the
  active car and the driver has another `ACTIVE` car, that one becomes the active car and the driver is only taken offline
  (reason `DOCUMENT_EXPIRED`). Without another car, the driver is suspended.

### 5.5 Selfie liveness (DRV-BR-03, DRV-BR-04)
- Due when `now − last_liveness_at > DRV-P-01`; random when
  `HMAC(secret, driver_id ‖ MYT date ‖ n) mod 100 < DRV-P-02`, where `n` is the number of sessions started today.
  The draw is fixed until a session actually starts, so retrying or cancelling cannot re-roll it, and the server
  secret keeps it unpredictable. Always for `NEW_DEVICE` (identity TSD §5.4).
- The app runs the vendor SDK; the result is fetched server-side from the vendor by `vendor_ref` (never trusted from
  the app). Face match against the approved MyKad. The vendor is a stand-in (`SUPPLY_DEV_LIVENESS` = `pass`, `mismatch`,
  `down`).
- Pass → `last_liveness_at`; for `NEW_DEVICE` → `identity.ConfirmDevice`. Mismatch → immediate suspension
  (SAF-BR-04, reason `SELFIE_MISMATCH`) with appeal. A case for the safety team is not opened yet (trust-safety TSD §5.4).
- **Vendor outage (DRV-BR-10):** random checks are skipped and logged; a due periodic
  check gets one grace of `DRV-P-11` if the last pass is within 2 × `DRV-P-01`, flagged for re-check; `NEW_DEVICE`
  checks have no fallback (the driver stays on `dev_ok=false`).

### 5.7 Service types (SVC-BR-02..06, ADR-0020)
Rules are the parameter set `driver-supply.service_rules` (ADR-0018, four-eyes): per city, per type, with city `*`
for a city that has no entry, holding `SVC-P-01..07` and `SVC-P-10` per type (as `NoSwitchOff`, the other way round, so a type
added without it gets the FSD's default "yes"), and the global
`SVC-P-08` (`Weekly`: day and time in MYT) and `SVC-P-09` (`NoticeDays`). `domain.ServiceRules.Validate` refuses
an unknown body, non-positive age or seats, `IncludeModelsOf` that does not name another type with a list, a city with
no types, and an invalid day or time. A proposal and its approval also go through `CheckTypes`, which refuses a type
the service type registry (pricing TSD, ADR-0020 r2) does not have active; a stored version is not checked, so it
always loads, and a type unknown to the registry is skipped. No
type ID appears in code: the defaults are data, and "every eligible driver holds Just Go" (SVC-BR-01) is the default
rules giving Just Go no model list and no driver rules, not a check on the ID `car`.
Type IDs and mask bits come from `internal/svctypes.Reader` (pricing TSD): `HeldMask` and `CarTiers` iterate the
registry's types, and a row or vehicle tier naming a type the registry no longer has is ignored.
- **Car rules** (`domain.CarFailures`): age (`VEHICLE_AGE`), seats (`SEATS`), excluded body (`BODY`), and model ID on
  the type's list plus the lists it includes (`MODEL`; an empty list means any model, including "not listed"). They run
  in `AddVehicle` and again for every vehicle in the weekly run; the result is `vehicles.tiers` with `rules_version`.
- **Driver rules** (`domain.DriverFailures`): `RATED_TRIPS` until the driver has `SVC-P-06` rated trips, then `RATING`, and
  `CANCEL_RATE`, read from `driver_quality`. **No type has such a rule today** (SVC S5): Plus had them, and since nobody can
  be rated no driver could hold it. They come back with ratings.
- **Assessment** (`domain.Assess`) writes one `driver_service_types` row per type for the driver's active vehicle
  (`NO_VEHICLE` when there is none). Outside the weekly run, driver-rule results are taken from the stored rows, so car
  facts apply at once and quality moves drivers only weekly (SVC-BR-05). It runs on `AddVehicle`, `GoOnline`,
  `GetServiceTypes` and `SetServiceTypeOff`. A change to any `held` value writes `ServiceTypesChanged`.
- **Weekly run** (`RunServiceTypes`): a leader-elected `pgdb.Periodic` job checks every 5 minutes whether the latest due
  time (`SVC-P-08`, default Friday 04:00 MYT, read from the active rules) has a `service_type_runs` row; if not, it inserts
  one and re-assesses every `ACTIVE` driver in pages of 500, one transaction per driver. A failing driver is logged and
  skipped.
- **Switching off** (`SetServiceTypeOff`): allowed unless the type's `NoSwitchOff` is set in the driver's city (unset
  for every type by default, decision S2); refused with `CANNOT_SWITCH_OFF` otherwise. `GetServiceTypes` returns
  `can_switch_off` per type from the same rule. When ops sets it to false, rows already switched off are switched back on at the
  next assessment, and the mask follows.
- **Mask**: `GoOnline` uses held types that are switched on and that the session's vehicle qualifies for
  (`domain.HeldMask`); none → `VEHICLE_NOT_ELIGIBLE`. When an assessment changes an online driver's mask, the session
  row and `drv:{id}` are updated and `DriverAttributesChanged` is published, as for cash.
- The notice of `SVC-P-09` before a rule change takes a type away is not built: the change counts at the next assessment.

### 5.6 Quality metrics (DRV-BR-05..07): not built
Acceptance rate (shown only, never used for dispatch or penalties), cancellation rate and rating need ratings first. The
design: small updates on each event into `driver_quality`, and an event when a threshold is crossed.

### 5.8 Photos of papers (DRV-BR-11)
```
app → CreateUploadUrl(kind, page, vehicle, size, sha256) → row in document_photos + signed PUT (5 min)
app → PUT the JPEG straight to the store, with the headers it was given
app → SubmitDocument(kind, vehicle, expires_on, upload_ids) → each upload is this driver's, for this kind and car,
      unused, at most DRV-P-12 old, and in the store with the size and checksum that were signed → document UPLOADED
```
- `ListDocumentKinds` tells the app what to ask for: per kind, whether it belongs to the car, whether it has a last
  day, and its pages (`FRONT`, `BACK`, `LEFT`, `RIGHT`, `INSIDE`). A new kind or page needs no new app.
- JPEG only, at most 4 MiB; the app makes the picture smaller first and removes the place it was taken (EXIF).
- The signature covers method, key, last moment, content type, length and SHA-256 (S3: `x-amz-checksum-sha256`), so a
  URL cannot be used for other content. URLs and keys are never logged.
- `GetDocumentPhotos` signs GETs for 5 minutes, for the reviewer's browser. ops-bff writes the audit record first and
  signs nothing without it (OPS-BR-04).
- Every hour, rows without a document older than `DRV-P-12` are deleted with their objects.
- Port `app.ObjectStore{SignPut, SignGet, Stat, Delete}`. In AWS: bucket `driver-documents`, SSE-KMS. Locally:
  `adapters/devstore`, a small HTTP server inside the service with the same contract; files are sealed on disk.

### 5.9 Appeals and refusals (DRV-BR-13, DRV-BR-14)
- `Driver.open_actions` holds the open suspensions and the deactivation or refusal in force, each with its reason
  (§3.1 of the FSD), evidence category, last day to appeal, and the appeal, if any.
- `SubmitAppeal`: the action is this driver's and open, `now < appeal_until` (`APPEAL_CLOSED`), and has no appeal yet
  (`APPEAL_EXISTS`). Text is optional, at most 1,000 characters, sealed (`appeal/{id}`), never logged.
- `DecideAppeal`: safety lead; not the person who took the action (`APPEAL_OWN_ACTION`). `REFUSED` leaves everything
  as it is. `UPHELD` appends a `REACTIVATE` that resolves the action:

| The action | Upheld |
|---|---|
| Suspension | `ACTIVE`, or still `SUSPENDED` by another open one |
| Suspension from a safety case (evidence `SAFETY_CASE`) | Refused with `SAFETY_CASE_OPEN`: trust-safety clears its flag, which reactivates the driver (§4) |
| Deactivation | `ACTIVE`, or `SUSPENDED` while a suspension is open; `IC_ALREADY_REGISTERED` if the person has a new account |
| Refusal | `DOCUMENTS_PENDING`, to send the papers again |

- Whatever resolves an action, its open appeal becomes `UPHELD` in the same transaction.
- `RejectDriver`: only from `IN_REVIEW`. With `VEHICLE_TOO_OLD` or `VEHICLE_NOT_ALLOWED`, `AddVehicle` is allowed: it
  resolves the refusal and the driver is `DOCUMENTS_PENDING` with the new car.
- Reasons are checked against the list (`UNKNOWN_REASON`). A reason from trust-safety that is not on it is stored as
  `OTHER`, because an agent may have typed it freely; the case keeps the words.

### 5.10 The lesson and the terms (DRV-BR-16)
- The texts are files in the service, `content/{training,terms}/{version}/{lang}.json`, built into the binary and
  reviewed like code. `lang` without a file answers in English and says so in `lang`.
- The current terms version is the parameter `TermsVersion`; a proposal naming a version without a file is refused.
  The current lesson is the newest version.
- A question carries its right answer and why, so the app can explain a wrong one at once. The backend still marks
  every answer: `CompleteTraining` needs each question of the version, all right, else `QUIZ_NOT_PASSED`. The version
  is stored with the driver. The old `quiz_passed` is ignored.
- **The first texts are drafts for testing.** Legal writes the terms before any real driver agrees to them.

## 6. Failure modes

| Failure | Behaviour |
|---|---|
| trust-safety `CheckRisk` unavailable | Fail **open** for drivers with no uncleared flag in `risk_flags_local` (driver or device) and a passing attestation; fail closed otherwise; logged |
| Liveness vendor down | §5.5 |
| `valkey-geo` CAS fails after the session row commits | Retry 3×; then the state reconciler (location TSD §5.5) sets `available` from `GetOnlineStatus` |
| Aurora `accounts` failover | `GoOnline` returns `UNAVAILABLE`; app retries with the same `request_id` |
| Object store down | `CreateUploadUrl` still signs; the app's PUT fails and it tries again; `SubmitDocument` answers `UNAVAILABLE` |
| pricing unreachable (service type registry) | `internal/svctypes.Reader` keeps the last registry, or the launch default at a cold start; assessments and `GoOnline` continue; a type added meanwhile is skipped until the next refresh |
| Expiry job missed | Runs when the service is back; eligibility (§5.2) also checks `expires_on` at every `GoOnline`, so an expired driver cannot go online meanwhile |

## 7. SLOs, capacity and scaling
- `GoOnline` p99 < 800 ms excluding liveness; `GetOnlineStatus`, `GetDriverCard` p99 < 20 ms (card cached 60 s in BFFs).
- Shift-change bursts ~50 `GoOnline`/s; sweeper 50k keys/min. 3 pods min, HPA to 10.

## 8. Configuration (parameters owned)
`DRV-P-01..12` via `internal/params` (set `driver-supply`); service-type rules `SVC-P-01..10` as set
`driver-supply.service_rules` (§5.7); the type registry is pricing's (`SVC-P-11`), read through `internal/svctypes`. Both
sets need two people. The kinds of papers are in the code until REG-02 is settled. A session and an action record the
version of the rules they were decided by.

## 9. Observability
No metrics of its own yet beyond those of the kit (calls, errors, events, jobs, database). Worth adding first: go-online
results by reason, drivers online, age of the review queue, no-signal offlines (a sign of trouble in the connection plane).

## 10. Security and privacy
- Documents and selfies are P0 biometric/identity data: S3 SSE-KMS with a dedicated key, no public access, presigned
  GET for reviewers only (5 min), every view audited. No selfie is kept: only the result.
- IC number and legal name are sealed (`internal/fieldcrypt`) and leave the service to nobody; payments only asks whether a
  name matches.
- Callers are checked by SPIFFE ID (`internal/rpcpolicy`), the ops calls also by staff role.

## 11. Testing
Built: the state machine and eligibility as property tests; `GoOnline` racing a suspension never leaves a suspended driver
`available`; a paper is refused on its last day and accepted the day before; retries never change the random selfie draw; a
signed upload cannot carry other content. To do with vendors: their sandbox suites and an outage drill.

## 12. Built and not built
Built: everything above. `driver-supply serve | migrate`, `make run-driver-supply`.

| Not built | Needs |
|---|---|
| Ratings, quality metrics, `GetQuality` and the warnings of DRV-BR-06, 07. **Then refactor Plus: `SVC-P-05` 4.85, `SVC-P-06` 50, `SVC-P-07` 5 %** in `services/driver-supply/internal/domain/servicetypes.go` and the stored rule set | The rating system (TRP-FR-09) |
| OCR, identity and liveness vendors, selfie storage; the onboarding workflow | A vendor; where the data may be kept [REG-03] |
| Ops adding a model, and a queue for "not listed" cars (SVC-FR-04) | The ops web app |
| Notice before a rule takes a type away (SVC-FR-09), reminders for papers | notification |
| Taking a driver offline at once when debt blocks them, or when the day's hours are used up | A decision (PAY-BR-09 says "cannot go online"); [REG-01] |
| A driver's photo on the card; changing a car's details; deleting an account | Product, Legal |
| Metrics of §9 | – |

## 13. Open questions
1. Fleet operators (one owner, many drivers) — affects `vehicles` ownership and payouts (FSD open question 3).
2. KYC and liveness vendor selection and biometric data residency [REG-03].
3. Whether regulators require the online-hours cap (`DRV-P-10`) or periodic re-verification of PSV status with the authority
   [REG-01, REG-02].
