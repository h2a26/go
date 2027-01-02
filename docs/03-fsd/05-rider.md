# FSD — Rider App (`RID`)

| | |
|---|---|
| Status | Draft |
| Owner services | `rider-bff` (orchestration), `identity`, `maps`, `pricing`, `trip`, `payments`, `trust-safety`, `notification` |
| Related | [Business scope](../00-business/business-scope.md) §3.1, [flow rules §1](../02-hla/flow-rules.md#1-booking-quote-to-driver), ADR-0006, ADR-0013, REG-03 |

## 1. Main journey

```mermaid
flowchart LR
  A["Open app<br/>nearby cars"] --> B["Where to?<br/>search or saved place"]
  B --> C["Confirm pickup<br/>suggested pickup point"]
  C --> D["Choose tier<br/>upfront fare, ETA, surge"]
  D --> E["Book<br/>payment method, promo"]
  E --> F["Searching"]
  F --> G["Driver assigned<br/>photo, plate, ETA, call/chat"]
  G --> H["Driver arrived<br/>waiting timer"]
  H --> I["On trip<br/>live map, share, SOS"]
  I --> J["Trip ends<br/>fare, rating, receipt"]
```

## 2. Functional requirements

### Account
| ID | Requirement | Priority |
|---|---|---|
| RID-FR-01 | Sign up / sign in with Malaysian phone number + OTP (WhatsApp or SMS) | MVP |
| RID-FR-02 | Profile: name (required), email (optional, for receipts), emergency contacts (up to 3) | MVP |
| RID-FR-03 | Consent capture: terms, privacy notice (versioned); marketing opt-in separate and off by default [REG-03] | MVP |
| RID-FR-04 | Languages: Bahasa Malaysia, English, Chinese (Simplified); Tamil later | MVP |
| RID-FR-05 | Account deletion request in-app; data removed after `RID-P-01` except what law requires us to keep [REG-03] | MVP |
| RID-FR-06 | Download my data | Later |

### Search and pickup
| ID | Requirement | Priority |
|---|---|---|
| RID-FR-07 | Home map shows approximate nearby cars by tier (cached viewport snapshot, ADR-0006); refreshed every 5 s for the first minute the map is in front, then every 15 s, with car movement animated between refreshes; no refresh in the background or while the booking sheet is open | MVP |
| RID-FR-08 | Destination search: autocomplete, saved places (Home, Work, up to 10 custom), recent places | MVP |
| RID-FR-09 | Pickup defaults to current location, snapped to the nearest **pickup point** when one is within `RID-P-02`; rider can move the pin | MVP |
| RID-FR-10 | Pickup points show names and instructions (e.g. "Lobby B, Block C guardhouse") | MVP |
| RID-FR-11 | Note to driver (max 100 characters) | MVP |
| RID-FR-12 | Restricted zones (no pickup) explain why and suggest the nearest allowed point | MVP |

### Quote and booking
| ID | Requirement | Priority |
|---|---|---|
| RID-FR-13 | Show all available tiers with upfront fare (or range), pickup ETA, trip ETA; surge clearly shown (PRC-BR-07) | MVP |
| RID-FR-14 | Apply a promo code or an auto-applied promo; show the discount line | MVP |
| RID-FR-15 | Choose payment method per trip; default remembered | MVP |
| RID-FR-16 | Booking is idempotent (double tap or retry never creates two trips) | MVP |
| RID-FR-17 | Searching screen with cancel; on `NO_DRIVER_FOUND` offer retry or another tier | MVP |

### During the trip
| ID | Requirement | Priority |
|---|---|---|
| RID-FR-18 | Assigned screen: driver first name, photo, rating, vehicle plate/model/colour, live position, pickup ETA | MVP |
| RID-FR-19 | Masked call and in-app chat with the driver until `RID-P-03` after trip end | MVP |
| RID-FR-20 | Live trip map with route and ETA; share trip link; SOS ([Safety](07-safety.md)) | MVP |
| RID-FR-21 | Change destination with re-quote and confirmation (TRP-FR-06) | MVP |
| RID-FR-22 | Cancellation with reason and clear fee notice before confirming (TRP-BR-01..04) | MVP |

### After the trip
| ID | Requirement | Priority |
|---|---|---|
| RID-FR-23 | Fare breakdown, rating (1–5 + tags + comment), report an issue | MVP |
| RID-FR-24 | Receipt in app and by email; e-invoice request (PAY-BR-12) | MVP |
| RID-FR-25 | Trip history with receipts and help per trip | MVP |
| RID-FR-26 | Lost item report → masked contact with driver ([Safety](07-safety.md)) | MVP |
| RID-FR-27 | See outstanding balance and carried fees; settle a blocking balance (PAY-BR-05, PAY-BR-13) | MVP |
| RID-FR-29 | Request a refund from the trip's help page with a reason; see the fare-review result and refund status (PAY-BR-14) | MVP |
| RID-FR-28 | Tips | Later |

## 3. Business rules

| ID | Rule |
|---|---|
| RID-BR-01 | One active trip per rider. |
| RID-BR-02 | Nearby cars on the home map are approximate (jittered) and never show driver identity. |
| RID-BR-03 | Driver phone number is never shown; contact only through masked call/chat. |
| RID-BR-04 | Promo and fare shown at booking are exactly what is charged unless the rider changes the trip (PRC-BR-01/02). |
| RID-BR-05 | Riders under 18 may not hold accounts (terms); enforcement approach to be decided with Legal. |
| RID-BR-06 | **The list of rides** (RID-FR-25) has the rides that were completed, and those that ended after a driver had taken them. A search that found nobody, or was cancelled before a driver took it, was no ride. Newest first. |

## 4. Parameters

| ID | Name | Default |
|---|---|---|
| RID-P-01 | Account deletion grace period | 30 days |
| RID-P-02 | Snap-to-pickup-point distance | 80 m |
| RID-P-03 | Masked contact availability after trip | 1 h |

## 5. Screens and states the app must handle
Offline/poor network banner; HTTP/3 → HTTP/2 fallback is invisible; resuming a trip after app kill (state from
`Sync()`); location permission denied (manual pin only); forced upgrade (ADR-0006); payment action required (3-D Secure);
blocking outstanding balance; carried cancellation fee line on the quote and receipt.

## 6. Open questions
1. Do we support booking for someone else at launch? (affects contact and safety rules)
2. Accessibility requirements (screen readers, larger text) — target WCAG level for the apps.
