# Functional Specification (FSD)

| | |
|---|---|
| Status | Draft — business-rule defaults are **proposals for Product, Ops, Finance and Legal to confirm** |
| Last updated | 2026-12-18 |
| Inputs | [Business scope](../00-business/business-scope.md), [regulatory register](../00-business/regulatory-register.md), [HLA](../02-hla/README.md) |

The FSD says **what** the product does and the rules it follows. **How** each service implements it belongs in the
TSDs (Phase 4).

## Documents

What is built is tracked in each TSD's implementation-status section (§12), not here; the last column summarises it
as of 2026-12-18 (backend on the local stack; the apps are at the Figma prototype stage).

| Doc | Prefix | Owner service(s) | Built locally (2026-12-18) |
|---|---|---|---|
| [Trip lifecycle](01-trip-lifecycle.md) | `TRP` | trip | Booking to completion, cancellations and fees, fare finalisation. Not: PIN check, ratings, destination change, trip history ([trip §12](../04-tsd/trip.md)) |
| [Pricing](02-pricing.md) | `PRC` | pricing, maps | Quotes, signing, surge, promos, final fare, carried fees, refund fare review and vouchers. Not: requote on change, promo approval ([pricing §12](../04-tsd/pricing.md)) |
| [Dispatch](03-dispatch.md) | `DSP` | dispatch, location | Sequential offers, matching, accept, mutual blocks from trust-safety. Not: zones and airport queue, batched matching ([dispatch §12](../04-tsd/dispatch.md)) |
| [Payments and earnings](04-payments.md) | `PAY` | payments, ledger | The whole engine on simulated rails (ADR-0021): card hold and capture, cash debt, refunds and vouchers, write-offs, the ledger of record with closes and Finance reports, payment instructions, settlement and three-way reconciliation, daily payouts with holds, bank-transfer refunds, statements, FPX/DuitNow checkout for debts, chargebacks. Not: real PSP, bank and payout rails, statement PDFs, e-invoices and tax (slice D) ([payments-ledger §12](../04-tsd/payments-ledger.md)) |
| [Rider app](05-rider.md) | `RID` | rider-bff, identity, trip, pricing, payments | Sign-in, service types, quotes, booking, tracking, cards, receipts, refunds and vouchers, paying what is owed, bank account, SOS, share links, reports and blocks. Not: places, history, profile ([BFF §12](../04-tsd/bffs.md)) |
| [Driver app and supply](06-driver.md) | `DRV` | driver-bff, driver-supply, dispatch, payments | Onboarding with ops review, liveness, online/offline, offers, service types. Not: uploads to S3, KYC vendor, appeals, quality feed ([driver-supply §12](../04-tsd/driver-supply.md)) |
| [Safety and trust](07-safety.md) | `SAF` | trust-safety, notification, trip | SOS and cases, evidence and retention, ride check, reports and blocks, integrity rules, cross-service fraud (T1–T5b). Not: chargeback signals (`ts-pay`), the lake's nightly jobs, SMS to contacts ([trust-safety](../04-tsd/trust-safety.md)) |
| [Ops console](08-ops-console.md) | `OPS` | ops-bff and every domain service | Document review, suspend and reactivate, parameters with four-eyes, audit, refund review, safety cases, Finance (ledger, reconciliation, payouts and holds, chargebacks). Not: search, PII reveal ([BFF §12](../04-tsd/bffs.md)) |
| [Service types](09-service-types.md) | `SVC` | pricing, driver-supply, dispatch, BFFs | Registry, catalog, rules, held types, weekly run, switch-off. Not: ratings feed, ops editing of models, notice on rule change, picture CDN ([driver-supply §12](../04-tsd/driver-supply.md)) |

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
| Service types are configuration | Names, rules, fares, model lists, the registry of types and the switch-off policy change without a release; only behaviour classes are code (owner, 2026-12-15) | [SVC](09-service-types.md) |
| Switching off a service type | Drivers may switch off any type they hold, Just Go included, unless ops lock it per city (owner, 2026-12-15) | [SVC](09-service-types.md) |
| Re-dispatch after driver cancel | Trip goes back to searching with priority; rider is not charged | [TRP](01-trip-lifecycle.md) |

## Open questions for the owner (all FSDs)

Collected 2026-12-15 from each FSD's open-questions section; each FSD stays the place where the answer is recorded.

| # | Question | Decides | Doc |
|---|---|---|---|
| TRP-1 | Cancellation fees by service type, and any platform share | Finance | [TRP §7](01-trip-lifecycle.md) |
| TRP-2 | Longer no-show wait and paid parking at airports [REG-14] | Ops | [TRP §7](01-trip-lifecycle.md) |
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
| SAF-1 | ~~24/7 safety staffing model~~ — decided 2026-12-16: hybrid (SAF-BR-12); partner not chosen | Ops | [SAF §5](07-safety.md) |
| SAF-2 | ~~Retention of case evidence~~ — decided 2026-12-16: 2 years after resolution, legal hold (SAF-BR-13); counsel to confirm [REG-03] | Legal | [SAF §5](07-safety.md) |
| SAF-3 | Insurance cover for riders during trips | Product, Legal | [SAF §5](07-safety.md) |
| SAF-4 | Routine retention of chat, call metadata and traces no case needs [REG-03] | Legal | [SAF §5](07-safety.md) |
| OPS-1 | Ticketing: build in the console or integrate a helpdesk? | Ops | [OPS §5](08-ops-console.md) |
| OPS-2 | Outsourced support: separate roles and stricter PII reveal? | Ops | [OPS §5](08-ops-console.md) |
| SVC-S3 | Vehicle age limits (placeholders 14 / 14 / 10 years) [REG-02] | Counsel | [SVC §6](09-service-types.md) |

SAF-1 and SAF-2, which shaped trust and safety, are decided. PAY-1 and PAY-2 no longer block payments phase 2: since
2026-12-17 (ADR-0021) it is built on simulated rails, and the vendors are chosen when real rails come.
