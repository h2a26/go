# FSD — Safety and Trust (`SAF`)

| | |
|---|---|
| Status | Draft |
| Owner services | `trust-safety`, `notification`, `trip`, `location` |
| Related | ADR-0002 D5 (spoofing), ADR-0013 (attestation, selfie), [Ops console](08-ops-console.md), REG-03, REG-12 |

## 1. Safety features

| ID | Requirement | Priority |
|---|---|---|
| SAF-FR-01 | Rider sees driver photo, name, rating, plate, model and colour before pickup; app prompts "Check the plate" | MVP |
| SAF-FR-02 | Optional trip **PIN**: rider gives a 4-digit PIN to the driver to start the trip; on by default during `SAF-P-01` hours | MVP |
| SAF-FR-03 | **SOS** for rider and driver: one tap shows "Call 999" and, at the same time, alerts our safety team with live location, trip, driver/vehicle and rider details, and sends the share link to emergency contacts | MVP |
| SAF-FR-04 | **Share trip** link: live location, ETA, driver first name, plate; expires `SAF-P-02` after trip end; no phone numbers | MVP |
| SAF-FR-05 | **Ride check**: unexpected long stop (> `SAF-P-03`) or route deviation (> `SAF-P-04` off route) prompts both parties "Are you OK?"; no answer in 60 s escalates to the safety team | MVP |
| SAF-FR-06 | Masked calls and chat; numbers expire `RID-P-03` after the trip; chat retained for disputes per retention policy | MVP |
| SAF-FR-07 | Report a safety issue after a trip, with categories and free text; serious categories create a priority case (SAF-BR-14) | MVP |
| SAF-FR-08 | Mutual block after a 1-star rating (DSP-BR-06); rider can block a driver from trip history | MVP |
| SAF-FR-09 | Lost-item flow: rider reports, masked call to driver, return arranged; repeated non-return escalates (SAF-BR-15) | MVP |
| SAF-FR-10 | Audio recording on request | Later (needs REG-03 review) |
| SAF-FR-11 | Rider preference for female drivers | Later (needs REG-12 review) |

## 2. Fraud and integrity

| ID | Signal | Action |
|---|---|---|
| SAF-BR-01 | Mock location, rooted/jailbroken device, failed attestation | Block going online; open case |
| SAF-BR-02 | Impossible speed / teleport in trace, or trace inconsistent with network location | Flag trip; fare from quote; review (ADR-0002 D5) |
| SAF-BR-03 | Driver and rider share a device, payment method or are repeatedly paired with short trips | Hold earnings for those trips; promo clawback; review |
| SAF-BR-04 | Selfie mismatch (account sharing or renting) | Immediate suspension pending review (DRV-BR-08 appeal applies) |
| SAF-BR-05 | Promo abuse: many accounts per device/payment method/phone range | Block promo; restrict account |
| SAF-BR-06 | Card testing / many failed card adds | Rate-limit adds; require 3-D Secure; block device |
| SAF-BR-07 | Driver repeatedly ends trips far from the destination or takes long detours | Review; fare adjustments per PRC-BR-09 |
| SAF-BR-16 | Many refund requests by one rider (decided 2026-12-17) | From the `SAF-P-15`th request, no automatic refund (PAY-BR-14): an agent decides. Never refused outright |

All fraud actions are reversible by ops with an audited reason, and suspensions follow DRV-BR-08 (reason + appeal).

Decided 2026-12-17 (owner), thresholds are placeholders for the Trust & Safety team to confirm:
- **SAF-BR-01:** a driver whose location pings are marked mock is suspended pending review (cannot go online; a
  trip under way finishes) and a P3 `FRAUD` case opens; a safety lead clears it if it was a false positive.
- **SAF-BR-02:** a driver's trace faster than `SAF-P-11` between two points, twice within its window, opens a P3
  `FRAUD` case for review; no automatic action (the fare already falls back to the quote, PRC-BR-04).
- **SAF-BR-07:** a trip counts against the driver when a ride check found a route deviation (SAF-FR-04) or it ended
  more than `SAF-P-12`'s distance from the destination; `SAF-P-12` such trips open a P3 `QUALITY_REVIEW` case.
- **Locating a driver (threat model TM-10, not an FSD signal above):** a rider who cancels after assignment with the
  same driver `SAF-P-13` times gets a P3 `FRAUD` case and the pair is blocked (SAF-FR-08).
- These thresholds are one rule set, changed with a second approver (four-eyes), apart from `SAF-P-01..10`.

Decided 2026-12-17 (owner, slice T5b), thresholds are placeholders for the Trust & Safety team to confirm:
- **SAF-BR-03 waits for payments phase 2:** there are no payouts to hold yet, and its signal is a nightly job over
  the data lake.
- **SAF-BR-05:** a new rider account is over the limit from the third account on one device within `SAF-P-16`, or
  the twentieth from one phone number range (the range identity already counts for OTP abuse: country code and the
  first four national digits, IDN-P-03) in a day. That rider cannot use promo
  codes until an agent clears it; they can still ride and pay. One P4 `FRAUD` case per device or range.
- **SAF-BR-06:** card-setup attempts are counted per rider and per device over `SAF-P-14`'s window: from the third,
  the card must pass 3-D Secure at the payment provider; from the sixth, adding a card is refused (and stays refused
  for that device until its count falls) and a P4 `FRAUD` case opens.
- **SAF-BR-16** (below) for refunds.

## 3. Safety operations

| ID | Rule |
|---|---|
| SAF-BR-08 | SOS cases are **P1**: acknowledged by a safety agent within `SAF-P-05`; 24/7 staffing from launch. |
| SAF-BR-09 | P1 case view shows live location (refreshing), both parties' contact (masked dial-out), vehicle, and trip history; agent can call 999 on the user's behalf. |
| SAF-BR-10 | Driver involved in a P1 allegation is suspended from new trips until reviewed. |
| SAF-BR-11 | Requests from police for data follow a documented legal process; every disclosure logged. [REG-03] |
| SAF-BR-12 | **Staffing (decided 2026-12-16, SAF open question 1): hybrid.** An outsourced partner staffs first-line **safety agents** 24/7: they acknowledge and triage every case, work P2–P4 cases to resolution within `SAF-P-06`, and start the P1 response (call the user, call 999 for them). An in-house **safety lead** is on call 24/7 and is paged when every P1 case opens, not only on a breach; a P2 not acknowledged in time escalates to them. Only a safety lead may: close a P1 case, deactivate an account permanently, clear a driver's suspension after an allegation (SAF-BR-10), place or lift a legal hold, or approve a police disclosure (SAF-BR-11). Safety agents reveal contact details only on a case assigned to them, with a reason, and cannot export or bulk-search. |
| SAF-BR-13 | **Evidence retention (decided 2026-12-16, SAF open question 2):** when a case opens, the evidence it needs (the trip's trace, chat, call metadata, reports and photos) is copied into the case, so it does not depend on each service's routine retention. Evidence and the personal details in a case are deleted `SAF-P-07` after the case is resolved; the case keeps only facts without personal data (kind, priority, timings, outcome) for statistics. An open case is never purged. A **legal hold** (police request, claim, court order), placed by a safety lead with a reason, stops deletion until a safety lead lifts it; holds are audited and reviewed every `SAF-P-08`. [REG-03, counsel to confirm] |
| SAF-BR-14 | **Safety reports (decided 2026-12-17):** the trip's rider or driver may report within `SAF-P-09` of the trip, once per person per trip (later text is added to the same case). Categories and the case they open: **P2** `PHYSICAL_ASSAULT`, `SEXUAL_MISCONDUCT`, `IMPAIRED_DRIVING` (drunk or drugged), `WRONG_DRIVER_OR_CAR` (not the person or plate shown); **P3** `DANGEROUS_DRIVING`, `HARASSMENT`, `DISCRIMINATION`; **P4** `OTHER`. A P2 report by the rider counts as an allegation against the driver: the driver is suspended from new trips until a safety lead clears it, as for an SOS (SAF-BR-10). A report by the driver about the rider opens the case only. (Categories and priorities are placeholders, Ops to confirm.) |
| SAF-BR-15 | **Lost items (decided 2026-12-17):** a rider's lost-item report opens a P4 `LOST_ITEM` case; the agent arranges the return and closes it `RETURNED` or `NOT_RETURNED`. The driver's third `NOT_RETURNED` within `SAF-P-10` opens a P3 `QUALITY_REVIEW` case about the driver. |

**Decided 2026-12-30 (owner)** with the M2 safety screens. The backend changes they need are in the TSD
([TSD §13.14](../04-tsd/trust-safety.md#1314-changes-for-the-apps-safety-screens-approved-2026-12-30)):

| ID | Rule |
|---|---|
| SAF-BR-17 | **An SOS keeps the link alive.** Calling for help never stops a share link the person has already sent. |
| SAF-BR-18 | **A driver does not answer for the rider.** At night (`SAF-P-01`), or when the car left the planned road, a rider who stays silent for 60 s goes to the safety team even if the driver said "I'm OK". On a daytime stop, one answer is enough: the rider app cannot be woken while closed, so silence there is common and would flood the team. |
| SAF-BR-19 | **A late cry for help counts in full.** "I need help" after the 60 s makes the case P1 and pages, also when a case is already open. |
| SAF-BR-20 | **No way back, and no hint.** An SOS cannot be withdrawn in the app: someone else may hold the phone. The other person's app never shows that an SOS, a report or a block was made, and a driver held for review reads only that our team will contact them. |
| SAF-BR-21 | **A report needs a category only.** Words are optional: some people cannot write it down. |

## 4. Parameters

| ID | Name | Default |
|---|---|---|
| SAF-P-01 | PIN on by default | 22:00–06:00 |
| SAF-P-02 | Share-link expiry after trip end | 15 min |
| SAF-P-03 | Unexpected stop threshold | 4 min (outside traffic jams) |
| SAF-P-04 | Route deviation threshold | 1 km from expected route |
| SAF-P-05 | SOS acknowledgement target | 60 s |
| SAF-P-06 | Acknowledge / resolve targets by priority (P1's acknowledgement is `SAF-P-05`) | P1 – / 24 h; P2 15 min / 24 h; P3 4 h / 72 h; P4 24 h / 7 days (placeholders, Ops to confirm) |
| SAF-P-07 | Case evidence retention after the case is resolved | 2 years |
| SAF-P-08 | Legal-hold review interval | 90 days |
| SAF-P-09 | Window to report a safety issue after the trip | 30 days (placeholder, Ops to confirm) |
| SAF-P-10 | Lost items not returned before a driver review | 3 within 90 days (placeholder, Ops to confirm) |
| SAF-P-11 | Impossible speed between two pings; hits before a review | 200 km/h; 2 within 10 min (placeholder, T&S to confirm) |
| SAF-P-12 | Detoured or far-ended trips before a driver review; "far" | 5 within 30 days; 1 km from the destination (placeholder) |
| SAF-P-13 | Cancels after assignment with the same driver before a block | 3 within 7 days (placeholder) |
| SAF-P-14 | Card-setup attempts per rider or device: 3-D Secure from, refused from | 3, 6 within 24 h (placeholder) |
| SAF-P-15 | Rider's refund requests before refunds stop being automatic | 3 within 30 days (placeholder) |
| SAF-P-16 | New rider accounts before a promo block: per device; per number range | 3 within 30 days; 20 within 24 h (placeholder) |

## 5. Open questions
1. ~~24/7 safety staffing model~~ — decided 2026-12-16: hybrid, outsourced first line and in-house safety lead
   (SAF-BR-12). The partner is not yet chosen.
2. ~~Retention of chat logs and traces in safety cases~~ — decided 2026-12-16: 2 years after the case is resolved,
   with legal hold (SAF-BR-13, `SAF-P-07`). Counsel to confirm under PDPA [REG-03].
3. Insurance coverage for riders during trips (product + Legal).
4. Routine retention of chat, call metadata and trip traces that no case needs [REG-03]: each owning service's
   deletion period (notification, location, trip) is still unset.
