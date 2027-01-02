# Screens of both apps

| | |
|---|---|
| Status | Approved by the owner on 2026-12-19 |
| Date | 2026-12-19 |
| Scope | Every MVP screen of Go and Go Driver. Moved here from the prototype plan, and checked against the backend on 2026-12-19 |

This is the only list. A Figma frame is named after its row, such as `R07 Choose a ride / surge`, and the app specs use
the same IDs. An ID is never reused.

**Core** screens form the first clickable version (stage 2). **Backend** says what the API can serve today:

- **Ready**: every value and action exists.
- **Part**: it works, but something named is missing.
- **Gap**: the main thing it needs does not exist. The screen is drawn, and built later.

Endpoints are those of `api/openapi/rider.yaml` and `driver.yaml`. "Stream" is the device gateway.

## 1. Rider (Go): 33 screens

| # | Screen | Requirement | Core | Endpoints | Backend |
|---|---|---|---|---|---|
| R01 | Phone number | RID-FR-01 | Core | `POST /auth/otp` | Ready |
| R02 | Code | RID-FR-01 | Core | `POST /auth/verify` | Ready |
| R03 | Name and consents | RID-FR-02, RID-FR-03 | | `GET /me`, `PUT /me` | Part: no consent endpoints |
| R04 | Home map with nearby cars | RID-FR-07 | Core | `GET /nearby-vehicles`, `GET /trips/active` | Ready |
| R05 | Where to? | RID-FR-08 | Core | `POST /places/search`, `/places/at`, `GET`/`POST /me/places` | Ready; pickup points and aliases later (MAP-5) |
| R06 | Confirm pickup, note to driver | RID-FR-09, RID-FR-10, RID-FR-11, RID-FR-12 | Core | `POST /trips` (`note`) | Part: no pickup points or restricted zones |
| R07 | Choose a ride | RID-FR-13, RID-FR-14, RID-FR-16, SVC-FR-02 | Core | `GET /service-types`, `POST /quotes`, `POST /trips` | Ready |
| R08 | Payment method (sheet) | RID-FR-15 | Core | `GET /payment-methods` | Ready |
| R09 | Searching for a driver | RID-FR-17 | Core | Stream, `GET /trips/{tripId}` | Ready |
| R10 | No driver found | RID-FR-17 | | `POST /quotes` | Ready |
| R11 | Driver on the way | RID-FR-18, SAF-FR-01, SVC-FR-08 | Core | Stream, `GET /trips/{tripId}` | Part: no driver photo or rating |
| R12 | Driver arrived | RID-FR-18 | Core | Stream, `GET /trips/{tripId}` | Part: as R11 |
| R13 | On the trip | RID-FR-20 | Core | Stream, `GET /trips/{tripId}` | Ready |
| R14 | Cancel, with the fee shown first (sheet) | RID-FR-22 | | `GET /trips/{tripId}/cancel-preview`, `POST /trips/{tripId}/cancel` | Ready |
| R15 | Safety: SOS, share trip, trip PIN (sheet) | RID-FR-20, SAF-FR-02, SAF-FR-03, SAF-FR-04 | | `POST /trips/{tripId}/sos`, `POST /trips/{tripId}/share-link`, `DELETE /trips/{tripId}/share-link` | Part: no trip PIN or emergency contacts |
| R16 | Call and chat | RID-FR-19, SAF-FR-06 | | – | Gap: no masked calls or chat |
| R17 | Change destination | RID-FR-21 | | – | Gap |
| R18 | Trip summary and fare | RID-FR-23 | Core | `GET /trips/{tripId}/receipt`, `GET /trips/{tripId}/payment` | Ready |
| R19 | Rate, report and block | RID-FR-23, SAF-FR-07, SAF-FR-08 | | `POST /trips/{tripId}/safety-report`, `POST /trips/{tripId}/block-driver` | Part: no ratings |
| R20 | Account menu | RID-FR-25 | | `GET /outstanding`, `POST /auth/logout` | Ready: with the name (`GET /me`); the phone number is not shown (N11) |
| R21 | Payment methods, add a card | RID-FR-15 | | `POST /payment-methods/setup`, `POST /payment-methods/confirm`, `DELETE /payment-methods/{methodId}`, `PUT /payment-methods/{methodId}/default`, `GET /payment-methods` | Ready |
| R22 | Outstanding balance | RID-FR-27 | | `GET /outstanding`, `POST /outstanding/pay` | Ready |
| R23 | Trip history and receipt | RID-FR-24, RID-FR-25 | | `GET /trips`, `GET /trips/{tripId}/receipt` | Part: no email receipt or e-invoice |
| R24 | Trip help: refund, lost item | RID-FR-26, RID-FR-29, SAF-FR-09 | | `GET /refund-reasons`, `POST /trips/{tripId}/refund-requests`, `POST /trips/{tripId}/lost-item` | Part: no masked call to the driver |
| R25 | Saved places | RID-FR-08 | | `GET`/`POST /me/places`, `DELETE /me/places/{id}` | Ready |
| R26 | Settings: profile, language, delete account | RID-FR-02, RID-FR-04, RID-FR-05 | | – | Gap, except language, which is on the phone |
| R27 | Update required | ADR-0006 | | Any call answering 426, with no active trip | Ready |
| R28 | About a service type (sheet) | SVC-FR-03 | | `GET /service-types` | Ready |
| R29 | Ride check: "Are you OK?" | SAF-FR-05 | | `POST /ride-checks/{checkId}/answer` | Ready |
| R30 | Refund status | RID-FR-29 | | `GET /refunds/{refundId}`, `POST /refunds/{refundId}/to-bank` | Ready |
| R31 | Vouchers | RID-FR-29 | | `GET /me/vouchers` | Ready |
| R32 | Pay a balance by FPX or DuitNow | RID-FR-27 | | `POST /outstanding/checkout`, `GET /checkouts/{checkoutId}` | Ready |
| R33 | Bank account for refunds, confirmed by a code | RID-FR-29 | | `GET /bank-account`, `POST /step-up`, `POST /step-up/verify`, `PUT /bank-account` | Ready |

The page a shared link opens (`/s/{token}`) is a web page, not an app screen. It was drawn on 2026-12-30 with the safety
screens, and built the same day.

## 2. Driver (Go Driver): 35 screens

| # | Screen | Requirement | Core | Endpoints | Backend |
|---|---|---|---|---|---|
| D01 | Phone number | DRV-BR-04 | Core | `POST /auth/otp` | Ready |
| D02 | Code | DRV-BR-04 | Core | `POST /auth/verify` | Ready |
| D03 | Selfie check | DRV-BR-03, DRV-BR-04 | Core | `POST /liveness`, `POST /liveness/{sessionId}/complete` | Part: a stand-in; the vendor is not chosen |
| D04 | Onboarding tracker | DRV-FR-01, DRV-FR-02 | | `GET /me`, `POST /onboarding/submit` | Ready |
| D05 | Profile | DRV-FR-01 | | `PUT /me/profile` | Ready |
| D06 | Vehicle | DRV-FR-04, SVC-FR-04 | | `GET /vehicle-models`, `GET /colours`, `POST /vehicles` | Ready |
| D07 | Document capture | DRV-FR-01 | | `POST /documents` | Part: details only, no photo upload |
| D08 | Training, quiz and terms | DRV-FR-03 | | `POST /training`, `POST /terms` | Part: the content is not served |
| D09 | Suspended or rejected: why, and how to appeal | DRV-BR-08 | | `GET /me` | Part: no appeal |
| D10 | Home, offline | DRV-FR-05 | Core | `GET /me`, `POST /online` | Ready |
| D11 | Home, online and waiting | DRV-FR-05 | Core | Stream, `POST /offline` | Ready |
| D12 | Vehicle and cash preference (sheet) | DRV-FR-04, DRV-FR-05 | | `GET /vehicles`, `PUT /preferences` | Ready |
| D13 | Cannot go online: why, and what to do | DRV-BR-01 | | `POST /online` | Ready |
| D14 | Demand map | DRV-FR-12 | | `GET /surge-map` | Ready |
| D15 | Offer with countdown | DRV-FR-06 | Core | Stream, `GET /offers/active`, `POST /offers/{offerId}/accept` | Part: areas come as coordinates, without names |
| D16 | Decline reason (sheet) | DRV-FR-06 | | `POST /offers/{offerId}/decline` | Ready |
| D17 | Offer as a notification, app behind another | DRV-FR-06 | Core | Stream | Part: no push to wake a frozen app |
| D18 | To the pickup | DRV-FR-07 | Core | `GET /trips/active`, `POST /trips/{tripId}/arrived` | Part: no rider name, note or meeting place |
| D19 | Arrived, waiting | DRV-FR-07 | Core | `POST /trips/{tripId}/start` | Ready |
| D20 | Trip PIN | SAF-FR-02 | | `POST /trips/{tripId}/start` | Gap: a PIN is accepted but never checked |
| D21 | On the trip | DRV-FR-07 | Core | `POST /trips/{tripId}/complete` | Part: the destination comes as coordinates, without a name |
| D22 | Cancel reason (sheet) | TRP-FR-10 | | `POST /trips/{tripId}/cancel` | Ready |
| D23 | Trip done: card fare, or cash to collect | DRV-FR-08 | Core | `POST /trips/{tripId}/complete`, `GET /earnings` | Part: no "rider didn't pay" |
| D24 | Call, chat and SOS | DRV-FR-07, SAF-FR-03 | | `POST /trips/{tripId}/sos` | Part: SOS is ready; no calls or chat |
| D25 | Earnings: day, week, per trip | DRV-FR-09 | | `GET /earnings` | Part: by day, not by trip |
| D26 | Balance, payouts, refund recoveries | DRV-FR-09, DRV-FR-15 | | `GET /balance`, `GET /payouts` | Part: no recovery evidence or appeal |
| D27 | Account menu | DRV-FR-04 | | `GET /me`, `GET /vehicles`, `POST /offline`, `POST /auth/logout` | Ready |
| D28 | Documents and vehicles, renewal | DRV-FR-04, DRV-FR-10 | | `GET /me`, `POST /documents` | Part: no photo upload or reminders |
| D29 | Ratings and acceptance rate | DRV-FR-11, DRV-BR-05 | | – | Gap |
| D30 | Update required, or signed in elsewhere | ADR-0006, DRV-BR-04 | | Any call answering 426, with no active trip; `SESSION_REVOKED` or `REFRESH_REUSED` | Ready |
| D31 | Your service types | SVC-FR-05, SVC-FR-06 | | `GET /service-types`, `PUT /service-types/{tier}` | Ready |
| D32 | Ride check, and reporting a safety issue | SAF-FR-05, SAF-FR-07 | | `POST /ride-checks/{checkId}/answer`, `POST /trips/{tripId}/safety-report` | Ready |
| D33 | Statements: weekly and monthly | DRV-FR-09 | | `GET /statements` | Ready; no PDF |
| D34 | Pay what you owe by FPX or DuitNow | DRV-FR-09 | | `GET /balance`, `POST /debt/checkout`, `GET /checkouts/{checkoutId}` | Ready |
| D35 | Bank account, confirmed by a code | DRV-FR-01, DRV-FR-09 | | `GET /bank-account`, `POST /step-up`, `POST /step-up/verify`, `PUT /bank-account` | Ready |
| D36 | Navigation: turns, lanes and voice, to the pickup and the drop-off | DRV-FR-07 | | `POST /trips/{tripId}/navigation` | Built 2026-12-29 (MAP-3b, [trip TSD §5.7](../04-tsd/trip.md)); test drives S-05 open; the Safety button was added 2026-12-30 |

**Renumbered on 2026-12-19.** Stage 1 in Figma used R08 and D30 twice. "About a service type" is now **R28** and "Your
service types" is **D31**; the two frames were renamed on 2026-12-19. R29 to R33 and D32 to D35 are new: the
backend gained these features after the list was first written.

## 3. What the core flow still needs

These are backend gaps that change what a core screen can say. Design draws the full version; until the gap closes, the
app uses the fallback.

| # | Missing | Screens | Until then |
|---|---|---|---|
| ~~N1~~ | **Done:** place search (2026-12-23), and 2027-01-01 the names of a trip's two points and of the parts of town in an offer ([trip TSD §5.9](../04-tsd/trip.md)) | R05, D15, D21 | Without a name, such as in a forest: the area on the map |
| N2 | Pickup points with instructions, sent to both people | R06, R11, D18 | A pin, and the rider's own note |
| N3 | Live arrival time to the pickup and the destination | R11, R13, D18, D21 | Built 2026-12-24 as MAP-3a ([trip TSD §5.6](../04-tsd/trip.md), [look](design-system.md#51-the-route)): the API and both apps |
| N4 | Driver photo and rating on the trip | R11, R12 | Name, plate, model, colour and car picture |
| ~~N5~~ | **Done 2027-01-01:** the name the rider gives ([identity TSD §5.9](../04-tsd/identity.md)) and the note ([trip TSD §5.10](../04-tsd/trip.md)) on the driver's trip | R03, R06, D18, D19 | Without a name, the trip code both people can read out |
| ~~N6~~ | **Done 2027-01-01:** `waiting` on the trip has the arrival, the start of paid waiting, and for the driver the no-show time ([trip TSD §5.8](../04-tsd/trip.md)) | R12, D19, D22 | – |
| ~~N7~~ | **Done 2027-01-01:** cancelling is free when the driver asked (TRP-BR-12) or is very late (TRP-BR-04); the cancel preview names the free reasons ([trip TSD §5.4](../04-tsd/trip.md)) | R14 | – |
| N8 | Masked call or chat | R11, D19 | None. TRP-BR-06 asks the driver to call or message before a no-show, which they cannot yet do |
| N9 | Push notifications | R09, R11, D17 | Works only while the app is running |
| ~~N10~~ | **Done 2026-12-30:** `device.proto` has it. The ride-check prompt is sent to phones, but defined in `safety/v1/events.proto`, not in the `device.proto` the apps copy. Not needed for the core flow | R29, D32 | The app cannot read the prompt, so the screen cannot appear |

Two more gaps, outside the core flow, found on 2026-12-20 while planning the menus:

| # | Missing | Screens | Until then |
|---|---|---|---|
| N11 | The rider's name and phone number (RID-FR-02) | R20 | The name is built ([identity TSD](../04-tsd/identity.md) §5.9). The phone number is not kept on the phone, and the API does not give it |
| N12 | ~~Choosing the default card. Removing the default leaves none~~ | R08, R21 | Built: `PUT /payment-methods/{methodId}/default`; the card added last follows a removed default (PAY-BR-35) |

Two more, found on 2026-12-30 while designing the safety screens. What changed for them, and for N10, is in
[trust-safety TSD §13.14](../04-tsd/trust-safety.md#1314-changes-for-the-apps-safety-screens-approved-2026-12-30):

| # | Missing | Screens | Until then |
|---|---|---|---|
| ~~N13~~ | **Done 2026-12-30.** The web page behind a shared link, with the map | The page itself | – |
| ~~N14~~ | **Done 2026-12-30.** A safety report without words | R19, D32 | – |

Two more, found on 2026-12-30 while building the driver's safety screens and designing the driver money screens:

| # | Missing | Screens | Until then |
|---|---|---|---|
| N15 | The driver's debt limit, and whether cash jobs are stopped now (PAY-P-05) | D26, D10 | Words without a number: "If it grows too large, cash jobs stop until it is paid" |
| ~~N16~~ | **Done 2027-01-01:** `POST /places/at` in the driver's API names the place and the street ([trip TSD §5.9](../04-tsd/trip.md)) | D24 | Without a name: only the car to tell 999 |
| ~~N17~~ | **Done 2026-12-30** ([driver-supply TSD §5.8](../04-tsd/driver-supply.md)). Uploading the photos of a paper | D07, D28 | – |
| ~~N18~~ | **Done 2026-12-30** (driver-supply TSD §5.9). Asking for a review after being stopped | D09 | – |
| ~~N19~~ | **Done 2026-12-30** (driver-supply TSD §5.10). The lessons, the questions and the text of the terms. The texts are drafts: legal writes the terms | D08 | – |
| ~~N20~~ | **Done 2026-12-30** ([driver FSD §3.1](../03-fsd/06-driver.md)). A name for each reason a paper is refused or an account is stopped. The app says any other as "Our team will contact you" | D04, D09, D28 | – |
| N21 | Which refund a voucher came from, and the day it was used (`GET /me/vouchers`) | R30, R31 | The last day on R30 only when one voucher fits by its amount; "Used" without a day |
| ~~N22~~ | **Done 2026-12-30** ([payments TSD §5.9](../04-tsd/payments-ledger.md#59-refunds-refund-refund_id-pay-br-06-1416)). Refunds for a card ride that was paid later from the balance. They go back to what paid it | R24, R30 | – |
| ~~N23~~ | **Done 2026-12-30** ([driver FSD DRV-BR-19](../03-fsd/06-driver.md)). `ShiftEnded` on the device stream when the server takes a driver offline, with the reason | D09, D11 | – |

N6 and N7 are small and affect money, so they should come first. N8 is a rule the apps cannot follow: it needs either
the feature or a decision.

## 4. States every core screen is drawn with

| State | Applies to | What it shows |
|---|---|---|
| Loading | All | The layout with placeholders, after 300 ms; never a full-screen spinner |
| Offline | All | A banner with the time of the last update; actions that need the server say so |
| Error | All that call the server | What happened, whether money moved, what to do |
| Large text (200 %) | All | Main button pinned, the rest scrolls |
| Location not shared | R04, R06, D10 | Rider: the map opens on the last or rough area, with Android's location button; the pickup can be set by hand. Driver: why it is needed, and a button to settings |
| Fewer cars nearby | R07 | The type stays bookable, marked "few cars nearby" |
| Surge | R07, D15 | The extra in ringgit |
| Fare as a range | R07 | "RM 14 to RM 17, never more than RM 17" |
| Carried fee or voucher | R07, R18 | Its own line in the fare |
| Quote expired | R07 | The new price, confirmed again before booking |
| Balance blocks booking | R07 | The amount, and a button to pay |
| Wrong or expired code | R02, D02 | What is left to try, and when a new code can be sent |
| Trip restored | R09, R11 to R13, D18 to D21 | The right screen, straight away |
| Driver cancelled | R11, R12 | "Finding you another driver. You are not charged" |
| Offer taken or timed out | D15 | One line, no penalty, back to waiting |
| Moved offline by the server | D11 | Why, and one button to go online again |
| Action waiting to send | D18, D19, D21 | "Sending…", and the trip continues |
| Not at the pickup yet | D18 | How far away they still are |
| Pickup refused | R06 | Outside the service area, or a place where pickups are not allowed: nothing is charged, and where to go instead |
| No-show | R12 | The driver waited and left; the fee, and how it is paid |
| Rider cancelled | D18, D19 | The trip is off, and the fee the driver gets, if any |
| Fare finalising | R18, D23 | The upfront fare, or estimated earnings, marked "finalising" |

Pickup refused, No-show and Rider cancelled were added on 2026-12-20, while drawing the flow map.

**Screens the core flow leads to** (M1), approved on 2026-12-20:

| Screen | States besides the normal one |
|---|---|
| Account menu, R20 | Something is owed; confirm signing out |
| Payment methods, R21 | Cash only; checking the card after the provider's page; card not saved; too many attempts; confirm removing a card |
| Balance to pay, R22 | Only a carried cancellation fee, which does not stop booking; paying; declined, with nothing charged; paid; no card yet |
| Update required, R27 | Play Store cannot open. On a trip there is one line on R13 instead: the update waits for the trip to end |
| Account menu, D27 | Signing out while online goes offline first. The trip screens have no menu, so nobody can sign out during a trip |
| Update, or signed out from elsewhere, D30 | Update; on a trip, one line on D21 instead. Signed out because the account is in use on another phone, also with a trip still open; open in two places, with "Use this phone" |

**Safety screens** (M2), drawn and approved by the owner on 2026-12-30:

| Screen | States besides the normal one |
|---|---|
| Safety, R15 | Sharing on; alerting our team; team alerted; no connection. On R13, a red strip while an alert is open |
| Report and block, R19 | What happened; in your words; sent; confirm the block |
| Trip help, R24 (safety part) | Lost something, sent. Reached from R18, and from R20 for the last trip. Refunds join it with rider money |
| Ride check, R29 | Car stopped; another road; time is up |
| Emergency, D24 | Team alerted; no connection. On D36, the Safety button says "Go alerted" |
| Ride check and report, D32 | Stopped; time is up; as a notification behind another app; what happened, in your words, sent. Reached from D23, and from D27 for the last trip |
| Shared trip (web page) | On the way; ended |

**Driver money screens** (M2), drawn on 2026-12-30 and approved by the owner the same day:

| Screen | States besides the normal one |
|---|---|
| Earnings, D25 | Week; mostly cash; no trips yet |
| Balance, D26 | You owe Go; no bank account; money came back from the bank |
| Statements, D33 | A period that still runs |
| Pay what you owe, D34 | Another amount; checking; no answer after a minute; paid; not paid |
| Bank account, D35 | Choose the bank; the code; saved, with the time payouts start; the name does not match; the bank does not know the number |
| Way in | A row in the menu, D27; "Pay Go first, then go online" on D10 |

**Driver sign-up and work screens** (M2), drawn on 2026-12-30 and approved by the owner the same day:

| Screen | States besides the normal one |
|---|---|
| Sign-up steps, D04 | One paper sent back; being checked |
| About you, D05 | – |
| Your car, D06 | The plate is on another account |
| A paper, D07 | Check the photo; it has run out |
| Lesson and terms, D08 | A question; the terms in short, with the whole text behind them. The words are examples: legal writes the real ones |
| Stopped, D09 | A paper ran out; stopped by our team; not accepted |
| Car and cash, D12 | – |
| Cannot go online, D13 | Insurance ran out; hours for the day. Owing money is on D10 |
| Where it is busy, D14 | – |
| Papers and cars, D28 | A paper that ends soon, and one being checked, in the normal frame |
| Service types, D31 | With switches |

**Rider money screens** (M2), drawn on 2026-12-30 and approved by the owner the same day:

| Screen | States besides the normal one |
|---|---|
| Receipt, R23 | With a refund. The list "Your rides" is drawn for M3 |
| Trip help, R24 (refunds) | What went wrong; in your words; money back at once; a person looks at it |
| Refund, R30 | Being checked; on its way; as a voucher; to your bank; no refund |
| Vouchers, R31 | None |
| Pay a balance, R32 | Checking; paid; not paid |
| Bank account for refunds, R33 | The code; saved, with the holder's name; account not found |
| Ways in | R18, R22, and rows in the menu, R20 |

## 5. Requirements without a screen

| Requirement | Why |
|---|---|
| RID-FR-06, RID-FR-28, DRV-FR-13, DRV-FR-14, SVC-FR-10, SAF-FR-10, SAF-FR-11 | Priority is Later |
| SVC-FR-01, SVC-FR-07, SVC-FR-09, SVC-FR-11 | Server rules; the screens show their result |
