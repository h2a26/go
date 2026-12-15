# Functional Specification (FSD)

| | |
|---|---|
| Status | Draft — business-rule defaults are **proposals for Product, Ops, Finance and Legal to confirm** |
| Last updated | 2026-12-03 |
| Inputs | [Business scope](../00-business/business-scope.md), [regulatory register](../00-business/regulatory-register.md), [HLA](../02-hla/README.md) |

The FSD says **what** the product does and the rules it follows. **How** each service implements it belongs in the
TSDs (Phase 4).

## Documents

| Doc | Prefix | Owner service(s) |
|---|---|---|
| [Trip lifecycle](01-trip-lifecycle.md) | `TRP` | trip |
| [Pricing](02-pricing.md) | `PRC` | pricing, maps |
| [Dispatch](03-dispatch.md) | `DSP` | dispatch, location |
| [Payments and earnings](04-payments.md) | `PAY` | payments, ledger |
| [Rider app](05-rider.md) | `RID` | rider-bff, identity, trip, pricing, payments |
| [Driver app and supply](06-driver.md) | `DRV` | driver-bff, driver-supply, dispatch, payments |
| [Safety and trust](07-safety.md) | `SAF` | trust-safety, notification, trip |
| [Ops console](08-ops-console.md) | `OPS` | ops-bff and every domain service |
| [Service types](09-service-types.md) | `SVC` | pricing, driver-supply, dispatch, BFFs |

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
| Re-dispatch after driver cancel | Trip goes back to searching with priority; rider is not charged | [TRP](01-trip-lifecycle.md) |
