# TSD — Payments and Ledger (`payments`, `ledger`)

| | |
|---|---|
| Status | Built, runs locally with stand-ins for the card provider, the payout rail and the bank (ADR-0021). No real provider is chosen (PAY open questions 1–2). What is missing: §12 |
| FSD | [Payments and earnings](../03-fsd/04-payments.md), [Pricing](../03-fsd/02-pricing.md) (fare lines), [Trip lifecycle](../03-fsd/01-trip-lifecycle.md) (fees) |
| ADRs | 0007, 0008, 0012, 0017 (callers), 0018 (parameters) |
| Stores | Aurora `ledger` cluster: schema `payments`, schema `ledger` (separate DB roles); Temporal namespace `payments` |

## 1. Responsibilities

| Service | Does | Does not |
|---|---|---|
| `payments` | Payment methods (PSP tokens), pre-auth, capture, refunds, chargebacks, rider unpaid balances, driver debt status, bank accounts, payouts, settlement import and reconciliation | Compute fares (pricing), hold balances (ledger), block trips directly (emits status events) |
| `ledger` | Chart of accounts, posting engine, balances, earnings, statements, day and month close, invariant checks | Talk to PSPs or banks, decide policy (debt limits, payouts) |

Neither service is on the booking path (context map rule 2). Both react to events; a PSP or ledger outage delays
money, never a trip.

## 2. API

### 2.1 `rh.payments.v1.PaymentsService` (gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `CreateSetupSession(owner, kind)` / `ConfirmMethod(session_id)` | rider-bff | PSP-hosted card entry with 3-D Secure; we receive a token only (PAY-FR-01). Calls `trust-safety.CheckRisk(ADD_CARD)` first: `STEP_UP` forces a 3-D Secure challenge, `DENY` refuses (SAF-BR-06) |
| `ListMethods` / `RemoveMethod` / `SetDefault` | rider-bff | One default per owner (PAY-BR-35), held by the index `one_default_method`. `SetDefault` and `RemoveMethod` lock the owner's active cards first, so two at once cannot leave two or none |
| `GetTripPayment(trip_id)` | rider-bff | Charge state, amounts, attempts, refunds; with trip's fare lines it is the in-app receipt (PAY-FR-09) |
| `CreateCheckout(owner, method, amount?, request_id)`, `GetCheckout(id)` | rider-bff, driver-bff | FPX or DuitNow QR for a rider's unpaid balance or a driver's debt (§5.15, PAY-FR-08) |
| `PayOutstanding(rider_id, request_id)` | rider-bff | The unpaid balance, taken from the saved card |
| `RequestRefund(trip_id, reason, amount?, note, request_id)` | rider-bff, ops-bff | Rider request within `PAY-P-09`, or agent-initiated; `reason` must be in the catalog `PAY-P-14`; idempotent by `request_id`; what happens next is in §5.9 |
| `ReviewRefund(refund_id, decision, liable_party, amount, destination)` | ops-bff | Agent decision within OPS role limits; four-eyes above `OPS-P-02`; `destination` must be allowed by `PAY-P-12` for the trip's method |
| `GetRefund(refund_id)` / `ListRefunds(filter)` | rider-bff (own trips), ops-bff (queue) | State, amount, destination, voucher id when issued, evidence refs (agents only) |
| `ListRefundReasons(audience)` | rider-bff | The active catalog `PAY-P-14` for the app's help page; the agent console does not read it yet |
| `GetOutstanding(rider_id)` | rider-bff | Carried fees and blocking balance (RID-FR-27) |
| `GetBankAccount` / `SetBankAccount(bank_code, account_number)` | driver-bff, rider-bff | §5.14: step-up token, rail name check, driver name match, cool-off (PAY-BR-08, 27) |
| `ListPayouts(driver_id or day)` | driver-bff (own), ops-bff (Finance) | §5.14: payouts and skips; a day's batch summary |
| `PlaceHold`, `RequestHoldRelease`, `ApproveHoldRelease`, `ListHolds` | ops-bff (Finance; `PlaceHold` also the safety lead) | §5.14: payout holds, release four-eyes (PAY-BR-29) |
| `ConvertRefundToBank(refund_id, rider_id)` | rider-bff (own) | §5.14: an unused, unexpired refund voucher paid out by bank transfer, once per refund (PAY-BR-31; `NO_BANK_ACCOUNT`, `VOUCHER_NOT_CONVERTIBLE`) |
| `ListChargebacks`, `GetChargeback`, `SubmitChargeback`, `AcceptChargeback` | ops-bff (Finance) | §5.15 |
| `ListInstructions`, `ListSettlementBatches`, `ListBreaks`, `ResolveBreak`, `RunReconciliation` | ops-bff (Finance) | §5.13|

A real provider will also call us (`/webhooks/…`, signature checked, WAF in front). The rule is fixed already: **amounts and
states are always read again from the provider**, never taken from the webhook. Not built: the stand-ins are asked by jobs.

### 2.2 `rh.ledger.v1.LedgerService` (gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `GetBalances(account_codes[])` | nobody yet | Balance-maintained accounts only |
| `GetDriverPosition(driver_id)` | payments, driver-bff | `payable`, `commission_receivable`, `net` |
| `GetEarnings(driver_id, from, to)` | driver-bff | Per day, with the lines (PAY-FR-06); per trip not built |
| `GetJournal(external_ref)` | ops-bff, tests | One journal with its lines |
| `ProposeAdjustment` / `ApproveAdjustment` / `RejectAdjustment` / `ListAdjustments` | ops-bff (Finance) | §5.12: manual journal or reversal, four-eyes between two Finance users |
| `GetTrialBalance(date)`, `GetStatements(from, to)`, `GetAccountHistory(code, from, to)` | ops-bff (Finance) | §5.12; `final` when every day asked for is closed |
| `ListDays(from, to)`, `ProposeMonthClose` / `ApproveMonthClose`, `ListMonths` | ops-bff (Finance) | §5.12; month close also needs a clean reconciliation (§5.13) |
| `LookupJournals(account, refs[])`, `ReportReconStatus(days[])` | payments | §5.13: the ledger leg of reconciliation, and the open breaks month close checks |
| `GetPayables(day)` | payments | §5.14: each driver's closing and current payable and receivable for a closed day (`DAY_NOT_CLOSED`) |
| `GetDriverStatement(driver, from, to)` | driver-bff | §5.14: statement as data (PAY-BR-11) |

`ErrorInfo.reason`: `UNBALANCED_TRANSACTION`, `UNKNOWN_ACCOUNT`, `INSUFFICIENT_BALANCE` (payout reservation),
`PSP_DECLINED`, `METHOD_NOT_CAPABLE`, `REFUND_EXCEEDS_CAPTURE`, `BANK_COOL_OFF`, `NAME_MISMATCH`, `ADJUSTMENT_NOT_FOUND`,
`ADJUSTMENT_DECIDED`, `SAME_STAFF`, `ALREADY_REVERSED`, `NOT_REVERSIBLE`, `MONTH_NOT_READY`, `MONTH_NOT_PROPOSED`,
`JOURNAL_NOT_FOUND`, `DAY_UNBALANCED` (the close only), `BREAK_NOT_FOUND`, `BREAK_RESOLVED`,
`ADJUSTMENT_REQUIRED`, `RECON_NOT_CURRENT`, `RECON_BREAKS_OPEN` (§5.13), `STEP_UP_REQUIRED`,
`ACCOUNT_NOT_FOUND`, `LEGAL_NAME_MISSING`, `HOLD_NOT_FOUND`, `HOLD_RELEASED`, `NO_BANK_ACCOUNT`, `DAY_NOT_CLOSED` (§5.14).

### 2.3 Provider adapters
The ports are Go interfaces; every mutating call carries an idempotency key. Rules ask the adapter what it can do (`Caps`),
never the name of the method (PAY FSD §1).

| Port | Where | Calls |
|---|---|---|
| `psp.PSP` | `internal/psp` | Card setup, `Authorise`, `Capture` (the rest of the hold is released), `Void`, `ChargeMIT` (a saved card), `Refund` |
| `psp.Checkouts`, `psp.Disputes` | `internal/psp` | Optional: hosted page for FPX and DuitNow; chargebacks (§5.15) |
| `rails.Settlements`, `rails.BankStatements`, `rails.PayoutRail` | `internal/rails` | Settlement batches, the bank's statement, payouts and the name check (§5.13, §5.14) |

Locally all of them are stand-ins (`devpsp`, `simbank`, `simrail`), which keep their data in tables of their own (`sim_…`,
`devrails_…`) and run only with `ENV=local`. One contract test suite per rail port (`rails/railtest`) is what a real adapter
has to pass.

**Routing (`PAY-P-15`)** maps city and kind of method to an adapter. A charge records its adapter and every later call goes
back to it, so a change of routing never strands a charge. A proposal that names an unknown adapter is refused. New charges
use the only adapter there is.

## 3. Data model

### 3.1 Schema `payments`

| Table | Holds | Rules |
|---|---|---|
| `payment_methods`, `setup_sessions` | The provider's token, brand, last four digits, 3-D Secure done; card entry under way | One default per rider; never a card number |
| `charges`, `charge_attempts` | One row per purpose: `TRIP` (hold and capture), `TRIP_DIFF`, `CANCEL_FEE`, `SETTLEMENT`, state, amounts, adapter; each try | Changes are conditional on the state |
| `rider_outstanding` | What a rider owes per trip: `CARRIED_FEE` (next trip) or `FAILED_CHARGE` (blocks), `OPEN → COLLECTING → SETTLED` or `WRITTEN_OFF` | One item per trip |
| `refunds`, `refund_transfers` | Reason, liable party, destination, the fare review, who decided; the bank transfer | One open refund per trip |
| `checkouts`, `chargebacks`, `dispute_cursor` | §5.15 | One open checkout per owner |
| `driver_debt_status` | Cash allowed, online blocked, since when | From the ledger only |
| `bank_accounts` | Number encrypted, with a blind index and the last four; holder; cool-off | One active per owner |
| `payout_batches`, `payouts`, `payout_holds`, `payout_cursor` | §5.14 | One payout per driver and day |
| `payment_instructions`, `settlement_batches`, `settlement_lines`, `bank_lines`, `bank_cursor`, `ledger_expectations`, `recon_breaks`, `recon_runs` | §5.13 | One instruction per idempotency key |
| `idempotency_keys` | Answers already given to the BFFs | Pruned by age |

### 3.2 Schema `ledger`

| Table | Holds | Rules |
|---|---|---|
| `accounts` | One row per account code, made when first posted to | The code must be in the chart (§5.12) |
| `journal_refs`, `journal_transactions`, `ledger_entries` | The books: one journal per `external_ref`, its lines | **Insert-only**, twice: a trigger refuses `UPDATE` and `DELETE`, and the service's role has no right to them. Debits = credits per journal is checked in Go and by a constraint trigger |
| `account_balances`, `account_balances_daily` | The balance now; the closing balance of each closed day | The second is insert-only |
| `receivable_items` | What each trip's rider still owes | May be below zero for a moment (§5.6) |
| `driver_earnings_daily` | Earnings per driver, day and kind of line | Built from the posted journal |
| `ledger_period`, `ledger_days`, `ledger_months` | Closed up to; totals per day; month close | §5.12 |
| `adjustments` | Manual journals and reversals, two people | §5.12 |
| `recon_status`, `recon_reported` | Open breaks per date, as payments reported them | §5.13 |

## 4. Events

Written through the outbox:

| Topic | Events |
|---|---|
| `payment.charge.lifecycle.v1` | `ChargeAuthorized`, `ChargeCaptured`, `ChargeFailed{stage}`, `ChargeVoided`, `Refunded`, `ItemWrittenOff`, `DriverDebtPaid`, `ChargebackOpened`, `ChargebackClosed` |
| `payment.payout.lifecycle.v1` | `PayoutRequested`, `PayoutSettled`, `PayoutFailed`, `PayoutReturned`, `RefundSent`, `RefundTransferSettled`, `RefundRedirected`, `BankAccountChanged` |
| `payment.settlement.v1` | `SettlementBatchReconciled`, `BankLineReconciled` |
| `payment.account.status.v1` | `RiderOutstandingChanged`, `DriverDebtStatusChanged` |
| `ledger.journal.posted.v1` | `JournalPosted`, keyed by the first driver of the journal, so one driver's changes stay in order |

- `ChargeCaptured.allocations` says which trips the money paid; `recovery` marks money for an item already written off.
- `Refunded` is written when the money is owed: after the provider's yes for a card, at approval for a voucher or a transfer.

Read:

| Group | From | For |
|---|---|---|
| `pay-trip` | trip | `TripRequested`: hold the money, mark carried fees as being collected. `FareFinalized`: collect. `TripCancelled`, also when no driver was found: let the hold go, charge the fee, give carried fees back. One group for all three, so a cancellation cannot overtake its own hold |
| `pay-debt` | ledger | §5.5 |
| `pay-risk` | trust-safety `RiskFlagged{HOLD_PAYOUT}` | §5.14 |
| `led-trip`, `led-pay`, `led-payout`, `led-settle`, `led-voucher` | trip, payments (three topics), pricing | Journals (§5.6, §5.12–5.15) |

All topics and who reads them: [system map](../02-hla/system-map.md#2-events).

Consumers of `payment.account.status.v1`: **trip** keeps a local `rider_payment_blocks` copy (from `blocked`) and rejects
`CreateTrip` with `UNPAID_BALANCE` (PAY-BR-05) without calling payments; **pricing** keeps the carried items per rider to
add the "previous cancellation fee" line to quotes (pricing TSD §5.1); **driver-supply** uses `DriverDebtStatusChanged` for
online eligibility (DRV-BR-01) and passes it on in `DriverStatusChanged.cash_allowed`, which dispatch filters on
(DSP-BR-08).

## 5. Key algorithms

### 5.1 Trip charge state machine
```mermaid
stateDiagram-v2
  [*] --> AUTHORIZING: TripRequested, cashless
  AUTHORIZING --> AUTHORIZED
  AUTHORIZING --> AUTH_FAILED: declined
  AUTHORIZED --> CAPTURED: FareFinalized
  AUTHORIZED --> RETRYING: declined
  AUTHORIZED --> VOIDED: cancelled without a fee, or nothing to pay
  AUTH_FAILED --> CAPTURED: FareFinalized, the card is charged without a hold
  AUTH_FAILED --> RETRYING: declined
  RETRYING --> CAPTURED
  RETRYING --> UNPAID: PAY-P-02 is used up
  UNPAID --> SETTLED: paid later from the balance
```
Every change is conditional on the state. Refunds, chargebacks and write-offs have rows of their own and do not change the
charge.

### 5.2 AuthoriseWorkflow (`auth-{trip_id}`)
Holds `PAY-P-01` × the upfront total (key `trip:{id}:auth`), while dispatch is already looking for a driver. A trip that
costs nothing after promo or voucher holds nothing. Declined: `ChargeFailed{AUTH}`, and the trip goes on; its fare is then
charged to the card at the end, and becomes an unpaid item if that fails too. Asking the rider for another method within two
minutes (PAY-BR-02) is not built.

### 5.3 CollectWorkflow (`capture-{trip_id}`, `cancel-{trip_id}`) — protects invariant 4
```
final <= 0:          let the hold go, VOIDED, done                                 // voucher or promo paid everything
final <= held:       Capture(final)                                                // the rest is released
final >  held:       Capture(held), then ChargeMIT(final - held) as TRIP_DIFF
no hold:             ChargeMIT(final)
declined:            again after each step of PAY-P-02 (Temporal timers), key trip:{id}:…:{attempt}
used up:             UNPAID, ChargeFailed{FINAL}, FAILED_CHARGE item, RiderOutstandingChanged{blocked}
```
- The workflow ID refuses duplicates and the provider's keys make a repeated call harmless, so a replayed `FareFinalized`
  charges once (PAY acceptance criterion 3). **No answer** is not a decline: the same call is repeated with the same key
  until there is one.
- A collection that finds the hold still being made waits for it.
- The driver's earnings were credited at `FareFinalized` (PAY-BR-04); a failed card only changes who owes whom.

### 5.4 Cancellation fees, carried fees and compensation
- **Cashless rider fee** (TRP-BR-03/06): `CANCEL_FEE` charge — capture from the hold if present, else `ChargeMIT`;
  failure after `PAY-P-02` → `FAILED_CHARGE` item, blocking (PAY-BR-05).
- **Cash rider fee → carried to the next trip** (PAY-BR-13). The ledger credits the cancelled driver at once (template
  below). Payments opens a `CARRIED_FEE` item and emits `RiderOutstandingChanged` with the carried list;
  `blocked = Σ carried > PAY-P-08 or any FAILED_CHARGE`.
- **Collection on the next trip:**
  1. Pricing adds the carried items to the quote as a separate line (pricing TSD §5.1); the signed snapshot lists the
     exact `trip_id`s being collected.
  2. `TripRequested` → items `COLLECTING` on the new trip (so they are not shown again in another quote).
  3. `FareFinalized` → cashless: included in the capture amount; cash: collected by the new driver for the platform,
     items → `SETTLED` at once. `TripCancelled`, also when no driver was found → items back to `OPEN`.
     **Cashless allocation:** each capture of the trip (`TRIP`, then `TRIP_DIFF`) pays the trip's `COLLECTING` items
     first, oldest first, each one only whole; what is left is allocated to the trip itself. `ChargeCaptured.allocations`
     lists them, so the ledger closes each earlier trip's receivable, and the items paid are `SETTLED` in the same
     transaction. If the schedule runs out (`UNPAID`), items not yet paid go back to `OPEN` and the `FAILED_CHARGE`
     item is what is left of the trip alone, so nothing is owed twice.
     **Refunds** of the trip are limited to what was paid for it, less its carried fees (those belong to the earlier
     trips).
- **Not built:** giving money back by itself when an item was closed meanwhile (the check `overpaid_receivable`, §5.8, finds
  it), and a driver's report that the rider did not pay (DRV-FR-08).
- Platform-paid compensation (PAY-BR-02 cancellation, fee payer `PLATFORM`): no charge; ledger template only.

### 5.5 Driver debt status (PAY-BR-09)
On `JournalPosted` touching `driver_payable:{d}` or `driver_commission_receivable:{d}`: `GetDriverPosition(d)` → `net_debt =
max(0, receivable − payable)`; `cash_allowed = net_debt ≤ PAY-P-05`; `over_limit_since` set when first above;
`online_blocked = now − over_limit_since ≥ PAY-P-06`. The job `debt-sweeper` looks again at drivers over the limit, because
time alone can block them. Emit `DriverDebtStatusChanged` only when a flag changes. An older position never replaces a newer
one.

### 5.6 Posting templates (ledger)
Templates are Go code in `internal/domain/postings`, versioned, Finance-reviewed (ADR-0012 change control). Each maps
pricing's `FareBreakdown` lines 1:1; the ledger never recalculates a price. With `F` = surged fare, `B` = booking
fee, `T` = tolls, `W` = waiting, `U` = top-up, `C` = commission, `P` = promo, `R` = rider total **excluding carried
fees** (those are already receivable from the earlier trip), `K` = carried fees, `Δ` = rounding:

| Event | Debit | Credit | `external_ref` |
|---|---|---|---|
| `FareFinalized`, cashless | `rider_receivable:{r}` R; `expense:promo` P; `expense:driver_topup` U | `driver_payable:{d}` F+T+W+U−C; `revenue:commission` C; `revenue:booking_fee` B; `revenue:rounding` Δ (either side) | `trip:{id}:completion` |
| `FareFinalized`, cash | `driver_commission_receivable:{d}` C+B; `expense:promo` P; `expense:driver_topup` U | `revenue:commission` C; `revenue:booking_fee` B; `driver_payable:{d}` P+U | `trip:{id}:completion` |
| `TripCancelled`, cashless rider fee X | `rider_receivable:{r}` X | `driver_payable:{d}` X−c; `revenue:cancellation` c | `trip:{id}:cancel-fee` |
| `TripCancelled`, platform-paid | `expense:driver_compensation` X | `driver_payable:{d}` X | `trip:{id}:compensation` |
| `ChargeCaptured` | `psp_clearing:{psp}` | `rider_receivable:{r}` | `charge:{id}:capture` |
| `SettlementPaid` (rider unpaid balance) | `psp_clearing:{psp}` | `rider_receivable:{r}` (oldest open items first) | `charge:{id}:settlement` |
| `SettlementPaid` (driver debt via FPX) | `psp_clearing:{psp}` | `driver_commission_receivable:{d}` | `charge:{id}:settlement` |
| `TripCancelled`, cash rider fee X (carried) | `rider_receivable:{r}` X | `driver_payable:{d}` X−c; `revenue:cancellation` c | `trip:{id}:cancel-fee` |
| Carried fee K collected on a cashless trip | — (inside the capture: `ChargeCaptured` credit is allocated to this trip's item and the carried items) | — | `charge:{id}:capture` |
| Carried fee K collected on a cash trip | `driver_commission_receivable:{d2}` K | `rider_receivable:{r}` K (carried items) | `trip:{id}:carried` |
| `Refunded`, liable `PLATFORM` (goodwill, platform error) | `expense:refunds` | `psp_clearing:{psp}`, or `refund_payable:{r}` for cash trips | `refund:{id}` |
| `Refunded`, liable `DRIVER` | `driver_payable:{d}` refund − c; `revenue:commission` c (commission on the refunded part) | `psp_clearing:{psp}`, or `refund_payable:{r}` for cash trips | `refund:{id}` |
| Cash-trip refund paid by bank transfer | `refund_payable:{r}` | `payout_clearing`, then `bank` on settlement | `refund:{id}:transfer` |
| `Refunded`, liable `GOODWILL` | `expense:goodwill` | `psp_clearing:{psp}`, or `refund_payable:{r}` for cash trips | `refund:{id}` |
| `VoucherIssued` without `parent_id` (refund as voucher, PAY-BR-18) | `refund_payable:{r}` | `voucher_liability:{refund}` | `voucher:{id}:issued` |
| `FareFinalized` with a voucher line V | cashless: `rider_receivable:{r}` R (already net of V) and `voucher_liability:{refund}` V; cash: `voucher_liability:{refund}` V, as promo | cashless unchanged; cash: `driver_payable:{d}` also V (the driver collected V less) | `trip:{id}:completion` |
| `VoucherExpired` | `voucher_liability:{refund}` (the amount left) | `revenue:voucher_breakage` (provisional; Finance decides, PAY FSD open question) | `voucher:{id}:expired` |
| Write-off after `PAY-P-10` (PAY-BR-17) | `expense:failed_capture` | `rider_receivable:{r}` | `trip:{id}:writeoff` |
| Payment received after write-off | `psp_clearing:{psp}` | `revenue:bad_debt_recovery` | `charge:{id}:recovery` |
| Driver debt write-off (deactivated driver) | `expense:driver_bad_debt` | `driver_commission_receivable:{d}` | `driver:{d}:writeoff:{date}` |
| PSP settlement | `bank:{acct}` net; `expense:psp_fees` fee | `psp_clearing:{psp}` gross | `settle:{psp}:{date}:{ref}` |
| Chargeback debited (§5.15) | `dispute_clearing:{psp}` amount; `expense:chargebacks` fee | `psp_clearing:{psp}` both | `cb:{id}:debit` |
| Chargeback won / lost | `psp_clearing:{psp}` / `expense:chargebacks` | `dispute_clearing:{psp}` | `cb:{id}:won` / `:lost` |
| Payout netting | `driver_payable:{d}` n | `driver_commission_receivable:{d}` n | `payout:{batch}:{d}:net` |
| Payout reserve / settled / failed | `driver_payable` / `payout_clearing` / `payout_clearing` | `payout_clearing` / `bank` / `driver_payable` | `payout:{batch}:{d}:{step}` |

Zone surcharges (e.g. airport) credit the payee account named in the zone config (`surcharge_payable:{zone}` or
`revenue:surcharge`). Cash rounding stays with the driver (they collect the rounded total). SST lines are added when
REG-09 is settled.

**Posting function** (one DB transaction; protects invariant 3):
```sql
INSERT INTO journal_refs (external_ref, txn_id) VALUES ($ref, $txn)
  ON CONFLICT (external_ref) DO NOTHING RETURNING txn_id;   -- no row → already posted: return existing, no-op
INSERT INTO journal_transactions ...;  INSERT INTO ledger_entries ... (all lines);
-- assert Σ debits = Σ credits in Go before the insert, and a DEFERRABLE constraint trigger re-checks per txn_id
SELECT ... FROM account_balances WHERE account_id = ANY($maintained) ORDER BY account_id FOR UPDATE;  -- no deadlocks
UPDATE account_balances SET balance_minor = balance_minor + delta, version = version + 1 ...;
UPDATE receivable_items ... ;  UPSERT driver_earnings_daily ... ;
INSERT INTO outbox ... JournalPosted;
COMMIT;
```
Accounts are created lazily (`INSERT ... ON CONFLICT (code) DO NOTHING`) from the template's account code pattern.

**Events from different topics arrive in any order.** `ChargeCaptured` (via `led-pay`) can be consumed before the
`FareFinalized` completion journal (via `led-trip`), because they come from different topics and consumer groups.
Postings therefore never assume a predecessor: `receivable_items` is upserted (a capture first creates the item with
a credit `open_minor`, and the completion journal then brings it to zero). The monitor alerts only on items that stay
negative for more than 1 h. Nothing is dropped or sent to the DLQ because of ordering.

`FareFinalized` carries everything the templates need: `FareBreakdown`, payment kind (cash or cashless), rider ID,
driver ID and PSP. The ledger never calls another service while posting.

### 5.7 Daily payout
Replaced by §5.14. The number stays free, so that older references do not change their meaning.

### 5.8 Checks of the books, and sweeps
Settlement and reconciliation are in §5.13. The ledger checks itself:

- `trial-balance` (every 5 min): all debits equal all credits (`rh_ledger_trial_balance_minor` must be 0).
- `ledger:invariants` (daily): debits = credits per Malaysian day; every balance equals the sum of its entries; no voucher
  or refund payable below zero and no trip paid more than it owed, both only when it lasts over an hour (events of different
  groups cross each other). Each violation is counted per check and logged by account code or trip, never with a person's
  details.

Payments picks up what was interrupted, each minute on one pod: `payments:settlement-sweep` finishes a payment of the unpaid
balance that was cut off between the card's answer and our booking (older than 5 min, same key); `payments:refund-sweep`
starts an approved card refund whose workflow never started; `payments:checkout-sweep` ends open checkouts.

### 5.9 Refunds (PAY-BR-06, 14–16)
```mermaid
flowchart LR
  RQ["RequestRefund<br/>rider or agent"] --> FR{"fare complaint?"}
  FR -->|yes| RV["fare review: pricing.FinalizeFare<br/>replayed with the disputed item corrected"]
  FR -->|no| AG["agent queue"]
  RV --> AUTO{"difference ≤ PAY-P-11<br/>and evidence clear?"}
  AUTO -->|yes| AP["approved automatically<br/>liable party from reason code"]
  AUTO -->|no| AG
  AG --> DEC["ReviewRefund<br/>within OPS limits"]
  DEC --> AP
  AP --> PAYO["pay out: original method,<br/>bank transfer or next-trip credit"]
  PAYO --> LED["Refunded event<br/>ledger posting"]
  AP -.-> DRV["not built: tell the driver,<br/>appeal"]
```
- **Inputs:** `trip.GetTrip` gives the snapshot, actuals, flags (`LOW_MATCH_CONFIDENCE`, `UNPLANNED_TOLL`) and the
  payment method; the parameter set gives the window, limits and destinations, and its version is stored on the row.
- **Fare review** (reasons whose `fare_review` is not `NONE`) reads `trip.GetFareInputs` and calls `pricing.ReviewFare`,
  which replays the `FinalizeFare` computation with the stored snapshot and actuals and the original parameter versions,
  changing only the disputed input, and writes nothing. It is approved automatically, with the reason's liable party and the
  default destination, only when all hold: the replay reproduces the trip's final total, the correction has evidence, the
  difference is positive, at most `PAY-P-11` for the trip's city and at most what is refundable. Otherwise the refund waits
  for an agent with the review stored as a suggestion (no automatic rejection). A trip without stored inputs (finalised
  before they were kept, or `FALLBACK`) goes to an agent. The commission share is the replay's commission difference.
  Corrections: planned-route distance instead of an unexplained detour; unplanned tolls removed; waiting removed when the
  arrival was not checked by position (always an agent's decision: the trace is not replayed). The refund is the difference.
  Evidence (trace, matched route, timestamps) is stored in `review`.
- **Reason catalog** (`PAY-P-14`, four-eyes, Finance and Ops): each entry has `code`, `liable_party`,
  `fare_review` (which input it corrects, or none), `evidence` (what the agent must see), `audience` (rider, agent or
  both) and `retired`. The launch catalog: `ROUTE_DETOUR`, `UNPLANNED_TOLL`, `FALSE_WAITING`, `FALSE_NO_SHOW`,
  `TRIP_NOT_ENDED`, `WRONG_CASH_COLLECTED` → DRIVER; `PRICING_ERROR`, `MAP_ERROR`, `APP_ERROR`, `DUPLICATE_CHARGE`
  → PLATFORM; `GOODWILL` → GOODWILL. Codes are never reused; a retired code stays readable on old refunds. The
  validator refuses an unknown liable party or fare-review input.
- **Limits:** refund ≤ what the rider paid for the trip, minus earlier refunds; platform promo is not refunded as money;
  one open refund per trip; requests after `PAY-P-09` are rejected unless an agent overrides with a reason.
- **A trip paid later from the balance** (its charge `SETTLED`, PAY-BR-05/32) is refunded like any other cashless trip.
  What was paid for it is its `SETTLED` `FAILED_CHARGE` item. The original method is the `RIDER_SETTLEMENT` charge that
  collected the item: the card, FPX or DuitNow that paid, not the card that failed. That charge may cover several
  trips, so a refund takes at most this trip's part of it. The refund's `payment_method` names what paid.
- **Destination** (`PAY-P-12`, PAY-BR-18): the allowed list for the trip's method kind in its city; the first entry is
  the automatic choice, an agent may pick another allowed one. `ORIGINAL_METHOD` → `PSP.Refund` on the charge's
  adapter (idempotency key `refund:{id}`); a method whose `Caps` lacks `supports_refund` falls back to the next allowed
  destination. `VOUCHER` → `Refunded` at approval, and pricing issues the voucher (valid `PAY-P-13`) from it.
  `BANK_TRANSFER` → the payout rail (§5.14). No rider balance is ever created (REG-04).
- **Driver recovery:** a DRIVER-liable refund debits `driver_payable`; if the driver was already paid, the balance goes
  negative and is netted from later earnings at payout (§5.14) and counts toward their debt position (§5.5). The driver
  sees it in their earnings.
- **The card refuses the refund:** it goes back to the agent. A new approval asks again with a new key (`refund:{id}:2`, …),
  because a provider repeats its answer for a key it has seen. No answer: the same key until there is one.
- **Who may approve how much** is in the `payments` set (`Refunds.RoleLimits`: first line RM 20, second line RM 200, Finance
  no limit), so the service that moves the money checks it; the console only routes and audits. Nobody approves their own
  request.
- **Abuse:** a rider's own request asks `trust-safety.CheckRisk(REFUND)` first; anything but `ALLOW`, or no answer in 300
  ms, sends it to an agent. Counting card refunds and chargebacks there (`ts-pay`) is not built.

### 5.10 Write-off (PAY-BR-17)
A nightly job writes off `FAILED_CHARGE` items older than `PAY-P-10`: item `WRITTEN_OFF` (`written_off_at` kept),
`ItemWrittenOff`, posting above. The rider **stays blocked**: written-off items still count in `GetOutstanding` and
`blocked`. If they pay later (`PayOutstanding` takes `OPEN` and `WRITTEN_OFF` items), the allocation for a written-off item
is marked `recovery` and posted as recovery income; the block lifts. A declined settlement puts an item back as it was
(`OPEN` or `WRITTEN_OFF`). Not built: writing off carried fees of a rider who never books again, and the debt of a
deactivated driver, both after `PAY-P-10`. Grab does not publish its internal write-off rules; this follows its published
practice of restricting accounts with unpaid fees, plus standard accounting (bad-debt expense, recovery income).

### 5.11 E-invoices (REG-08)
Not built. The design: a workflow makes the document from the trip, its fare lines and the tax details (`PAY-P-07`), sends
it to LHDN MyInvois and keeps the answer; trips nobody asked for go into one monthly document, if REG-08 confirms that.

### 5.12 Ledger of record (ADR-0021 D4–D6, D9; PAY-FR-14, PAY-BR-21..23)

**Chart of accounts (`PAY-P-17`, set `ledger.chart`, four-eyes, Finance).** One entry per account kind:
`prefix` (an owned kind such as `driver_payable`, where the code is `prefix:{owner uuid}`) or `code` (a platform
account such as `revenue:commission`), with `name`, `class` (`ASSET`, `LIABILITY`, `EQUITY`, `REVENUE`, `EXPENSE`),
`normal_side`, `report_line` (the statement line it adds to) and `gl_code` (Finance's general ledger, for exports).
- The structure of what the templates post (kind, class, side, owner type, maintained) is code (`postings.Describe`).
- The set must list every kind and code the code posts to, with the same class and side, so it cannot drift.
  Finance may rename, regroup, give GL codes and **add platform accounts** for manual journals.
- A posting to a platform code not in the active chart is refused with `UNKNOWN_ACCOUNT`.
- Proposals and approvals are Finance's: the ledger's parameter policy lets `finance`, not `admin`, write.

**Accounting date.** A journal has an `accounting_date`, and `late_for` and `reverses` where they apply.
- `ledger_period(closed_through)` is one row. Posting reads it `FOR SHARE`, and the day close takes it `FOR UPDATE`,
  so a post and a close never interleave.
- The accounting date is the MYT date of `occurred_at`. If that day is already closed, it is `closed_through + 1`,
  and `late_for` keeps the real date.

**Daily close** (leader-only, each minute; `PAY-P-16`, default 30 min). Close the day after `closed_through` (or
the first journal's day) once `now ≥ next midnight MYT + PAY-P-16`, one day at a time until caught up:
1. Lock the period row.
2. Sum each account's debits and credits for journals of that accounting date. If the day's debits ≠ credits,
   refuse: the day stays open, `rh_ledger_close_failures_total` counts it, and an error is logged.
3. Write `account_balances_daily` (closing = the previous closing + debits − credits, debit-positive) for each
   account that moved.
4. Write the `ledger_days` row (journals, late journals, totals) and move `closed_through`.

Both tables are insert-only. `rh_ledger_closed_through_days` (days behind yesterday) alerts when above 1.

**Month close.** `ProposeMonthClose(month)` needs every day of the month closed (`MONTH_NOT_READY` otherwise).
`ApproveMonthClose` needs a different Finance user (`SAME_STAFF`). A closed month is final for reports; posting is
unaffected, because late events already go to the open day.

**Adjustments (PAY-BR-21).** Table `adjustments`: a `MANUAL` or `REVERSAL` proposal moves from `PENDING` to `POSTED`
or `REJECTED`. It carries the request ID (idempotent), the proposer, the approver, the reason code and a note of at
least 10 characters.
- Reason codes: `CORRECTION`, `RECLASSIFICATION`, `DUPLICATE_POSTING`, `OPENING_BALANCE` and `OTHER`.
- **Manual journal:** 2–20 lines, balanced, each to an account the chart allows. A `rider_receivable` line names its
  trip (`subject_id`).
- **Reversal:** names a journal by `external_ref`; the posted journal is its exact mirror (same accounts, amounts,
  kinds and subjects, opposite sides).
  - A reversal cannot itself be reversed (`NOT_REVERSIBLE`).
  - A journal is reversed at most once: a unique index on `reverses` (`ALREADY_REVERSED`) and one pending reversal
    per journal.
- **Approval** by a different Finance user posts `adj:{id}` (type `MANUAL_ADJUSTMENT` or `REVERSAL`) and marks the
  proposal `POSTED`, in the same transaction. Posting moves balances and receivable items like any journal. A line
  on `driver_payable:{d}` adds an `ADJUSTMENT` earnings line for that driver on the open day, so earnings still add
  up to the payable.
- `JournalPosted` goes out as usual, so payments recomputes driver debt after an adjustment.

**Reports** (Finance; bounded by the chart, not by the number of riders).
- Balances as of a date are the last snapshot on or before `min(date, closed_through)`, plus movements of the open
  days up to the date. `final` is true when the date is closed.
- `GetTrialBalance(date)`: one row per chart entry, with owned kinds summed over owners and an account count,
  showing the debit or credit balance. Total debits must equal total credits.
- `GetStatements(from, to)`:
  - the balance sheet at `to`, by class and report line: assets = liabilities + equity + earnings to date
    (revenue − expense);
  - profit and loss for `from..to`: revenue and expense movements by report line.
- `GetAccountHistory(code, from, to, page)`: entries by accounting date and posting time, with the opening balance
  and a running balance. Pages hold at most 200 entries, and the page token carries the running balance.
- Ranges are at most 366 days.

**Checks.** The trial-balance gauge stays. A closed day's debits equal its credits by a table constraint as well
as by the close; `rh_ledger_closed_through_days` alerts when the close falls more than one day behind.

### 5.13 Instructions, settlement and reconciliation (ADR-0021 D2, D3, D7; PAY-FR-10, PAY-BR-24..26)

**Payment instructions** (table `payment_instructions`, PAY-BR-24). Every money call to a rail is one instruction.
- Kinds: `CAPTURE` (from a hold), `MIT_CHARGE` (a saved card), `REFUND`, `PAYOUT`, `COLLECTION`, `CHARGEBACK`. Each records
  direction (`IN`, `OUT`), rail (the adapter), party (the rider),
  amount, the PSP idempotency key (unique), its source (`CHARGE` or `REFUND` and its ID) and the ledger journal the
  movement posts (`charge:{id}:capture`, `refund:{id}`).
- Lifecycle `SUBMITTED → ACCEPTED → SETTLED`, or `SUBMITTED → FAILED`. `CREATED` is for
  payouts and transfers, which are prepared before they are sent; `RETURNED` after `SETTLED` too.
  - The instruction is written `SUBMITTED` (idempotent on the key) **before** the PSP call.
  - A definite answer moves it to `ACCEPTED` (with the PSP's reference and time) or `FAILED` (with the decline code).
  - An error leaves it `SUBMITTED`; the retry uses the same key, so the PSP answers once.
  - Every change is a conditional update on `(id, state)`.

**Simulators, local only (ADR-0021 D3).** They persist, so settlement survives restarts, in tables of their own
(`sim_psp_operations`, `sim_psp_batches`, `sim_bank_lines`) created by their own migrations (`devrails_*`) only
when `ENV=local`.
- `devpsp` records every successful capture, card charge and refund. Each day after midnight MYT it cuts a
  **settlement batch** of the previous day's operations: per line gross, fee (`DEVPSP_FEE_BPS`, 150 = 1.5% of a
  payment, rounded half up; none on refunds) and net, with a value date one business day later (weekends skipped).
  On the value date it pays the batch's net total into `simbank` with the batch ID as the transfer reference.
- `simbank` keeps the platform's `operating` account and serves a day's statement once the day has started
  (lines with that value date, opening and closing balances).
- Sandbox controls on the stand-in's HTTP server, as a vendor sandbox has: `POST /sandbox/settlements` cuts a batch
  of everything not yet settled, value date today; `POST /sandbox/bank/credits {amount_minor, reference}` books an
  incoming transfer nobody announced. Tests and e2e use them instead of waiting for midnight.

**Reconciliation** (`internal/recon`; leader-only job `payments:recon` each `PAYMENTS_RECON_EVERY`, and
`RunReconciliation` for Finance). One run, in order, each step idempotent:
1. **Settlement reports.** Import the batches cut since the last one per rail (`settlement_batches`,
   `settlement_lines`). Match each line to an instruction by `(rail, provider_ref)` and kind:
   - same amount: `MATCHED`; the instruction becomes `SETTLED` with the batch and value date;
   - different amount: `AMOUNT_MISMATCH`; the instruction is settled for its own amount and the difference is
     unexplained;
   - no instruction: `UNKNOWN`; the whole line is unexplained.

   In the same transaction it writes `SettlementBatchReconciled` (outbox) with the matched payments, matched
   refunds, fees, unexplained amount and net, and opens a break for each mismatch or unknown line.
2. **Bank statements.** For each account, read the statement of every day from the last complete day to today
   (today again on each run; lines are unique by bank reference). A credit whose reference names a settlement batch
   of the same net amount marks the batch banked; anything else is unexplained and opens a break. Each line writes
   `BankLineReconciled`.
3. **Ledger.** Every movement payments expects the ledger to post is recorded in `ledger_expectations` (journal,
   account, debit, credit): each accepted instruction, each batch and each bank line. Unconfirmed ones are looked up
   in batches of 500 with the ledger's `LookupJournals`; a journal with other amounts opens a break at once.
4. **Ageing** (PAY-P-18, business days by PAY-P-20). Breaks open for: an instruction still `SUBMITTED` after an hour
   (`NOT_ACCEPTED`); an accepted instruction in no batch after `PAY-P-18` (`NOT_SETTLED`); a batch not in the bank a
   bank window after its value date (`NOT_IN_BANK`); an expected journal still missing after an hour
   (`NOT_IN_LEDGER`). Breaks of these kinds **clear themselves** (`MATCHED`) on the run that finds the match.
5. **Status to the ledger.** `ReportReconStatus` sends the open breaks' total per date (the date of what each break
   is about). The ledger keeps the last report for month close.

**Postings** (ledger, consumer `led-settle` on `payment.settlement.v1`, templates in `postings`):

| Event | Debit | Credit | `external_ref` |
|---|---|---|---|
| `SettlementBatchReconciled` | `settlement_clearing:{rail}` net; `expense:psp_fees` fees; `psp_clearing:{rail}` matched refunds; `suspense` if unexplained < 0 | `psp_clearing:{rail}` matched payments; `suspense` if unexplained > 0 (net < 0 is a credit to the clearing account) | `settle:{rail}:{batch}` |
| `BankLineReconciled`, batch matched | `bank:{account}` | `settlement_clearing:{rail}` | `bank:{account}:{bank_ref}` |
| `BankLineReconciled`, unexplained | `bank:{account}` (credit line) or `suspense` (debit line) | `suspense` or `bank:{account}` | `bank:{account}:{bank_ref}` |

Money is conserved by construction: what the card paid sits in `psp_clearing` until the batch moves it, net of the
fee, into `settlement_clearing`, and the bank line moves it into `bank`. `suspense` holds exactly the unexplained
money, which leaves only by a manual journal (PAY-BR-21).

**Breaks** (`recon_breaks`, PAY-BR-25): kind, rail, subject (instruction, line, batch, bank line or journal),
amount, the subject's date, detected time, and `OPEN` or `RESOLVED`.
- Kinds that book `suspense` (`AMOUNT_MISMATCH`, `UNKNOWN_SETTLEMENT_LINE`, `UNEXPLAINED_BANK_LINE`) are resolved
  only `ADJUSTED`: citing a posted journal (`adj:{id}`), which payments looks up in the ledger.
- The other kinds clear themselves, or Finance resolves them `ADJUSTED` or `NO_ACTION` with a note of at least 10
  characters (for example "PSP confirmed the reversal on case 123").
- One Finance user resolves a break; moving money stays four-eyes through the manual journal.

**Month close (PAY-BR-26).** `ProposeMonthClose` also needs the last reconciliation report to be after the month
ended (`RECON_NOT_CURRENT`) and its open breaks dated in or before the month to total at most `PAY-P-19`
(`RECON_BREAKS_OPEN`).

**API (payments, Finance through ops-bff):** `ListInstructions(state, source)`, `ListSettlementBatches`,
`ListBreaks(state)` with counts and amounts by kind and age, `ResolveBreak(id, resolution, journal_ref, note)` and
`RunReconciliation`. **Ledger:** `LookupJournals(account, refs[])` and `ReportReconStatus(days[])`, payments only.
Reasons: `BREAK_NOT_FOUND`, `BREAK_RESOLVED`, `ADJUSTMENT_REQUIRED`, `JOURNAL_NOT_FOUND`, `RECON_NOT_CURRENT`,
`RECON_BREAKS_OPEN`.

**Metrics.** `rh_recon_breaks{kind,age}` (age `0-1d`, `1-3d`, `3d+`), `rh_recon_runs_total{result}`,
`rh_payment_instructions_submitted_stale` (`SUBMITTED` over an hour). Alerts: breaks older than 3 days, a failed run.

### 5.14 Payouts, bank accounts and bank-transfer refunds (ADR-0021 D3, D8, D9; PAY-FR-07, PAY-BR-07, 08, 10, 11, 27..31)

Payouts read the balances of a **closed day**, which are fixed (PAY-BR-22). Every payout is a payment instruction (§5.13).

**Step-up (identity §5.5).** `identity.StartStepUp(purpose)` and `CompleteStepUp(challenge_id, code)` are
called by the BFFs with the user's token forwarded, so identity knows the user, session and device.
- The code goes to the account's own phone (decrypted from the user row), never to a number the client sends. It
  uses the sign-in limits per phone and the lock after `IDN-P-02` wrong codes.
- The only purpose so far is `BANK_ACCOUNT`. A step-up challenge cannot sign in, and a sign-in challenge cannot step
  up.
- The session must still be open. The answer is an access token like the session's, with `acr=step_up`, the
  `purpose`, and a lifetime of `IDN-P-07`, now **5 minutes** (ADR-0021 D8).
- BFF routes: `POST /v1/step-up` and `POST /v1/step-up/verify`, rider and driver. The app then sends the step-up
  token as its bearer token on the bank-account route. Its policy has `StepUp`, and payments checks `acr` and
  `purpose` again from the forwarded token.

**Bank accounts (PAY-BR-27).** Table `bank_accounts`.
- Columns: owner (`DRIVER` or `RIDER`, ID); bank code from a fixed list of Malaysian banks; the account number,
  field-encrypted and also stored as a blind index and last four digits; the holder name the rail returned,
  encrypted; `state` (`ACTIVE`, `REPLACED`, `INVALID`); `cool_off_until`; the reason it became invalid.
- At most one `ACTIVE` row per owner (a partial unique index).
- `SetBankAccount(bank_code, account_number)`:
  1. Needs `acr=step_up`, `purpose=BANK_ACCOUNT` (`STEP_UP_REQUIRED`).
  2. If the same account is already active, it is returned unchanged, with no new cool-off.
  3. `PayoutRail.CheckName`: `ACCOUNT_NOT_FOUND` if the rail does not know the account.
  4. For a driver, `driver-supply.CheckLegalName(driver, holder)` compares the name with the verified legal name
     (`NAME_MISMATCH`; `LEGAL_NAME_MISSING` before onboarding gave one). Payments never receives the legal name.
  5. In one transaction: the old row becomes `REPLACED`, the new one is `ACTIVE` with `cool_off_until = now +
     PAY-P-04`, and the outbox carries `BankAccountChanged{owner_type, owner_id, last4, cool_off_until}` (a security
     notice once notification exists), on `payment.payout.lifecycle.v1`.
- `GetBankAccount` returns the bank, the last four digits, the holder name (riders only; drivers already know theirs)
  and the cool-off. BFF routes: `GET /v1/bank-account`, and `PUT /v1/bank-account` (step-up).
- The name rule (driver-supply `domain.SameName`): upper-case, keep letters and digits, drop the connectors `BIN`,
  `BINTI`, `BN`, `BT`, `A/L`, `A/P`, `AL`, `AP` and `@`, then compare the sets of words.

**Payout rail (ADR-0021 D3).** Port `rails.PayoutRail`:
- `Rail()`;
- `CheckName(bank, account) → holder`;
- `Submit(item{ref, bank, account, holder, amount}) → provider_ref`, idempotent on `ref`;
- `Events(after) → [{seq, ref, state PAID|FAILED|RETURNED, fee, reason, value_date}]`, a feed read from a cursor.

The local adapter `simrail` (`rails/sim`, tables `devrails_payees`, `devrails_payouts` and `devrails_payout_events`)
behaves like DuitNow:
- It pays within a minute of submission (job `devrail:process`, every minute), 24 hours a day.
- It charges `DEVRAIL_FEE_MINOR` per payout (20 sen).
- It debits simbank's `operating` account with the amount (reference = the payout's ref) and the fee (reference
  `{ref}:fee`).
- Payees exist only once registered through the sandbox: `POST /sandbox/payees {bank_code, account_number,
  holder_name}` on devpsp's port.
- An account number ending in `0002` fails (`ACCOUNT_CLOSED`). One ending in `0003` is paid and then returned one
  business day later (`RETURNED`, a simbank credit with reference `return:{ref}`).
- The contract suite `railtest.PayoutRail` covers the name check, idempotent submission, the one outcome per item,
  returns only after a payment, and the event order.

**Daily batch (PAY-BR-28).** Leader job `payments:payout-batch`, checked every minute.
- It makes the batch for day D once `PAY-P-21` (02:00 MYT) has passed on D+1 and the ledger has closed D. The
  `payout_batches` row (day primary key) makes the batch happen once; each driver's `payouts` row is unique per day,
  so a batch cut short is finished by the next run. The first batch is of the latest due day: days before it are
  not paid by batch. A day before the ledger's first journal was never open, so `GetPayables` answers it empty.
- `ledger.GetPayables(day)` returns, in pages of 500 by driver ID, each driver's closing `driver_payable` and
  `driver_commission_receivable` of the closed day, and their current balances.
  - `available = min(closing payable, current payable)`, so a reversal posted since the close is never paid out.
  - `netting = min(available, closing receivable, current receivable)`, `amount = available − netting`.
- Every driver with `available > 0` gets a `payouts` row:
  - **Waiting for the ledger:** while the ledger has not yet posted a driver's last payout, their balance still shows that
    money. Such a driver is skipped (`LEDGER_PENDING`, no netting), so the same money is never paid twice.
  - `SKIPPED` with a reason, checked in this order: `HOLD`, `NO_ACCOUNT` (none, or `INVALID`), `COOL_OFF`,
    `BELOW_MINIMUM` (`0 < amount < PAY-P-03`). Nothing is sent, but the debt is still netted.
  - `NETTED` when the debt took all of it (`amount = 0`).
  - Otherwise `CREATED`, with a `PAYOUT` instruction (`CREATED`, key `payout:{id}`, `from_account = operating`).
  - The outbox carries `PayoutRequested{payout_id, driver_id, day, amount, netting}` whenever something moves: the
    amount sent (0 when skipped) and the netting.
- A skipped driver's money stays in `driver_payable` and is counted again the next day.
- The ledger (consumer `led-payout` on `payment.payout.lifecycle.v1`) posts `payout:{id}:reserve`, type `PAYOUT_RESERVED`:
  - Dr `driver_payable` `netting`, Cr `driver_commission_receivable` `netting`;
  - Dr `driver_payable` `amount`, Cr `payout_clearing` `amount`.
- Submission: job `payments:payout-submit` (every minute) sends `CREATED` and stale (2 minutes) `SUBMITTED`
  instructions. The rail's reference for the item is the instruction's ID.
  - Each is marked `SUBMITTED` before the call and `ACCEPTED` with the rail's reference after it, like
    every instruction (§5.13). A retry sends the same item to the same account.
  - A `CREATED` payout whose driver has been held since the batch, or whose account is no longer the active one,
    is not sent. It becomes `CANCELLED` (`HELD` or `ACCOUNT_CHANGED`), with `PayoutFailed`, so the ledger gives the
    amount back; the account is left as it is.
  - A rail refusal (`apperr.Invalid`) fails the payout as a rail failure would.
- Outcomes: job `payments:payout-events` reads `PayoutRail.Events` from `payout_cursor`. Each event changes one
  instruction and one payout conditionally, and writes one event:
  - **PAID**: instruction `SETTLED`, payout `PAID`; `PayoutSettled{…, fee, value_date}`. Ledger `payout:{id}:paid`
    (type `PAYOUT_PAID`): Dr `payout_clearing` amount, Cr `bank:operating` amount; Dr `expense:payout_fees` fee, Cr
    `bank:operating` fee (the platform bears the fee, owner 2026-12-18).
  - **FAILED**: instruction `FAILED`, payout `FAILED`, account `INVALID`; `PayoutFailed`. Ledger
    `payout:{id}:reversed`: Dr `payout_clearing`, Cr `driver_payable`. The netting stands: the debt was owed.
  - **RETURNED** (after PAID): instruction `RETURNED`, payout `RETURNED`, account `INVALID`; `PayoutReturned`.
    Ledger `payout:{id}:returned`: Dr `bank:operating`, Cr `driver_payable`.
- Payout journals are posted from these events, not from the bank statement. Reconciliation (§5.13) therefore
  matches payout bank lines without posting them:
  - on the instruction's `from_account`, a debit whose reference is the instruction's ID and amount matches, its
    `{id}:fee` line, and a credit `return:{id}` are recorded on the instruction (`bank_ref`, `fee_bank_ref`,
    `return_bank_ref`) and on the bank line (`instruction_id`), whatever the instruction's state, so a line read
    before the rail's event still matches;
  - anything else is still `UNEXPLAINED_BANK_LINE`.
  - The ledger leg checks each payout journal: `payout:{id}:reserve` (`driver_payable` debit, netting plus amount),
    `:paid` (`bank:operating` credit, amount plus fee), `:reversed` (`driver_payable` credit) and `:returned`
    (`bank:operating` debit).
  - `NOT_IN_BANK` opens for a paid transfer (`from_account` set) the bank has not shown after `PAY-P-18`'s bank
    days, and clears when it does. A card refund has no `from_account`: the PSP settles it.
- `rh_payouts_total{result}`, `rh_payouts_amount_minor{result}`, `rh_payout_batch_age_seconds` (time since the
  last batch).

**Holds (PAY-BR-29).** Table `payout_holds`.
- Columns: driver, source (`FINANCE`, `SAFETY`, `RISK`), reason, note, placed by and when, `state` (`OPEN`,
  `RELEASE_REQUESTED`, `RELEASED`), release requested by and its note, released by and when, and an external
  reference unique per source (the risk flag's ID).
- `PlaceHold(driver, reason, note)`: Finance staff (`FINANCE`) or the safety lead (`SAFETY`). It takes effect at
  once and is audited by ops-bff.
- `RequestHoldRelease(hold, note)`, Finance. `ApproveHoldRelease(hold)`: a different Finance user (`SAME_STAFF`).
- Consumer `pay-risk` on `safety.case.lifecycle.v1`:
  - `RiskFlagged{action=HOLD_PAYOUT, subject_type=DRIVER}` opens a `RISK` hold (idempotent on the flag ID);
  - the same flag `cleared` moves it to `RELEASE_REQUESTED` by `trust-safety`, so one Finance approval releases
    it. The second pair of eyes is the safety team's clearing.
- `ListHolds(driver?, state?)`; by default the holds not yet released. A hold's reason is a code
  (`^[A-Z][A-Z_]{2,39}$`, e.g. `FRAUD_REVIEW`) and its note is 10 to 500 characters (`RELEASE_NOT_REQUESTED`
  before a release is asked for; `HOLD_RELEASED` after).
- ops-bff: `GET/POST /v1/payouts/holds` (Finance, safety lead), `POST /v1/payouts/holds/{id}/release` and
  `/approve-release` (Finance), `GET /v1/payouts?day=` (Finance: the batch, with skips and reasons). Each change is
  audited (`payout.hold.place`, `payout.hold.release_request`, `payout.hold.release_approve`).
- driver-bff: `GET /v1/payouts`, the driver's own payouts as `PAID`, `ON_THE_WAY`, `NOT_PAID` (with `why_not`; a hold
  shows only as `ON_HOLD`, without its reason), `NETTED`, `FAILED` or `RETURNED`.

**Bank-transfer refunds (PAY-BR-31).**
- `PAY-P-12`'s default for cash becomes `[VOUCHER, BANK_TRANSFER]`. `BANK_TRANSFER` is never the default: it is chosen
  only by an agent, or by the rider converting a voucher, and only if the rider has an `ACTIVE` account
  (`NO_BANK_ACCOUNT`). A card or e-wallet refund cannot go to a bank account.
- An agent's approval to `BANK_TRANSFER` posts `Refunded` (destination `BANK_TRANSFER`, crediting
  `refund_payable:{rider}`) and, in the same transaction, creates the transfer (`payouts.CreateRefundTransfer`):
  a `REFUND` instruction on the payout rail (`CREATED`, party the rider, key `refund:{id}:transfer`, `from_account`
  operating), a `refund_transfers` row (migration 0011; primary key the refund, so a refund is sent at most once) and
  `RefundSent` on `payment.payout.lifecycle.v1`. The refund stays `APPROVED` while the transfer is on its way.
- `payments:payout-submit` sends it once the account's cool-off has passed. A changed account is followed (its own
  cool-off then applies); no active account any more redirects the refund to a voucher (`NO_BANK_ACCOUNT`).
  `payments:payout-events` applies the rail's outcomes as for payouts.
- Ledger postings (`led-payout`):
  - `refund:{id}:sent` (`REFUND_SENT`): Dr `refund_payable`, Cr `payout_clearing`.
  - `RefundTransferSettled` → `refund:{id}:paid` (`REFUND_TRANSFER_PAID`): Dr `payout_clearing`, Cr `bank:operating`;
    the fee Dr `expense:payout_fees`, Cr `bank:operating`, as for payouts. The refund becomes `PAID`.
  - FAILED, or RETURNED after payment: the account is made `INVALID` and `RefundRedirected{destination VOUCHER,
    returned}` → `refund:{id}:redirected` (`REFUND_REDIRECTED`): Dr `payout_clearing` (failed) or `bank:operating`
    (returned), Cr `refund_payable`. The refund becomes `PAID` to `VOUCHER`, and pricing (`prc-voucher`, which now
    also reads `payment.payout.lifecycle.v1`) issues the voucher, valid for `PAY-P-14`. A refund is never lost.
  - Reconciliation expects `:sent`, `:paid` (bank credit amount + fee) and `:redirected` (bank debit when returned);
    the transfer's bank lines are matched on the instruction as payouts' are.
- **Voucher to transfer:** `ConvertRefundToBank(refund_id, rider_id)`, rider-bff `POST /v1/refunds/{id}/to-bank`.
  Only a refund paid as a voucher and never sent to a bank (`VOUCHER_NOT_CONVERTIBLE`); a replay after the
  conversion returns the refund as it is. Pricing's `CancelVoucher` cancels the voucher if it is issued, unused and
  unexpired (`VOUCHER_NOT_CONVERTIBLE`; a part-used one stays a voucher) and writes `VoucherCancelled` (`led-voucher`:
  `voucher:{id}:cancelled`, Dr `voucher_liability`, Cr `refund_payable`). The refund then becomes `APPROVED` to
  `BANK_TRANSFER` and is sent as above. If that transfer fails it stays a voucher: there is no second conversion.
  `VoucherCancelled` and `RefundSent` are posted by different consumer groups, so `refund_payable` may be below zero
  for a moment; the invariant check allows an hour for that (§5.8).

**Statements (PAY-BR-10, 11, D9).** `ledger.GetDriverStatement(driver, from, to)`, at most 93 days, built from
the lines on the driver's own two accounts (`driver_payable`, `driver_commission_receivable`):
- the opening (end of the day before `from`) and closing net amount owed (payable minus receivable);
- earnings by line kind (fares, commission, top-ups, refund recoveries, adjustments); netting moves money between
  the two accounts and so nets to nothing;
- deductions: empty until REG-06 (statutory deductions will be lines of their own);
- payouts: paid (`PAYOUT` lines), returned (`PAYOUT_RETURN` lines);
- so `opening + earnings − deductions − paid + returned = closing` holds by construction; `provisional` while a day
  of the period is not closed.

driver-bff `GET /v1/statements?period=WEEK|MONTH&start=` serves the week (Monday to Sunday) or month (MYT),
`STATEMENT_PERIOD` otherwise. A period not over yet is `provisional` too.

**Not built:** real payout rails; paying out at once (PAY-FR-13); a message about a changed bank account; the statement as a
PDF.

### 5.15 Collections and chargebacks (ADR-0021 D2, D3; PAY-FR-08, 11, PAY-BR-32..34)

Owner decisions 2026-12-18: a driver pays any part of their debt of at least `PAY-P-22` (RM 10); riders use the same
checkout for a blocking balance; a lost chargeback is the platform's and the card is removed; disputes are contested
automatically unless Finance accepts first.

**Checkout (PAY-BR-32).** The PSP port gains an optional `psp.Checkouts`:
`CreateCheckout(method FPX|DUITNOW, amount, key) → {id, url, expires_at}` and `CheckoutResult(id) → (Result, done)`.
The stand-in serves the hosted page (`GET /checkout/{id}`; the payer picks a bank or scans, then pays or cancels;
the bank `TESTFAIL` declines) and books a paid checkout for settlement like any payment.
- `CreateCheckout(owner_type, owner_id, method, amount_minor?, request_id)` (rider-bff, driver-bff, own):
  - a **rider** pays the whole blocking balance: the open items are claimed by a `SETTLEMENT` charge (as
    `PayOutstanding` does) and released if the checkout lapses (`NOTHING_DUE` when nothing blocks);
  - a **driver** pays `amount_minor` (default the whole net debt from `ledger.GetDriverPosition`), at least
    `PAY-P-22` unless the debt is smaller and at most the debt (`DEBT_AMOUNT`; `NOTHING_DUE` without debt);
  - table `checkouts` (migration 0012): owner, purpose `RIDER_OUTSTANDING` or `DRIVER_DEBT`, method, amount, PSP and
    its session, the rider's charge, state `OPEN → PAID | FAILED | EXPIRED`, `expires_at` (`PAY-P-23`); idempotent on
    `request_id`; one open checkout per owner: asking again while one is open returns the open page, so nobody pays twice.
- `GetCheckout(id)` (own) asks the PSP and applies the outcome; job `payments:checkout-sweep` (every minute) does
  the same for every open checkout, and expires those past `expires_at`. Applying is one transaction, once:
  - instruction kind `COLLECTION` (`IN`, `ACCEPTED`, the PSP reference), so settlement matches it as a capture;
  - a rider's payment: the charge `CAPTURED`, items settled, `ChargeCaptured{purpose SETTLEMENT}` and
    `RiderOutstandingChanged`, exactly as a card payment of the balance;
  - a driver's payment: `DriverDebtPaid{checkout_id, driver_id, amount, psp, psp_ref}` on
    `payment.charge.lifecycle.v1`; the ledger (`led-pay`) posts `debt:{checkout}:paid` (`DEBT_PAID`): Dr
    `psp_clearing:{psp}`, Cr `driver_commission_receivable:{d}`, line kind `DEBT_PAYMENT`. `pay-debt` then recomputes
    `driver_debt_status` from the journal and driver-supply lifts the cash and online blocks (§5.5). The statement
    shows it as `debt_paid` (`opening + earnings − deductions − paid + returned + debt_paid = closing`).
  - a decline or a lapse releases a rider's items; nothing is posted.
- BFFs: rider-bff `POST /v1/outstanding/checkout {method}`, driver-bff `POST /v1/debt/checkout {method,
  amount_minor?}`, both answering `{checkout_id, url, amount_minor, expires_at_ms}`; `GET /v1/checkouts/{id}` on both.

**Chargebacks (PAY-BR-33, 34).** The PSP port gains an optional `psp.Disputes`: `Disputes(after) → events
{seq, case_id, payment_ref, amount, fee, reason, state OPENED|WON|LOST, due_at}`, `SubmitEvidence(case_id, pack)` and
`AcceptDispute(case_id)`. The stand-in opens one from its sandbox (`POST /sandbox/disputes {payment_ref, reason,
outcome}`), decides a contested case one business day after the evidence (by `outcome`; an uncontested one is
lost at its deadline) and books the debit, fee and any reversal in its settlement batches.
- Job `payments:dispute-events` (every minute) reads the feed from `dispute_cursor` and applies each event once:
  - **OPENED**: a `chargebacks` row (migration 0013: case, charge, trip, amount, fee, reason, state
    `OPEN → SUBMITTED → WON | LOST`, or `ACCEPTED → LOST`, `due_at`, the pack as JSON); instruction kind
    `CHARGEBACK` (`OUT`); `ChargebackOpened`; ledger `cb:{id}:debit` (`{id}` the chargeback's, not the provider's case): Dr
    `dispute_clearing:{psp}`, Cr
    `psp_clearing:{psp}` (amount), and Dr `expense:chargebacks`, Cr `psp_clearing:{psp}` (fee).
  - **WON**: `cb:{id}:won`: Dr `psp_clearing:{psp}`, Cr `dispute_clearing:{psp}`.
  - **LOST**: `cb:{id}:lost`: Dr `expense:chargebacks`, Cr `dispute_clearing:{psp}`; the card is removed (state
    `REMOVED`, reason `CHARGEBACK`). `ChargebackClosed{outcome}` either way. The driver's earnings never change.
- The evidence pack (PAY-BR-34) is built at OPENED, before the transaction: from trip (`GetTrip`: code, state, city,
  tier, requested and completed times, the final fare and rider total; `GetFareInputs`: matched distance and
  duration, whether the arrival was geofence-checked), the trip's refunds, and the card (brand, last four, whether it
  passed 3-D Secure when added); never raw locations. `Trip` carries no accepted, arrived or started times, so the
  pack has only the request and completion times until trip exposes the rest.
- Job `payments:dispute-submit` submits each `OPEN` case's pack once `due_at − PAY-P-24` has passed. ops-bff
  (Finance): `GET /v1/chargebacks`, `GET /v1/chargebacks/{id}` (with the pack), `POST /v1/chargebacks/{id}/submit`
  and `POST /v1/chargebacks/{id}/accept`, both audited (`chargeback.submit`, `chargeback.accept`).
- Reconciliation matches the dispute lines of a settlement batch: `CHARGEBACK` (gross the amount, fee the dispute
  fee, net minus both) to the `CHARGEBACK` instruction, `CHARGEBACK_REVERSAL` (`{case}:reversal`) to the reversal
  instruction recorded at WON. `SettlementBatchReconciled.chargebacks_minor` carries what they took from
  `psp_clearing` (debits with their fees, less reversals); a dispute's fee is not a PSP fee.
- The stand-in's scheme decides due cases in the dispute-events job; `POST /sandbox/disputes/{case}/decide` decides a
  contested one at once (tests). Both jobs run every `PAYMENTS_DISPUTE_EVERY` (1 minute).

## 6. Failure modes

| Failure | Behaviour |
|---|---|
| Card provider down | Calls are repeated with growing pauses; trips complete, money follows (F10) |
| A call timed out, result unknown | The same call with the same key, so the provider answers for the first one; never a second charge (F22) |
| The ledger's consumer is behind or stopped | Events wait in Kafka. Payouts wait: a day that is not closed has no batch, and a driver whose last payout is not posted is skipped (F12) |
| Temporal down | Consumers do not commit until the workflow has started; running ones go on afterwards (F13). An approved refund is started by the sweep |
| Unbalanced template (a bug) | Posting refused, the event goes to the dead-letter topic; nothing is half posted |
| Settlement batch or bank statement unreadable | The run fails and is tried again; what is missing ages and becomes a break |
| The ledger is behind when reconciliation runs | Expected journals are looked up again each run; `NOT_IN_LEDGER` only after an hour |
| The rail refuses a payout | It fails as a payout would: the account becomes `INVALID`, the money goes back to the driver's balance |
| trust-safety does not answer | A new card needs 3-D Secure; a refund goes to an agent |
| pricing or trip does not answer a refund request | Stored without a fare review, for an agent (F21) |
| pricing down when `Refunded` arrives | The voucher comes when `prc-voucher` catches up |

## 7. SLOs, capacity and scaling
- Targets: money collected within 5 min of `FareFinalized` in 99.9 %; posted within 30 s of the event in 99 %.
- Size at launch volume: about 6 million ledger entries a day, 70 a second at peak; 2 pods for the ledger, 3 for payments.
- `journal_refs` grows by about 1.5 million rows a day. Moving old ones away and partitions per month come with AWS; locally
  the tables are plain.

## 8. Configuration
Sets in `internal/params` (two people each): `payments` (`PAY-P-01..15`, `18`, `20..24`; values per city have a default),
`ledger.chart` (`PAY-P-17`, Finance only) and `ledger` (`PAY-P-16`, `PAY-P-19`). Checks that need other state run on
proposal and approval: an adapter named in `PAY-P-15` must exist, `PAY-P-11` may not be above the first line's limit. Every
decision keeps the version it used (`params_version`). Posting templates are code, not parameters.

## 9. Observability
- payments: `rh_payment_instructions_submitted_stale`, `rh_payments_risk_unavailable_total`, `rh_payouts_total{result}`,
  `rh_payouts_amount_minor{result}`, `rh_payout_batch_age_seconds`, `rh_recon_breaks{kind,age}`, `rh_recon_runs_total{result}`.
- ledger: `rh_ledger_trial_balance_minor`, `rh_ledger_posting_lag_seconds`, `rh_ledger_closed_through_days`,
  `rh_ledger_close_failures_total`, `rh_ledger_invariant_violations{check}`, `rh_ledger_stale_receivables`.
- Must page: a trial balance that is not 0; any dead letter of a ledger group; a day that does not close. Alert: breaks over
  3 days old, two failed reconciliations in a row, no payout batch by 12:00.
- Missing: how long a collection takes and how many fail. Today the traces and `charge_attempts` show it.

## 10. Security and privacy
- PCI scope minimised: card entry is PSP-hosted (SDK or hosted fields); we store tokens only (target SAQ A).
- Bank accounts, tax IDs and PSP tokens are field-encrypted with KMS keys only the payments role can use; P0 access is
  audited and served to ops only masked.
- Separate DB roles for `payments` and `ledger`; ledger entry tables are insert-only; schema changes need Finance
  approval in review.
- Bank-account change requires a step-up token from identity (`acr=step_up`, identity TSD §5.5).

## 11. Testing
- Every posting template is tested to balance; the random sequences ADR-0012 asks for are still to do.
- Against Postgres, Kafka, Temporal and the stand-ins: every state above, calls repeated, answers lost, two agents at once, a
  batch cut short.
- `rails/railtest` is the contract every rail adapter has to pass.
- The e2e test pays by card, refunds to card, voucher and bank, pays out, reconciles, disputes a payment and closes the day.
- To do with real providers: their sandboxes, including timeouts that succeeded on their side; a reconciliation drill.

## 12. Built and not built

Built: everything above that is not marked. `payments serve | migrate` (gRPC `:9910`, admin `:9911`, the stand-in provider
`:9912`) and `ledger serve | migrate` (gRPC `:9900`, admin `:9901`).

| Not built | Needs |
|---|---|
| A real card provider, payout rail and bank; their webhooks; encryption of provider tokens with KMS | The choice of providers (PAY open questions 1–2), the AWS phase |
| Another card, or cash, within two minutes when the hold is declined (PAY-BR-02) | trip, payments and the rider app |
| E-invoices (PAY-BR-12), the statement as a PDF (PAY-BR-11) | REG-08; a page layout |
| Earnings per trip in the driver app | M3, part 4c |
| Money back by itself for a carried fee paid twice; "the rider did not pay" (DRV-FR-08); write-off of carried fees and of drivers' debts | – |
| Messages: receipt, refund, bank account changed, payout failed | notification |
| `ts-pay`: chargebacks and refunds as signals for the safety team | trust-safety |
| Tips (PAY-FR-12), paying out at once (PAY-FR-13) | Decision |
| A `SYNTHETIC` method for trial trips in production | AWS phase |
| Waiting recalculated from the driver's trace in a fare review | pricing TSD §5.7 |

## 13. Open questions
1. ~~Marketplace split vs merchant of record~~ — proposed: PAY-BR-20, collection agent (the templates above stand).
   Still open: the PSP vendor and the payout rail (PAY open questions 1–2).
2. ~~Write-off policy~~ — decided: PAY-BR-17 (§5.10).
3. ~~Refund claw-back after payout~~ — decided: PAY-BR-15 (driver-caused refunds are recovered from later earnings,
   with appeal). REG-06 (gig worker rules) may still constrain deductions.
4. ~~Cash-rider late-cancellation fee~~ — decided: PAY-BR-13 (carried to the next trip).
5. ~~Next-trip credit for cash refunds~~ — replaced by refund vouchers (PAY-BR-18); counsel to confirm vouchers under
   REG-04 (PAY open question 4).
6. What an expired refund voucher becomes in the accounts (Finance); provisional template above.
