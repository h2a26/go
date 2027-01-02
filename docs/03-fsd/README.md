# Functional Specification (FSD)

| | |
|---|---|
| Status | Draft — business-rule defaults are **proposals for Product, Ops, Finance and Legal to confirm** |
| Last updated | 2027-01-02 |
| Inputs | [Business scope](../00-business/business-scope.md), [regulatory register](../00-business/regulatory-register.md), [HLA](../02-hla/README.md) |

The FSD says **what** the product does and the rules it follows. **How** each service implements it belongs in the
TSDs (Phase 4).

## Documents

| Doc | Prefix | Owner services |
|---|---|---|
| [Trip lifecycle](01-trip-lifecycle.md) | `TRP` | trip |
| [Pricing](02-pricing.md) | `PRC` | pricing, maps |
| [Dispatch](03-dispatch.md) | `DSP` | dispatch, location |
| [Payments and earnings](04-payments.md) | `PAY` | payments, ledger |
| [Rider app](05-rider.md) | `RID` | rider-bff, identity, trip, pricing, payments, maps |
| [Driver app and supply](06-driver.md) | `DRV` | driver-bff, driver-supply, dispatch, payments |
| [Safety and trust](07-safety.md) | `SAF` | trust-safety, trip (notification later) |
| [Ops console](08-ops-console.md) | `OPS` | ops-bff and every domain service |
| [Service types](09-service-types.md) | `SVC` | pricing, driver-supply, dispatch, BFFs |

## State of the requirements

Each requirement marked MVP, read against the code of the backend and the Android apps on 2027-01-01. 65 of 109 are built.
This is the one list of what is missing; how it is built is in the TSDs, and the order of work in
[status](../06-delivery/status.md).

| Area | Built | Partly | Not built |
|---|---|---|---|
| Trip | 8 | – | 2: TRP-FR-06 change of destination · TRP-FR-09 ratings |
| Pricing | 8 | 1: PRC-FR-06 tolls are calculated, but there is no toll list | – |
| Dispatch | 5 | 1: DSP-FR-02 without zone rules (the airport queue, DSP-FR-07, waits for a concession) | – |
| Payments | 10 | 2: PAY-FR-06 no earnings per trip · PAY-FR-09 no receipt by email, no e-invoice | – |
| Rider | 14 | 6: RID-FR-02 name only · RID-FR-09 no snapping to a pickup point · RID-FR-18 no photo or rating of the driver · RID-FR-23 no rating · RID-FR-24 no email or e-invoice · RID-FR-26 no call to the driver | 7: RID-FR-03 consents · RID-FR-04 languages · RID-FR-05 deleting the account · RID-FR-10 pickup points · RID-FR-12 no-pickup zones · RID-FR-19 calls and chat · RID-FR-21 change of destination |
| Driver | 6 | 6: DRV-FR-02 no automatic checks · DRV-FR-07 no calls or chat · DRV-FR-08 no "rider didn't pay" · DRV-FR-09 no earnings per trip · DRV-FR-10 reminders need push · DRV-FR-15 no appeal against a recovery | 1: DRV-FR-11 ratings |
| Safety | 3 | 4: SAF-FR-01 no photo or rating · SAF-FR-03 nothing sent to emergency contacts · SAF-FR-08 no block after 1 star · SAF-FR-09 no masked call | 2: SAF-FR-02 trip PIN · SAF-FR-06 masked calls and chat |
| Ops console | 3 | 5: OPS-FR-03 no trace replay or payments in the trip view · OPS-FR-05 no automatic results · OPS-FR-06 drivers only · OPS-FR-08 no map editor or promos · OPS-FR-09 surge only | 5: OPS-FR-01 search · OPS-FR-02 showing personal data · OPS-FR-10 messages to drivers · OPS-FR-12 audit viewer · OPS-FR-13 reports |
| Service types | 8 | 2: SVC-FR-04 ops cannot add a model · SVC-FR-09 no notice before a type is taken away | – |
| **Sum** | **65** | **27** | **17** |

The ops console is an API without screens. Card payments, bank, SMS, push, face and paper checks are stand-ins.

## Conventions

- **`XXX-FR-nn`** functional requirement. **Priority:** `MVP` (launch) or `Later`.
- **`XXX-BR-nn`** business rule: a decision with a number or policy behind it.
- **`XXX-P-nn`** configurable parameter. Every parameter has a default and a **scope**: global, per city, per tier,
  or per zone. Parameters change through the ops console with versioning and approval ([OPS](08-ops-console.md)),
  never by deploy.
- Money in **MYR**, stored and calculated in **sen** (integer). Rounding: final rider-facing fare rounded to the
  nearest **RM 0.10**; driver earnings and ledger keep sen precision (ADR-0012).
- Times are **server time** (Asia/Kuala_Lumpur for display). Apps never decide expiry from the device clock.
- Every rider- or driver-visible amount must be reproducible from stored inputs (NFR §3 invariant 5).
- `[REG-nn]` marks a rule that depends on a [regulatory item](../00-business/regulatory-register.md) and may change
  after legal review.

## Illustrative numbers

All money amounts and thresholds in these documents are **placeholders for modelling and testing**, not pricing or
policy decisions. They exist so that rules can be tested end to end. Product and Finance own the real values.

## Cross-document decisions made in this FSD

| Topic | Decision | Doc |
|---|---|---|
| Fare-pending state | Trip may stay `COMPLETED_PENDING_FARE` up to 15 min; then the upfront fare is charged and the trip flagged | [TRP](01-trip-lifecycle.md) |
| Offer countdown | Driver gets 15 s **from delivery**, hard cap 20 s from creation | [DSP](03-dispatch.md) |
| Upfront fare guarantee | Rider pays the quote unless the rider changes the trip; drivers are topped up when traffic makes trips much longer | [PRC](02-pricing.md) |
| Cash commission debt | Drivers may owe up to a limit; above it they settle before going online | [PAY](04-payments.md) |
| Plus before ratings | As Just Go, except its fare and its cars; refactored when ratings are built (owner, 2027-01-01) | [SVC S5](09-service-types.md) |
| Service types are configuration | Names, rules, fares, model lists, the registry of types and the switch-off policy change without a release; only behaviour classes are code (owner, 2026-12-15) | [SVC](09-service-types.md) |
| Switching off a service type | Drivers may switch off any type they hold, Just Go included, unless ops lock it per city (owner, 2026-12-15) | [SVC](09-service-types.md) |
| Free waiting at the pickup | 3 minutes everywhere, airports included. The business can change it, also for one city, type or zone; trips already booked keep their rules (owner, 2027-01-02) | [TRP](01-trip-lifecycle.md) |
| Re-dispatch after driver cancel | Trip goes back to searching with priority; rider is not charged | [TRP](01-trip-lifecycle.md) |

## Open questions for the owner (all FSDs)

Collected 2026-12-15 from each FSD's open-questions section; each FSD stays the place where the answer is recorded.

| # | Question | Decides | Doc |
|---|---|---|---|
| TRP-1 | Cancellation fees by service type, and any platform share | Finance | [TRP §7](01-trip-lifecycle.md) |
| TRP-2 | Airports: a longer no-show wait; paid parking [REG-14] | Ops | [TRP §7](01-trip-lifecycle.md) |
| PRC-1 | Real fare tables, commission and booking fee per type and city | Finance, Product | [PRC §7](02-pricing.md) |
| PRC-2 | Surge caps or fare disclosure required? [REG-10] | Legal | [PRC §7](02-pricing.md) |
| PRC-3 | SST on booking fee and commission [REG-09] | Legal, Finance | [PRC §7](02-pricing.md) |
| PRC-4 | Toll-rate data source and update process | Ops | [PRC §7](02-pricing.md) |
| DSP-1 | Should acceptance rate ever affect dispatch priority? | Product | [DSP §8](03-dispatch.md) |
| DSP-2 | Airport concession rules and queue design [REG-14] | Ops, Legal | [DSP §8](03-dispatch.md) |
| PAY-1 | Which PSP, and e-wallet auto-debit; the collection-agent model (PAY-BR-20) is proposed, counsel to confirm [REG-05] | Finance, Legal | [PAY §6](04-payments.md) |
| PAY-2 | Payout rail, timing and cost per payout (no longer blocks design: rails are adapters, ADR-0021) | Finance | [PAY §6](04-payments.md) |
| PAY-4 | Is a refund voucher outside e-money rules? [REG-04] | Legal | [PAY §6](04-payments.md) |
| RID-1 | Booking for someone else at launch? | Product | [RID §6](05-rider.md) |
| RID-2 | Accessibility target (WCAG level) for the apps | Product | [RID §6](05-rider.md) |
| DRV-1 | Vehicle age and inspection rules [REG-02] (same as SVC S3) | Legal | [DRV §6](06-driver.md), [SVC §6](09-service-types.md) |
| DRV-2 | In-app training: regulation or our policy? [REG-01] | Legal | [DRV §6](06-driver.md) |
| DRV-3 | Fleet operators (one owner, many drivers) at launch? | Product | [DRV §6](06-driver.md) |
| SAF-3 | Insurance cover for riders during trips | Product, Legal | [SAF §5](07-safety.md) |
| SAF-4 | Routine retention of chat, call metadata and traces no case needs [REG-03] | Legal | [SAF §5](07-safety.md) |
| OPS-1 | Ticketing: build in the console or integrate a helpdesk? | Ops | [OPS §5](08-ops-console.md) |
| OPS-2 | Outsourced support: separate roles and stricter PII reveal? | Ops | [OPS §5](08-ops-console.md) |
| SVC-S3 | Vehicle age limits (placeholders 14 / 14 / 10 years) [REG-02] | Counsel | [SVC §6](09-service-types.md) |

PAY-1 and PAY-2 block only the real rails: the payment engine is built on simulated ones (ADR-0021).
