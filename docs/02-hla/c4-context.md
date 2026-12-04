# C4 Level 1 — System Context

The platform as one box: the people who use it and the external systems it depends on.

```mermaid
flowchart TB
  Rider(["Rider<br/>books and pays for rides"])
  Driver(["Driver<br/>accepts jobs, drives, gets paid"])
  Ops(["Ops / CS / Finance staff<br/>onboarding, disputes, config"])

  P["Ride-hailing platform<br/>AWS ap-southeast-5"]

  GMP["Google Maps Platform<br/>SDK tiles, Places"]
  OSM["OpenStreetMap / Geofabrik<br/>road data for Valhalla"]
  PSP["Payment gateway - PSP<br/>cards, FPX, DuitNow QR, e-wallets"]
  BANK["Bank / payout rail<br/>DuitNow bulk transfers"]
  MSG["SMS and WhatsApp providers<br/>OTP and alerts"]
  PUSH["FCM / APNs<br/>wake-up pushes"]
  CPAAS["CPaaS<br/>masked calls and chat"]
  KYC["KYC and liveness vendor<br/>document and selfie checks"]
  LHDN["LHDN MyInvois<br/>e-invoicing"]
  REGU["Regulator - APAD<br/>licensing and reporting"]
  IDP["Corporate IdP<br/>staff SSO"]

  Rider -- "rider app" --> P
  Driver -- "driver app" --> P
  Ops -- "ops console" --> P

  P -- "Places search; apps render tiles directly" --> GMP
  OSM -- "weekly extract" --> P
  P -- "charge, refund, settlement reports" --> PSP
  P -- "payout instructions, statements" --> BANK
  P -- "OTP and messages" --> MSG
  P -- "wake-up notifications" --> PUSH
  P -- "number masking" --> CPAAS
  P -- "verify documents, liveness" --> KYC
  P -- "submit e-invoices" --> LHDN
  P -- "compliance reports" --> REGU
  Ops -- "sign-in" --> IDP
```

## External dependencies

| System | Used for | Criticality | Degradation if down | Refs |
|---|---|---|---|---|
| Google Maps Platform | Tile rendering in apps; Places autocomplete/details | High for search | Saved/recent places, pickup-point DB, drop-a-pin | ADR-0002, NFR §1 |
| OSM / Geofabrik | Road graph for Valhalla | Low (weekly batch) | Keep current tile version | ADR-0002 |
| PSP | Card/e-wallet charges, refunds, settlement files | High for digital payments | Trips complete; capture retried by Temporal; cash offered | ADR-0008, ADR-0012 |
| Bank / payout rail | Driver payouts | Medium | Payouts delayed; ledger unaffected | ADR-0012 |
| SMS / WhatsApp | OTP, alerts | High for sign-in | Second provider failover; existing sessions unaffected | ADR-0013 |
| FCM / APNs | Wake-up when no live connection | Medium | Offers still delivered on reconnect via `Sync()` | ADR-0001 |
| CPaaS | Masked calls/chat | Medium | In-app chat only | — |
| KYC / liveness | Onboarding, periodic selfie checks | Medium | Onboarding queue grows; online drivers unaffected unless check due | ADR-0013, REG-02 |
| LHDN MyInvois | E-invoices | Low (async) | Submissions queued and retried | REG-08 |
| APAD | Reporting | Low (batch) | Reports regenerated from the lake | REG-01 |
| Corporate IdP | Staff SSO | Medium | Break-glass accounts, audited | ADR-0013 |

Every external system is reached through **one adapter in one service** (anti-corruption layer), so swapping a
vendor touches one place: Places → `maps`; PSP, bank, LHDN → `payments`; SMS/WhatsApp/FCM/APNs/CPaaS → `notification`
(except OTP sending, owned by `identity` through `notification`); KYC → `driver-supply`.
