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
| SAF-FR-07 | Report a safety issue after a trip, with categories and free text; serious categories create a priority case | MVP |
| SAF-FR-08 | Mutual block after a 1-star rating (DSP-BR-06); rider can block a driver from trip history | MVP |
| SAF-FR-09 | Lost-item flow: rider reports, masked call to driver, return arranged; repeated non-return escalates | MVP |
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

All fraud actions are reversible by ops with an audited reason, and suspensions follow DRV-BR-08 (reason + appeal).

## 3. Safety operations

| ID | Rule |
|---|---|
| SAF-BR-08 | SOS cases are **P1**: acknowledged by a safety agent within `SAF-P-05`; 24/7 staffing from launch. |
| SAF-BR-09 | P1 case view shows live location (refreshing), both parties' contact (masked dial-out), vehicle, and trip history; agent can call 999 on the user's behalf. |
| SAF-BR-10 | Driver involved in a P1 allegation is suspended from new trips until reviewed. |
| SAF-BR-11 | Requests from police for data follow a documented legal process; every disclosure logged. [REG-03] |

## 4. Parameters

| ID | Name | Default |
|---|---|---|
| SAF-P-01 | PIN on by default | 22:00–06:00 |
| SAF-P-02 | Share-link expiry after trip end | 15 min |
| SAF-P-03 | Unexpected stop threshold | 4 min (outside traffic jams) |
| SAF-P-04 | Route deviation threshold | 1 km from expected route |
| SAF-P-05 | SOS acknowledgement target | 60 s |

## 5. Open questions
1. 24/7 safety staffing model and partner (in-house vs. outsourced) from day one.
2. Retention period for chat logs and traces in safety cases [REG-03].
3. Insurance coverage for riders during trips (product + Legal).
