# TSD — Driver Supply (`driver-supply`)

| | |
|---|---|
| Status | Draft — document list and eligibility rules depend on REG-02 and REG-06 |
| FSD | [Driver app and supply](../03-fsd/06-driver.md), [Payments](../03-fsd/04-payments.md) (debt), [Safety](../03-fsd/07-safety.md) (fraud actions), [Ops console](../03-fsd/08-ops-console.md) (review, actions) |
| ADRs | 0004, 0007, 0008, 0013 |
| Stores | Aurora `accounts`, schema `driver_supply`; S3 `driver-documents` (SSE-KMS); `valkey-geo` (driver state via `internal/driverstate`); Temporal namespace `onboarding` |

## 1. Responsibilities
**Does:** driver profile; onboarding state machine; documents, automated checks and the review queue; vehicles and
tier eligibility; the online-eligibility decision; go online and offline; online sessions and hours; document
expiry and reminders; selfie liveness (periodic, random, new device); suspensions, reactivations, deactivations
and appeals; driver quality metrics (acceptance, cancellation, rating).
**Does not:** sign-in or tokens (identity), live position and operational state beyond online/offline (location),
offers (dispatch), money and debt policy (payments), fraud scoring and safety cases (trust-safety).

## 2. API (`rh.driversupply.v1.DriverSupplyService`, gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `GetDriver(driver_id)` / `GetDriverCard(driver_id)` | BFFs, trip, ops-bff | Card = what a rider may see: first name, photo, rating, plate, model, colour (SAF-FR-01) |
| `GetOnlineStatus(driver_id)` | location reconciler | `online`, `vehicle_id`, `tier_mask`, `cash_ok`, `pending_offline` |
| `GoOnline(request_id, driver_id, vehicle_id, device_id)` | driver-bff | Eligibility (§5.2) → `ONLINE`, `LIVENESS_REQUIRED`, or refused with reasons |
| `GoOffline(driver_id)` / `SetOffline(driver_id, reason)` | driver-bff / dispatch (DSP-BR-05), system | Pending if on a trip (§5.3) |
| `StartLiveness(driver_id, purpose)` / `CompleteLiveness(session_id)` | driver-bff | Purpose `PERIODIC`, `RANDOM`, `NEW_DEVICE`; vendor SDK session (§5.5) |
| `UpsertProfile`, `SubmitForReview` | driver-bff | DRV-FR-01 |
| `ListDocumentKinds()`, `CreateUploadUrl(driver_id, kind, page, vehicle_id?, size, sha256)`, `SubmitDocument(…, upload_ids)` | driver-bff | Photos of papers (§5.8): a signed PUT for 5 minutes, with type, size and checksum pinned |
| `CheckLegalName(driver_id, holder_name)` | payments | Payments slice E3a (PAY-BR-27): whether a bank's account-holder name is the driver's legal name (`domain.SameName`); answers `match` only, so the legal name never leaves driver-supply. `LEGAL_NAME_MISSING` before the profile has one |
| `AddVehicle`, `ListVehicles`, `SetPreferences(accept_cash)` | driver-bff | DRV-FR-04/05 |
| `GetTraining(lang)`, `CompleteTraining(version, answers)`, `GetTerms(lang)`, `AcceptTerms(version)` | driver-bff | DRV-FR-03, DRV-BR-16 (§5.10) |
| `GetQuality(driver_id)` | driver-bff | Acceptance rate, cancellation rate, rating summary (DRV-FR-11) |
| `GetServiceTypes(driver_id)` / `SetServiceTypeOff(driver_id, tier, off)` | driver-bff | Held or not per type, with the failing rule and the driver's value (SVC-FR-05); switching a type off where `SVC-P-10` allows it for that city and type, else `CANNOT_SWITCH_OFF` (SVC-FR-06) |
| `SearchVehicleModels(query, limit)`, `ListColours()` | driver-bff | Make and model pickers for `AddVehicle` (SVC-FR-04); every word of the query must start a word of make or model ("toyota v" finds Veloz and Vios) |
| `UpsertVehicleModel`, `ApproveVehicleModel` | ops-bff | Vehicle model catalog, four-eyes; "not listed" requests arrive in the same queue |
| `ListReviewQueue`, `ReviewDocument(doc_id, decision, reason_code)` | ops-bff | Onboarding reviewer role |
| `GetDocumentPhotos(doc_id)` | ops-bff | Onboarding reviewer; signed GETs for 5 minutes; every call audited |
| `RejectDriver(driver_id, reason, evidence category)` | ops-bff | Onboarding reviewer; DRV-BR-14 |
| `SuspendDriver`, `ReactivateDriver`, `DeactivateDriver` (reason, evidence category, case_id) | ops-bff | DRV-BR-08: reason and appeal path always recorded |
| `SubmitAppeal(driver_id, action_id, text)` / `ListAppeals`, `DecideAppeal(appeal_id, uphold, note)` | driver-bff / ops-bff | Within `DRV-P-09`; safety lead decides (§5.9) |

`ErrorInfo.reason` (for `GoOnline`): `NOT_ACTIVE`, `DOCUMENT_EXPIRED`, `VEHICLE_NOT_ELIGIBLE`, `ATTESTATION_FAILED`,
`ATTESTATION_STALE`, `DEBT_OVER_LIMIT`, `LIVENESS_REQUIRED`, `LIVENESS_FAILED`, `DAILY_HOURS_REACHED`, `RISK_DENIED`,
`TRAINING_REQUIRED`.
Each reason has a driver-facing message and next step (DRV-BR-08 transparency).
`GoOnline` reads `att`, `att_at` and `dev_ok` from the driver's access token, which driver-bff forwards; `dev_ok=false`
answers `LIVENESS_REQUIRED` with purpose `NEW_DEVICE`. Driver-facing calls with a token must name the token's own
driver (`DRIVER_NOT_FOUND` otherwise, conventions §5.1). Other reasons: `DOCUMENTS_INCOMPLETE`, `IC_ALREADY_REGISTERED`,
`PLATE_TAKEN`, `ALREADY_ONLINE` (open session on another vehicle), `ACTION_NOT_FOUND`, `LIVENESS_VENDOR_DOWN`,
`PHOTOS_INCOMPLETE`, `UPLOAD_NOT_FOUND` (never sent, too old, used, or not this driver's), `UPLOAD_MISMATCH`,
`QUIZ_NOT_PASSED`, `TRAINING_OUTDATED`, `TERMS_OUTDATED`, `APPEAL_EXISTS`, `APPEAL_CLOSED`, `APPEAL_NOT_FOUND`, `APPEAL_OWN_ACTION`,
`SAFETY_CASE_OPEN`, `UNKNOWN_REASON`.

## 3. Data model

```sql
CREATE TABLE drivers (
  id uuid PRIMARY KEY,                               -- = identity user_id
  status text NOT NULL,                              -- SIGNED_UP ... ACTIVE | SUSPENDED | DEACTIVATED (FSD §1)
  city text NOT NULL, display_name text, photo_key text,
  legal_name_enc bytea, ic_number_enc bytea, ic_bidx bytea,          -- P0: KMS field encryption + blind index
  accept_cash boolean NOT NULL DEFAULT true, active_vehicle_id uuid,
  training_done_at timestamptz, terms_version text,
  last_liveness_at timestamptz, version int NOT NULL DEFAULT 0, updated_at timestamptz NOT NULL
);
CREATE UNIQUE INDEX drivers_ic ON drivers (ic_bidx) WHERE status <> 'DEACTIVATED';   -- one driver account per person

CREATE TABLE vehicles (
  id uuid PRIMARY KEY, driver_id uuid NOT NULL REFERENCES drivers, plate_norm text NOT NULL,
  make text, model text, colour text, year smallint, seats smallint,   -- as typed; kept for "not listed" review
  model_id text REFERENCES vehicle_models,           -- null: "not listed", or added before the catalog (ADR-0020)
  colour_code text,                                  -- WHITE SILVER GREY BLACK RED BLUE BROWN GREEN OTHER
  tiers text[] NOT NULL,                             -- types the car qualifies for (SVC-BR-02), with rules_version
  rules_version text,
  state text NOT NULL                                -- PENDING | ACTIVE | INACTIVE
);
CREATE UNIQUE INDEX vehicles_plate_active ON vehicles (plate_norm) WHERE state = 'ACTIVE';

CREATE TABLE vehicle_models (                      -- reference data, four-eyes (ADR-0020)
  id text PRIMARY KEY,                               -- slug, also the picture key: 'perodua-bezza'
  make text NOT NULL, model text NOT NULL, body text NOT NULL,   -- SEDAN HATCH MPV SUV PICKUP VAN
  segment text NOT NULL, seat_options smallint[] NOT NULL, has_picture boolean NOT NULL DEFAULT false,
  state text NOT NULL,                               -- PENDING_APPROVAL | ACTIVE | RETIRED
  proposed_by text NOT NULL, approved_by text, updated_at timestamptz NOT NULL
);

CREATE TABLE driver_service_types (                  -- SVC-BR-04, one row per driver and type
  driver_id uuid NOT NULL, tier text NOT NULL, held boolean NOT NULL, switched_off boolean NOT NULL DEFAULT false,
  failing jsonb NOT NULL DEFAULT '[]',               -- [{rule, needed, actual}], shown to the driver
  rules_version text NOT NULL, since timestamptz NOT NULL, evaluated_at timestamptz NOT NULL,
  PRIMARY KEY (driver_id, tier)
);

CREATE TABLE driver_quality (                        -- what driver rules read (SVC-BR-03); no feed yet (§12)
  driver_id uuid PRIMARY KEY, rating_avg real NOT NULL, rated_trips int NOT NULL, cancel_rate real NOT NULL,
  updated_at timestamptz NOT NULL
);

CREATE TABLE service_type_runs (                     -- one weekly re-assessment per due time (SVC-P-08)
  due_at timestamptz PRIMARY KEY, started_at timestamptz NOT NULL, finished_at timestamptz,
  drivers int NOT NULL DEFAULT 0, changed int NOT NULL DEFAULT 0
);

CREATE TABLE documents (
  id uuid PRIMARY KEY, driver_id uuid NOT NULL, vehicle_id uuid, kind text NOT NULL,   -- MYKAD, LICENCE, PSV, VEH_REG, EVP, INSURANCE, PHOTO_*
  number_enc bytea, expires_on date,
  state text NOT NULL,                               -- UPLOADED | AUTO_PASSED | AUTO_FAILED | APPROVED | REJECTED | EXPIRED | SUPERSEDED
  checks jsonb NOT NULL DEFAULT '{}',                -- OCR fields, vendor results, mismatches
  reviewed_by text, reject_reason_code text, created_at timestamptz NOT NULL
);
CREATE INDEX documents_expiry ON documents (expires_on) WHERE state = 'APPROVED' AND expires_on IS NOT NULL;

CREATE TABLE document_photos (                       -- §5.8; a row is an upload until document_id is set
  id uuid PRIMARY KEY, driver_id uuid NOT NULL, kind text NOT NULL, vehicle_id uuid, page text NOT NULL,
  object_key text NOT NULL UNIQUE, size_bytes int NOT NULL, sha256 bytea NOT NULL,
  document_id uuid REFERENCES documents, created_at timestamptz NOT NULL,
  UNIQUE (document_id, page)
);

CREATE TABLE online_sessions (
  id uuid PRIMARY KEY, driver_id uuid NOT NULL, vehicle_id uuid NOT NULL, device_id text NOT NULL,
  tier_mask int NOT NULL, started_at timestamptz NOT NULL, ended_at timestamptz, end_reason text,
  pending_offline boolean NOT NULL DEFAULT false
);
CREATE UNIQUE INDEX one_open_session ON online_sessions (driver_id) WHERE ended_at IS NULL;

CREATE TABLE driver_actions (                        -- suspensions etc.; append-only
  id uuid PRIMARY KEY, driver_id uuid NOT NULL, action text NOT NULL, reason_code text NOT NULL,
  evidence_category text NOT NULL, case_id uuid, actor text NOT NULL, appeal_until timestamptz,
  resolves_action_id uuid REFERENCES driver_actions,  -- a REACTIVATE closes the SUSPEND it names
  created_at timestamptz NOT NULL
);
-- open suspension reasons = SUSPEND rows with no later row resolving them; the driver is ACTIVE again when none remain
CREATE TABLE appeals (id uuid PRIMARY KEY, action_id uuid NOT NULL UNIQUE REFERENCES driver_actions,
  driver_id uuid NOT NULL, text_enc bytea,           -- the driver's words, field-encrypted
  state text NOT NULL,                               -- OPEN | UPHELD | REFUSED
  decided_by text, decision_note text, decided_at timestamptz, created_at timestamptz NOT NULL);

CREATE TABLE liveness_checks (id uuid PRIMARY KEY, driver_id uuid NOT NULL, purpose text NOT NULL,
  vendor_ref text, result text NOT NULL, score real, selfie_key text,      -- selfie deleted after 30 days (REG-03)
  at timestamptz NOT NULL);

CREATE TABLE driver_debt (driver_id uuid PRIMARY KEY, cash_allowed boolean NOT NULL, online_blocked boolean NOT NULL,
  updated_at timestamptz NOT NULL);                  -- local copy of payments' DriverDebtStatusChanged
CREATE TABLE risk_flags_local (flag_id uuid PRIMARY KEY, subject_type text NOT NULL, subject_id text NOT NULL,
  flag text NOT NULL, action text NOT NULL, cleared boolean NOT NULL DEFAULT false, updated_at timestamptz NOT NULL);
  -- local copy of RiskFlagged for DRIVER and DEVICE subjects; used when CheckRisk is unavailable (§6)

CREATE TABLE offer_outcomes (driver_id uuid NOT NULL, offer_id uuid NOT NULL, outcome text NOT NULL,
  at timestamptz NOT NULL, PRIMARY KEY (driver_id, offer_id));    -- last DRV-P-03 kept per driver
CREATE TABLE driver_quality (driver_id uuid PRIMARY KEY, acceptance_rate real, cancel_rate_7d real,
  rating_avg real, rating_n int, flags text[] NOT NULL DEFAULT '{}', updated_at timestamptz NOT NULL);
CREATE TABLE online_hours_daily (driver_id uuid NOT NULL, day date NOT NULL, seconds int NOT NULL,
  PRIMARY KEY (driver_id, day));
-- plus outbox, processed_events, idempotency_keys (conventions §4)
```

### Valkey (`valkey-geo`, via `internal/driverstate`)
driver-supply is the writer for `offline ↔ available` and for the attributes `tier_mask`, `cash_ok` and
`pending_offline` on `drv:{id}` ([context map §2](../02-hla/context-map.md)). It uses `state_cas.lua` and a new
`set_attrs.lua` (both owned by the location team) — never raw `HSET`.

## 4. Events

| Produces (outbox) | Topic | When |
|---|---|---|
| `DriverApproved`, `DriverSuspended`, `DriverReactivated`, `DriverDeactivated` (reason, case) | `supply.driver.status.v1` | Status changes |
| `DriverWentOnline` (vehicle, tier_mask, cash_ok), `DriverWentOffline` (reason) | `supply.driver.status.v1` | Session start / end |
| `ShiftEnded` (reason; `rh.device.v1`) to the driver's phone, must-see, 10 min | `device.outbound.v1` | The server ended the session, not the driver (DRV-BR-19). Written with `DriverWentOffline`; `domain.ShiftEndReason` maps the reason and says only `ACCOUNT_STOPPED` for a suspension |
| `DriverAttributesChanged` (tier_mask, cash_ok) | `supply.driver.status.v1` | While online (debt or preference change) |
| `DocumentExpiring` (kind, days_left), `DocumentExpired` | `supply.driver.status.v1` | Daily expiry job |
| `DriverQualityFlagged` (metric, level) | `supply.driver.status.v1` | Thresholds DRV-BR-06/07 crossed |

| Consumes | Group | Effect |
|---|---|---|
| `identity.account.lifecycle.v1` `AccountCreated` (role driver) | `sup-identity` | Create `SIGNED_UP` profile; `AccountDeleted` → anonymise per REG-03 retention |
| `payment.account.status.v1` `DriverDebtStatusChanged` | `sup-debt` | Update `driver_debt`; set `cash_ok`; `online_blocked` → force offline (§5.3) |
| `safety.case.lifecycle.v1` `RiskFlagged` (DRIVER and DEVICE subjects) | `sup-safety` | Keep `risk_flags_local`; `SUSPEND_DRIVER` → suspend with the case reference (SAF-BR-01/10); a cleared flag resolves that suspension |
| `dispatch.offer.lifecycle.v1` | `sup-quality` | `offer_outcomes` (accepted, declined, expired) → acceptance rate |
| `trip.trip.lifecycle.v1` `DriverUnassigned` (a driver cancelled after accepting), `TripRated` | `sup-quality` | Cancellation rate, rating average (rider-fault trips excluded) |
| `trip.trip.lifecycle.v1` `TripCompleted`, `TripCancelled`, `DriverUnassigned` | `sup-session` | Close a pending-offline session |

## 5. Key algorithms

### 5.1 Onboarding workflow (`onboarding-{driver_id}`, Temporal)
```mermaid
flowchart LR
  U["documents uploaded"] --> A["automated checks per document<br/>OCR, KYC vendor, expiry, plate match"]
  A --> Q{"all AUTO_PASSED?"}
  Q -->|no| R["reasons to driver<br/>DOCUMENTS_PENDING"]
  Q -->|yes or needs eyes| M["manual review queue<br/>signal from ReviewDocument"]
  M -->|approved| T["APPROVED<br/>wait for training and terms"]
  M -->|rejected| R
  T --> ACT["ACTIVE<br/>DriverApproved"]
```
- Vendor calls are activities with idempotency keys `doc:{id}:{check}`. Vehicle tier eligibility is derived from the
  registration (age, seats, type) by rules per city (REG-02, open question 1 in the FSD).
- `Advance` runs after every change; a car added before approval replaces the one before it (DRV-BR-18).
- `drivers_ic` stops one person holding two driver accounts; a match against a `DEACTIVATED` driver routes to review.
- Photos are uploaded straight to S3 by the app (§5.8); the object key is random and never public.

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
| `hours_today < DRV-P-10` when set | `online_hours_daily` |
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
- **Forced offline** (document expired, suspended, debt online block, hours reached, risk action): same as `GoOffline`
  with a reason; an active trip always finishes (DRV-BR-02, DRV-BR-09).
- **No-signal sweeper** (every 60 s, single elected instance): pipelined `HMGET drv:{id} ts state` for open sessions
  (~50k); `available` with last ping > 5 min → offline, reason `NO_SIGNAL`, driver notified (Flow 3). The same pass
  closes open sessions whose state is already `offline` (a pending offline completed by dispatch when an offer was
  declined or expired, or a reconciler correction), reason `PENDING_OFFLINE` or `RECONCILED`.
- Online hours: session duration accrues into `online_hours_daily` on close and every 15 min for open sessions.

### 5.4 Document expiry (DRV-BR-02, DRV-FR-10)
Temporal schedule at 00:00 MYT daily: documents with `expires_on` = today + 30/7/1 → `DocumentExpiring`
(notification sends reminders); `expires_on ≤ today` → document `EXPIRED`, driver `SUSPENDED` with reason
`DOCUMENT_EXPIRED`, forced offline (§5.3). A renewed document approved by review **reactivates automatically** when
expiry was the only open suspension reason (`driver_actions.resolves_action_id`, §3).
- **The paper that counts** (DRV-BR-15): per kind, an `APPROVED` paper that is valid today, else the newest one that is
  not `SUPERSEDED`. A renewal waiting for review, or sent back, does not stop the driver. A new upload supersedes an
  earlier one still waiting; approval supersedes the rest.
- **A car's paper** (DRV-BR-02): the car goes back to `PENDING`. If it was the active car and the driver has another
  `ACTIVE` car, that one becomes the active car and the driver is only taken offline (reason `DOCUMENT_EXPIRED`).
  Without another car, the driver is suspended.

### 5.5 Selfie liveness (DRV-BR-03, DRV-BR-04)
- Due when `now − last_liveness_at > DRV-P-01`; random when
  `HMAC(secret, driver_id ‖ MYT date ‖ n) mod 100 < DRV-P-02`, where `n` is the number of sessions started today.
  The draw is fixed until a session actually starts, so retrying or cancelling cannot re-roll it, and the server
  secret keeps it unpredictable. Always for `NEW_DEVICE` (identity TSD §5.4).
- The app runs the vendor SDK; the result is fetched server-side from the vendor by `vendor_ref` (never trusted from
  the app). Face match against the approved MyKad/onboarding photo.
- Pass → `last_liveness_at`; for `NEW_DEVICE` → `identity.ConfirmDevice`. Mismatch → immediate suspension
  (SAF-BR-04, reason `SELFIE_MISMATCH`) with appeal; trust-safety opens the case from the `DriverSuspended` event.
- **Vendor outage (DRV-BR-10, closes the open item in Flow 3):** random checks are skipped and logged; a due periodic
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
- **Driver rules** (`domain.DriverFailures`): `RATED_TRIPS` until the driver has `SVC-P-06` rated trips, then
  `RATING`, and `CANCEL_RATE`, read from `driver_quality`.
- **Assessment** (`domain.Assess`) writes one `driver_service_types` row per type for the driver's active vehicle
  (`NO_VEHICLE` when there is none). Outside the weekly run, driver-rule results are taken from the stored rows, so car
  facts apply at once and quality moves drivers only weekly (SVC-BR-05). It runs on `AddVehicle`, `GoOnline`,
  `GetServiceTypes` and `SetServiceTypeOff`. A change to any `held` value writes `ServiceTypesChanged`.
- **Weekly run** (`RunServiceTypes`): a leader-elected `pgdb.Periodic` job checks every 5 minutes whether the latest
  due time (`SVC-P-08`, default Friday 04:00 MYT, read from the active rules) has a `service_type_runs` row; if not, it inserts one and re-assesses every
  `ACTIVE` driver in pages of 500, one transaction per driver. A failing driver is logged and skipped.
- **Switching off** (`SetServiceTypeOff`): allowed unless the type's `NoSwitchOff` is set in the driver's city (unset
  for every type by default, decision S2); refused with `CANNOT_SWITCH_OFF` otherwise. `GetServiceTypes` returns
  `can_switch_off` per type from the same rule. When ops sets it to false, rows already switched off are switched back on at the
  next assessment, and the mask follows.
- **Mask**: `GoOnline` uses held types that are switched on and that the session's vehicle qualifies for
  (`domain.HeldMask`); none → `VEHICLE_NOT_ELIGIBLE`. When an assessment changes an online driver's mask, the session
  row and `drv:{id}` are updated and `DriverAttributesChanged` is published, as for cash.
- A rule change that removes a type waits `SVC-P-09` after activation; the job sends the notice when it activates
  (not built, §12).

### 5.6 Quality metrics (DRV-BR-05..07)
Incremental updates on each event; acceptance rate over the last `DRV-P-03` offers, cancellation rate over 7 days,
rating over the last `DRV-P-06` rated trips excluding trips with a rider-fault flag. Crossing a threshold emits
`DriverQualityFlagged`: warnings and coaching go to notification; review levels open a trust-safety case. Acceptance
rate is never used for dispatch or penalties (DRV-BR-05).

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
| KYC / liveness vendor down | §5.5 policy; onboarding checks wait in Temporal |
| `valkey-geo` CAS fails after the session row commits | Retry 3×; then the state reconciler (location TSD §5.5) sets `available` from `GetOnlineStatus` |
| Aurora `accounts` failover | `GoOnline` returns `UNAVAILABLE`; app retries with the same `request_id` |
| Object store down | `CreateUploadUrl` still signs; the app's PUT fails and it tries again; `SubmitDocument` answers `UNAVAILABLE` |
| pricing unreachable (service type registry) | `internal/svctypes.Reader` keeps the last registry, or the launch default at a cold start; assessments and `GoOnline` continue; a type added meanwhile is skipped until the next refresh |
| Expiry job missed (Temporal down) | Runs on recovery; eligibility (§5.2) also checks `expires_on` at every `GoOnline`, so an expired driver cannot go online meanwhile |

## 7. SLOs, capacity and scaling
- `GoOnline` p99 < 800 ms excluding liveness; `GetOnlineStatus`, `GetDriverCard` p99 < 20 ms (card cached 60 s in BFFs).
- Shift-change bursts ~50 `GoOnline`/s; offer outcomes ~600 events/s at peak; sweeper 50k keys/min.
- 3 pods min, HPA to 10; onboarding workers 2 per task queue.

## 8. Configuration (parameters owned)
`DRV-P-01..12` via `internal/params` (set `driver-supply`); service-type rules `SVC-P-01..10` as set
`driver-supply.service_rules` (§5.7); the type registry is pricing's (`SVC-P-11`), read through `internal/svctypes`; document kinds per city as versioned config (four-eyes, REG-02).

## 9. Observability
`rh_supply_online_drivers{city,tier}`, `rh_supply_go_online_total{result,reason}`, `rh_supply_liveness_total{purpose,result}`,
`rh_supply_onboarding_stage_seconds{stage}`, `rh_supply_review_queue_depth`, `rh_supply_forced_offline_total{reason}`,
`rh_supply_expiring_documents{days}`. Alerts: go-online refusal rate by reason spikes (bad rule or vendor);
review queue age > 24 h; no-signal offline rate > 5% of online drivers (connection plane trouble).

## 10. Security and privacy
- Documents and selfies are P0 biometric/identity data: S3 SSE-KMS with a dedicated key, no public access, presigned
  GET for reviewers only (5 min), every view audited. Selfies deleted after 30 days unless attached to a case.
- IC number and legal name field-encrypted; ops sees them masked unless revealed with a reason (OPS-FR-02).
- Callers restricted by SPIFFE ID; `SuspendDriver` etc. only from ops-bff and the `sup-safety` consumer path.

## 11. Testing
- Property test of the onboarding and status state machine (FSD §1) and of eligibility (any failing input → not eligible with a reason).
- Integration: `GoOnline` racing a suspension event never leaves a suspended driver `available`.
- Vendor sandbox suites for OCR/KYC/liveness; outage drill for §5.5.
- Expiry drill: documents expiring at midnight with drivers online and on trips; boundary test that a document is
  refused on its expiry date and accepted the day before.
- Random-liveness test: repeated `GoOnline` retries and cancellations never change the draw.

## 12. Implementation status
Built in `services/driver-supply` (local only, `ENV=local`): profiles created from `AccountCreated`; onboarding
through `UpsertProfile`, `AddVehicle`, `SubmitDocument`, `SubmitForReview`, `ReviewDocument`, `CompleteTraining` and
`AcceptTerms` to `ACTIVE`; `GoOnline` with the full §5.2 eligibility and §5.5 liveness draw and outage policy;
`GoOffline`, `SetOffline` and pending offline; `GetOnlineStatus`, `GetDriver`, `GetDriverCard`, `SetPreferences`;
liveness with `identity.ConfirmDevice` for new devices; suspend, reactivate (automatic after renewed documents) and
deactivate with forced offline; the no-signal sweeper and the document-expiry job (both leader-elected with
`pgdb.Periodic`); `DriverWentOnline/Offline`, `DriverAttributesChanged`, status and document events through the outbox;
the `TripCompleted` / `TripCancelled` consumer. `internal/driverstate` holds `state_cas.lua` and `set_attrs.lua`.

Local stand-ins and interpretations:
- Onboarding runs synchronously in the service instead of the Temporal workflow. Photos go to `adapters/devstore`
  instead of S3 (§5.8). There is no OCR or KYC vendor: every document goes to manual review.
- `adapters/devvendor`: liveness answers by `SUPPLY_DEV_LIVENESS` (`pass`, `mismatch`, `down`); `CheckRisk` is
  trust-safety's (`internal/adapters/riskclient`; only `DENY` refuses). IC and legal name are sealed with `internal/fieldcrypt` local keys.
- Service types (§5.7, migration `0004_service_types`): the rules set with the FSD's proposed values (ages pending
  APAD, decision S3), the vehicle model catalog seeded with 23 models (the nine pictured, the rest of the 6 Seats and
  Plus lists, common cars and one pickup), `AddVehicle` by `model_id` and `colour_code` (make, model and seats come
  from the catalog; seats may be left out when the model has one option) or "not listed" with typed make, model and
  seats, `GetServiceTypes`, `SetServiceTypeOff`, `SearchVehicleModels`, `ListColours`, picture keys on
  `ListVehicles` and `GetDriverCard` (`internal/carpics`, checked against `design/cars/models.json`), the weekly run
  and `ServiceTypesChanged`. `tier_mask` bits are in `internal/driverstate` (`car`=1, `car_plus`=2, `car_xl`=4;
  append only).
- Built on 2026-12-15 (ADR-0020 revision 2): type IDs and bits from pricing's registry through
  `internal/svctypes.Reader` (`SUPPLY_PRICING_ADDR`; read at start, polled every 30 s, launch registry as fallback);
  `NoSwitchOff` (`SVC-P-10`, Just Go may be switched off by default); `Weekly` (`SVC-P-08`) and `NoticeDays`
  (`SVC-P-09`, stored, the notice itself not built) in the rules; no type ID in the validator; the colour list is
  `internal/carpics.Colours`, kept equal to `design/cars/models.json` by a test, plus "Other".
- Not built for service types: a feed into `driver_quality` (no ratings anywhere yet, so every driver fails Plus on
  `RATED_TRIPS`; integration tests write it with `Store.SetQuality`), `UpsertVehicleModel` / `ApproveVehicleModel` and
  the "not listed" ops queue (models are added by migration), the `SVC-P-09` notice on a rule change, a notification
  consumer for `ServiceTypesChanged`, and re-running car rules when a vehicle's details change (there is no edit
  call yet).
- A vehicle becomes `ACTIVE` when all its documents are approved. An expired vehicle document puts the vehicle back to
  `PENDING`; it suspends the driver only for the driver's active vehicle (driver documents always suspend).
- The expiry job runs every 5 minutes rather than once at 00:00 MYT, so it also catches up after downtime; reminders
  are sent once per document and day count (`document_reminders`).

Safety (trust-safety TSD §13.3): the `sup-safety` consumer on `safety.case.lifecycle.v1` keeps `risk_flags_local`
(migration `0005_risk_flag_actions` adds the suspension it caused and the case), suspends on a `SUSPEND_DRIVER` flag with
evidence `SAFETY_CASE` and actor `trust-safety`, and on clearing reactivates that suspension only.

Built on 2026-12-30 for the driver app (migration `0006_papers_appeals_training`): photos of papers (§5.8), appeals and
refusals (§5.9), the lesson and the terms (§5.10), the paper that counts and renewal (DRV-BR-15), one car during sign-up
(DRV-BR-18), and the order of the go-online reasons (DRV-BR-17).

Not built yet: the S3 store, OCR/KYC vendors, the Temporal workflow, `GetQuality` and the quality
consumers, forcing an online driver offline on `online_blocked` (the debt consumer, group
`driver-supply-debt` rather than `sup-debt`, keeps `driver_debt` and recomputes `cash_ok`; `online_blocked` stops the
next `GoOnline`), accrual of open sessions' hours every 15 min, the §9 metrics, and selfie storage and deletion.

Built in hardening round 1 (`docs/06-delivery/hardening.md`): callers are checked by SPIFFE ID over mTLS against
`internal/rpcpolicy` (the ops RPCs only from ops-bff, with the staff role checked per RPC); every driver RPC refuses a
token whose subject is not the `driver_id` (`DRIVER_NOT_FOUND`); and the DRV-P parameters are the `driver-supply`
set in `internal/params` (four-eyes, changed through ops-bff). `online_sessions.params_version` records the version
whose eligibility and liveness rules let the session start; `driver_actions.params_version` the one whose appeal
window (DRV-P-09) a suspension or deactivation carries.

## 13. Open questions
1. Fleet operators (one owner, many drivers) — affects `vehicles` ownership and payouts (FSD open question 3).
2. KYC and liveness vendor selection and biometric data residency [REG-03].
3. Whether regulators require the online-hours cap (`DRV-P-10`) or periodic re-verification of PSV status with the authority [REG-01, REG-02].
