# FSD — Payments and Earnings (`PAY`)

| | |
|---|---|
| Status | Draft — depends on PSP choice and REG-04, REG-05, REG-06, REG-08, REG-09 |
| Owner services | `payments`, `ledger` |
| Related | ADR-0008, ADR-0012, [Flow 2](../02-hla/flows/02-trip-to-payout.md), [Pricing](02-pricing.md) |

## 1. Payment methods

| Method | Use | Pre-auth | MVP |
|---|---|---|---|
| Cash | Rider pays driver at the end | — | Yes |
| Card (Visa, Mastercard; others per PSP) | Saved via PSP tokenisation with 3-D Secure on add | Yes | Yes |
| E-wallets with tokenised auto-debit (per PSP support) | Saved method | If supported | Yes, where PSP supports it |
| FPX / DuitNow QR | Settle unpaid balances; drivers settle commission debt | — | Yes |
| Corporate billing | Invoiced monthly | — | Later |
| Stored-value wallet | **Not offered** [REG-04] | — | No |

Each method carries capability flags (`supports_preauth`, `supports_recurring`, `supports_refund`) from the PSP adapter;
rules below check flags, not method names.

## 2. Functional requirements

| ID | Requirement | Priority |
|---|---|---|
| PAY-FR-01 | Add, list, remove payment methods; card data never touches our servers (PSP tokens only) | MVP |
| PAY-FR-02 | Pre-authorise cashless trips at booking for `PAY-P-01` × upfront total, in parallel with dispatch | MVP |
| PAY-FR-03 | Capture the final amount after `FareFinalized`; if final > authorised, capture the authorised amount and charge the difference | MVP |
| PAY-FR-04 | Retry failed captures on schedule `PAY-P-02`; then create an unpaid balance | MVP |
| PAY-FR-05 | Refunds (full/partial) requested by the rider in-app per trip or by ops, reviewed per PAY-BR-14..16, paid to the original method ([OPS](08-ops-console.md) role limits) | MVP |
| PAY-FR-06 | Driver earnings per trip, day and week, with full breakdown (fare, surge, tolls, waiting, top-ups, commission, deductions) | MVP |
| PAY-FR-07 | Automatic daily payouts to a verified bank account | MVP |
| PAY-FR-08 | Drivers settle commission debt in-app via FPX/DuitNow | MVP |
| PAY-FR-09 | Receipts by email/in-app; e-invoices per REG-08 | MVP |
| PAY-FR-10 | Daily reconciliation of PSP settlement and bank payouts against the ledger; breaks become ops tickets | MVP |
| PAY-FR-11 | Chargeback handling with an auto-generated evidence pack (trip trace, timestamps, receipt) | MVP |
| PAY-FR-12 | Tips (100% to driver) | Later |
| PAY-FR-13 | Instant cash-out for drivers | Later |

## 3. Business rules

| ID | Rule |
|---|---|
| PAY-BR-01 | A trip completes regardless of payment state. Payment status (`PENDING`, `AUTHORIZED`, `CAPTURED`, `FAILED`, `UNPAID`, `CASH`, `REFUNDED`) is tracked separately. |
| PAY-BR-02 | Pre-auth failure before pickup: rider is asked to switch method (another card or cash) within 2 min; otherwise the trip is cancelled free of charge and the driver is compensated with the cancellation fee from the platform. |
| PAY-BR-03 | A rider is charged **at most once** per trip; every PSP call uses an idempotency key derived from `trip_id` (NFR §3 invariant 4). |
| PAY-BR-04 | Driver earnings for cashless trips are credited at trip completion regardless of capture success; failed captures are platform risk, not driver risk. |
| PAY-BR-05 | A rider with a **blocking** outstanding balance cannot book until it is settled (card, FPX or DuitNow). Blocking = a failed charge after the `PAY-P-02` retries, or carried fees above `PAY-P-08` (PAY-BR-13). |
| PAY-BR-06 | Refunds never exceed what the rider actually paid for the trip (platform-funded promo is not refunded as money). Cashless trips: back to the original payment method (the PSP sets the timing, typically a few business days). Cash trips: DuitNow transfer to the rider's bank account, or a credit applied to the rider's next trip (credit treatment subject to REG-04). |
| PAY-BR-07 | Payout = `driver_payable` − `driver_commission_receivable` (netting first). Paid daily if ≥ `PAY-P-03`. |
| PAY-BR-08 | Changing payout bank account needs step-up verification, name match with the driver's identity, and a `PAY-P-04` cool-off before the next payout. |
| PAY-BR-09 | **Cash commission debt:** a driver may owe up to `PAY-P-05`. Above it, cash trips stop being offered (DSP-BR-08). If debt stays above the limit for `PAY-P-06`, the driver cannot go online until settled. Structured as debt repayment, not stored value. [REG-04] |
| PAY-BR-10 | Statutory deductions for drivers (if any) are configurable lines in the payout calculation and shown on statements. [REG-06] |
| PAY-BR-11 | Earnings statements weekly and monthly, downloadable as PDF. [REG-06] |
| PAY-BR-13 | **Cash-rider cancellation and no-show fees are carried to the next trip** (the model Grab uses in Malaysia). The fee is credited to the cancelled driver at once (TRP-BR-03/06); the rider is not blocked. The rider's next quote shows a separate "previous cancellation fee" line (not surged, not discounted, no commission), and the next completed trip collects it: added to the card charge, or collected in cash by the next driver for the platform. If carried fees exceed `PAY-P-08`, they become blocking (PAY-BR-05). Cashless riders are charged at cancellation; a failed charge follows PAY-FR-04. |
| PAY-BR-14 | **Refund requests:** riders ask in-app from the trip's help page within `PAY-P-09`, choosing a reason. Fare complaints first get an automatic **fare review**: the fare is recomputed from stored inputs with the disputed item corrected (e.g. planned route instead of the detour, unplanned toll removed, waiting time from GPS). Differences up to `PAY-P-11` with supporting evidence are refunded automatically; everything else goes to an agent within OPS role limits. |
| PAY-BR-15 | **Who bears a refund** is set by the reason code. Driver-caused (unexplained detour, unplanned toll charged, false waiting or no-show, trip not ended on time, wrong cash amount collected): recovered from the driver's earnings, with notice, the evidence and an appeal path (DRV-BR-08); this applies even after payout, through netting against later earnings. Platform-caused (pricing, map or app error) and goodwill: platform expense. The driver is never charged for goodwill refunds. |
| PAY-BR-16 | Refunds are posted through payments and ledger only (OPS-FR-04); each one records reason code, liable party, requester, approver and evidence. |
| PAY-BR-17 | **Outstanding balances are not forgiven.** A rider's blocking balance keeps the account blocked until paid, however old. After `PAY-P-10` it is written off **in the accounts only** (bad-debt expense), and a later payment is booked as a recovery. A driver's commission debt is written off the same way only after the driver is deactivated; it stays payable if they return. No external collection agency at launch. |
| PAY-BR-12 | E-invoices: riders can request an individual e-invoice (with tax ID) within `PAY-P-07`; other rider receipts are handled per REG-08 (e.g. consolidated). Driver payout documents per REG-08. |

## 4. Parameters

| ID | Name | Default | Scope |
|---|---|---|---|
| PAY-P-01 | Pre-auth buffer over upfront total | 1.2× | global |
| PAY-P-02 | Capture retry schedule | immediately, +1 h, +24 h, +72 h | global |
| PAY-P-03 | Minimum payout | RM 10 | global |
| PAY-P-04 | Bank-change cool-off | 24 h | global |
| PAY-P-05 | Commission debt limit | RM 100 | per city |
| PAY-P-06 | Time above limit before online block | 3 days | per city |
| PAY-P-07 | Window to request an individual e-invoice | per REG-08 | global |
| PAY-P-08 | Carried-fee limit before booking is blocked | RM 20 | per city |
| PAY-P-09 | Window for a rider to request a refund | 30 days after the trip | global |
| PAY-P-10 | Age at which an unpaid balance is written off in the accounts | 90 days | global |
| PAY-P-11 | Automatic fare-review refund limit | RM 10 (≤ `OPS-P-01`) | per city |

## 5. Acceptance criteria (examples)
- **Given** a capture that fails three times, **then** the rider has an unpaid balance, cannot book, and the driver's earnings are unaffected.
- **Given** a cash rider who cancelled late (RM 5 fee), **then** they can book again at once, their next quote shows a RM 5 "previous cancellation fee" line, and the cancelled driver was credited at cancellation time.
- **Given** a fare complaint where the matched route was a 4 km unexplained detour, **then** the fare review refunds the difference automatically (if ≤ `PAY-P-11`) and recovers it from the driver, who is notified with the evidence.
- **Given** a goodwill refund, **then** the driver's earnings do not change.
- **Given** a driver with RM 120 commission debt, **then** cash trips are not offered to them; after 3 days unpaid they cannot go online.
- **Given** a replayed `FareFinalized` event, **then** no second capture or ledger posting happens.

## 6. Open questions
1. PSP selection: marketplace split vs. merchant-of-record model [REG-05]; e-wallet auto-debit coverage.
2. Payout rail and timing (DuitNow bulk via bank vs. PSP payouts) and cost per payout.
3. ~~Whether the platform absorbs failed captures fully or recovers via collections~~ — decided: PAY-BR-17 (blocked until paid; written off in the accounts after `PAY-P-10`; no collection agency at launch).
