# FSD — Driver App and Supply (`DRV`)

| | |
|---|---|
| Status | Draft — eligibility rules depend on REG-02 and REG-06 |
| Owner services | `driver-bff`, `driver-supply`, `dispatch`, `trip`, `payments`, `trust-safety` |
| Related | [flow rules §3](../02-hla/flow-rules.md#3-going-online-and-offline), [Dispatch](03-dispatch.md), [Payments](04-payments.md), ADR-0013 |

## 1. Onboarding

```mermaid
stateDiagram-v2
  [*] --> SIGNED_UP: phone OTP
  SIGNED_UP --> DOCUMENTS_PENDING: profile completed
  DOCUMENTS_PENDING --> IN_REVIEW: all required documents uploaded
  IN_REVIEW --> DOCUMENTS_PENDING: documents rejected with reasons
  IN_REVIEW --> APPROVED: checks passed
  IN_REVIEW --> REJECTED: not eligible
  APPROVED --> ACTIVE: training done and terms accepted
  ACTIVE --> SUSPENDED: expiry, safety or fraud action
  SUSPENDED --> ACTIVE: resolved or appeal upheld
  SUSPENDED --> DEACTIVATED: final decision
  REJECTED --> DOCUMENTS_PENDING: another car, or appeal upheld
  DEACTIVATED --> ACTIVE: appeal upheld
  REJECTED --> [*]
  DEACTIVATED --> [*]
```

### Required documents and checks (to confirm under REG-02)

| Item | Check | Expiry tracked |
|---|---|---|
| MyKad (two photos: front, back) or eligible ID | OCR + KYC vendor match with selfie | — |
| Driving licence | Class and validity | Yes |
| PSV licence (e-hailing) | Validity | Yes |
| Vehicle registration | Owner or authorisation letter, vehicle age and seats per tier | — |
| E-hailing vehicle permit (EVP) | Validity, plate match | Yes |
| Insurance covering e-hailing | Validity, plate match | Yes |
| Vehicle photos (five: front, back, left, right, inside) | Manual review | — |
| Bank account | Name matches ID (PAY-BR-08) | — |
| Selfie | Liveness + face match | Periodic (DRV-BR-03) |

## 2. Functional requirements

| ID | Requirement | Priority |
|---|---|---|
| DRV-FR-01 | Self-serve onboarding with document capture, progress tracker, and rejection reasons per document | MVP |
| DRV-FR-02 | Automated checks (OCR, KYC, expiry) then manual review queue in the ops console | MVP |
| DRV-FR-03 | Short in-app training and quiz before first online session | MVP |
| DRV-FR-04 | Multiple vehicles per driver; one active vehicle per session; tier eligibility per vehicle | MVP |
| DRV-FR-05 | Go online/offline ([rules](../02-hla/flow-rules.md#3-going-online-and-offline)); preferences: accept cash yes/no | MVP |
| DRV-FR-06 | Offer screen per DSP §4; accept/decline; auto-offline after consecutive timeouts (DSP-BR-05) | MVP |
| DRV-FR-07 | Trip screens: navigate to pickup (in the app, or hand-off to Google Maps or Waze if the driver prefers), arrived, start, complete; call/chat masked | MVP |
| DRV-FR-08 | Cash trips: show amount to collect, with any carried fee from the rider's earlier trip as a separate line collected for the platform (PAY-BR-13); confirm collected; report "rider didn't pay" | MVP |
| DRV-FR-15 | See refund recoveries from earnings with reason and evidence, and appeal them (PAY-BR-15, DRV-BR-08) | MVP |
| DRV-FR-09 | Earnings: today, week, per trip; payouts history; commission debt and settle button (PAY-FR-08) | MVP |
| DRV-FR-10 | Document expiry reminders at 30, 7 and 1 day; upload renewal in-app | MVP |
| DRV-FR-11 | Ratings summary and feedback themes (no individual rider identity) | MVP |
| DRV-FR-12 | Heatmap of demand/surge areas | MVP |
| DRV-FR-13 | Incentives (trip-count or acceptance-based bonuses) | Later |
| DRV-FR-14 | Delivery jobs | Later |

## 3. Business rules

| ID | Rule |
|---|---|
| DRV-BR-01 | A driver can be online only if `ACTIVE`, all tracked documents valid, active vehicle eligible, device attestation passed, and commission debt within limits (PAY-BR-09). |
| DRV-BR-02 | When a tracked document expires the driver is moved to `SUSPENDED` automatically at 00:00 local time on expiry date; an active trip is allowed to finish. A **car's** paper stops only that car while the driver has another approved car: the driver goes offline and can go online again with the other one (amended 2026-12-30). |
| DRV-BR-03 | Selfie liveness check before going online at least every `DRV-P-01`, and randomly (`DRV-P-02` chance per online session) to deter account sharing. |
| DRV-BR-04 | One active device per driver; login on a new device requires step-up (ADR-0013). |
| DRV-BR-05 | Acceptance rate (last `DRV-P-03` offers) shown to the driver; used only for incentive eligibility. |
| DRV-BR-06 | Cancellation rate (driver cancels after accept, last 7 days) > `DRV-P-04` → warning; > `DRV-P-05` → review by ops. |
| DRV-BR-07 | Average rating over last `DRV-P-06` rated trips below `DRV-P-07` → coaching message; below `DRV-P-08` → review. Ratings in trips with a rider-side fault flag (e.g. no-show) are excluded. |
| DRV-BR-08 | Any suspension or deactivation states the reason, the evidence category, and how to appeal; appeals within `DRV-P-09` get a human review. [REG-06] |
| DRV-BR-10 | If the liveness vendor is down: random checks are skipped (logged); a due periodic check gets one grace of `DRV-P-11` if the last pass is within 2 × `DRV-P-01` (flagged for re-check); new-device confirmation has no fallback. |
| DRV-BR-11 | **Photos of papers.** A paper is checked from photos, not from what the driver typed: one photo each, two for the MyKad, five for the car. Only a reviewer sees them, and every view is recorded. A photo that is sent but never used is deleted after `DRV-P-12`. A paper that has already run out is refused. |
| DRV-BR-12 | **Reasons come from a fixed list** (§3.1), so the app can say each one in the driver's own language. Free text from staff is never shown to the driver. |
| DRV-BR-13 | **Asking for a review.** A driver may ask once for each suspension, deactivation or refusal, with their own words if they like, until the last day shown (`DRV-P-09`). A safety lead who did not take the action decides. Agreeing with the driver undoes the action. A suspension that belongs to an open safety case ends only when that case clears it ([SAF-BR-12](07-safety.md)). The driver sees the answer. |
| DRV-BR-14 | **Not accepted.** An onboarding reviewer may refuse a driver who is in review, with a reason. If the reason is the car, the driver may add another car and go through review again. |
| DRV-BR-15 | **Renewing early.** The paper in use counts until its last day, while the new one is checked, and also if the new one is sent back. |
| DRV-BR-16 | **Lesson and terms** come from the backend, with a version. The backend marks the answers. When the terms change, the driver agrees again before the next time online; the lesson is not repeated. |
| DRV-BR-17 | When more than one thing stops a driver from going online, the one that takes longest to solve is given first. |
| DRV-BR-18 | **One car at a time while signing up.** Before approval, a car the driver adds replaces the one before it (a wrong plate is corrected this way). A plate that is in use on another account is refused at once. |
| DRV-BR-19 | **When Go ends a shift,** the driver hears why at once: missed offers, no signal, a paper that ran out, the day's hours, or a stopped account. For a stopped account the app then shows the reason of §3.1; a rider's report is never named. |
| DRV-BR-09 | If regulation limits daily online hours, the driver is moved offline after `DRV-P-10` (an active trip may finish). [REG-01] |

### 3.1 Reasons a driver can be given

The apps translate the code. A code an app does not know is shown as `OTHER`.

| A paper is sent back | In words |
|---|---|
| `BLURRY` | The photo is not clear |
| `INCOMPLETE` | Part of the paper is missing in the photo |
| `WRONG_DOCUMENT` | This is a different paper |
| `MISMATCH` | The name or the plate is not the same as in your account |
| `EXPIRED` | This paper has run out |
| `SUSPECTED_FRAUD` | We could not accept this paper. Our team will contact you |

| An account is stopped, or a driver is not accepted | In words |
|---|---|
| `DOCUMENT_EXPIRED` | A paper ran out (the app names it) |
| `SELFIE_MISMATCH` | The selfie did not match your account |
| `MOCK_LOCATION` | Your phone sent a false location |
| `SOS_PENDING_REVIEW` | Someone asked for help on your trip. We are looking into it |
| `REPORT_PENDING_REVIEW` | We received a safety report about a trip. We are looking into it |
| `SAFETY_REPORT` | A safety report about a trip |
| `CANCELLATIONS` | Too many cancelled trips |
| `LOW_RATING` | Your rating is too low |
| `ACCOUNT_SHARING` | Someone else used your account |
| `SUSPECTED_FRAUD` | Trips or payments that do not look right |
| `TERMS_BROKEN` | You did not keep to the terms |
| `VEHICLE_TOO_OLD` | Your car is older than the rules allow (another car may be added) |
| `VEHICLE_NOT_ALLOWED` | Your car does not fit the rules (another car may be added) |
| `NOT_ELIGIBLE` | You do not meet the rules for drivers |
| `OTHER` | Our team will contact you |

What the decision was based on (DRV-BR-08, "evidence category"): `DOCUMENT`, `LIVENESS` (the selfie check),
`LOCATION_DATA`, `TRIP_RECORDS`, `PAYMENT_RECORDS`, `RIDER_REPORT`, `SAFETY_CASE`.

## 4. Parameters (illustrative)

| ID | Name | Default |
|---|---|---|
| DRV-P-01 | Max time between selfie checks | 7 days |
| DRV-P-02 | Random selfie check chance | 10% |
| DRV-P-03 | Acceptance-rate window | last 100 offers |
| DRV-P-04 | Cancellation-rate warning threshold | 10% |
| DRV-P-05 | Cancellation-rate review threshold | 20% |
| DRV-P-06 | Rating window | last 100 rated trips |
| DRV-P-07 | Rating coaching threshold | 4.6 |
| DRV-P-08 | Rating review threshold | 4.3 |
| DRV-P-09 | Appeal window | 14 days |
| DRV-P-10 | Max online hours per day | off (no limit) until REG-01 confirms; not built |
| DRV-P-11 | Liveness grace when the vendor is down | 24 h |
| DRV-P-12 | An unused photo is deleted after | 24 h |

## 5. Device and app behaviour
- Location only while online, through a foreground service started by Go online, with its ongoing notification
  and a Go offline action (Android: service type `location`). The app asks for location **while in use**, never
  "always": a service started from the driver's own action keeps receiving location behind other apps, and the
  app avoids Google Play's background-location review. Amended 2026-12-06 with product's agreement
  (go-android AND-0006 D2); iOS decides its equivalent in `go-ios`.
- Offline buffer of up to 10 min of points; flushed before trip completion (ADR-0001).
- Battery and data budgets per NFR §8; low-battery warning at 15%.
- Mock-location or rooted/jailbroken device → cannot go online; case opened ([Safety](07-safety.md)).

## 6. Open questions
1. Vehicle age limits and inspection rules per tier [REG-02]. Age is now the parameter `SVC-P-01`, waiting for
   counsel ([SVC](09-service-types.md) decision S3); inspection rules are still open.
2. Is in-app training required by regulation or just our policy? [REG-01]
3. Do we allow fleet operators (one owner, many drivers) at launch?
