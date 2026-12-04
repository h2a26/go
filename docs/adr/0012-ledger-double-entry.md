# ADR-0012: Ledger — double-entry, append-only, with cash-trip commission receivable

| | |
|---|---|
| Status | **Proposed** — chart of accounts finalised with Finance and REG-04/05/09 positions |
| Date | 2026-12-02 |
| Deciders | Principal Architect, Payments lead, Finance |
| Related | ADR-0007 (`ledger` cluster), ADR-0008 (Temporal), business scope §4, NFR §3 invariants 3–5, REG-04, REG-05, REG-08, REG-09 |

## Context and problem statement

Every trip moves money between the rider, the driver, the platform, the PSP, tax authorities and promo budgets.
Cash trips reverse the flow: the driver holds the money and owes the platform its commission. Finance must reconcile
against PSP settlements and bank payouts daily. Balances must be explainable to the sen, years later.

## Decision drivers
1. Correctness: every transaction balances; nothing is edited in place.
2. Auditability and reconciliation with external systems.
3. Support cash and digital trips, promos, fees, tax, refunds, chargebacks, payouts.
4. Volume is small (~6M entries/day, ~70/s peak) — correctness over scale.

## Considered options

| Option | Verdict |
|---|---|
| **Own double-entry ledger in Postgres (`ledger` cluster)** | **Chosen** |
| TigerBeetle | Purpose-built and very fast, but adds a new stateful system; our volume doesn't need it |
| Open-source ledger service (e.g. Formance) | Useful reference model; adopting it adds a dependency on its roadmap |
| Balances as mutable columns on driver/rider rows | Rejected — not auditable, race-prone |

## Decision

### Model
- `accounts(id, code, owner_type, owner_id, currency, normal_side)`
- `journal_transactions(id, type, external_ref UNIQUE, occurred_at, metadata)` — `external_ref` = idempotency (e.g. `trip:123:completion`)
- `ledger_entries(txn_id, account_id, direction, amount_minor)` — **amounts as int64 sen**, currency MYR; never floats
- Constraint (checked in the posting function and by a deferred trigger): Σ debits = Σ credits per transaction.
- Append-only: corrections are new reversing transactions. No `UPDATE`/`DELETE` grants on entry tables.
- `account_balances(account_id, balance_minor, version)` updated in the same DB transaction (optimistic locking).
  Hot platform accounts (`revenue:*`) are **not** balance-maintained per posting; their balances are computed by aggregation.

### Chart of accounts (initial)
| Account | Type |
|---|---|
| `rider_receivable:{rider}` (open items per trip, see note) | Asset |
| `psp_clearing:{psp}` | Asset |
| `bank:{account}` | Asset |
| `driver_commission_receivable:{driver}` | Asset (cash trips) |
| `driver_payable:{driver}` | Liability |
| `payout_clearing` | Liability |
| `tax_payable:sst` | Liability |
| `surcharge_payable:{zone}` (e.g. airport fees owed to the operator, REG-14) | Liability |
| `revenue:commission`, `revenue:booking_fee`, `revenue:cancellation` | Revenue |
| `revenue:rounding` (either side; rider total rounded to RM 0.10) | Revenue |
| `revenue:bad_debt_recovery` (payment received after write-off, PAY-BR-17) | Revenue |
| `refund_payable:{rider}` (cash-trip refunds awaiting bank transfer) | Liability |
| `expense:promo`, `expense:psp_fees`, `expense:driver_topup` (PRC-BR-05), `expense:failed_capture` (rider bad debt written off, PAY-BR-04/17), `expense:driver_bad_debt` (PAY-BR-17), `expense:driver_compensation` (PAY-BR-02), `expense:refunds` (platform-liable, PAY-BR-15), `expense:chargebacks` | Expense |

### Worked examples (fare RM 20.00 incl. surge, booking fee RM 1.00, commission 20%; tax omitted for clarity)

**Card trip — completion**
| Account | Dr | Cr |
|---|---|---|
| `rider_receivable:T` | 21.00 | |
| `driver_payable:D` | | 16.00 |
| `revenue:commission` | | 4.00 |
| `revenue:booking_fee` | | 1.00 |

Capture: Dr `psp_clearing` 21.00 / Cr `rider_receivable:T` 21.00.
PSP settlement: Dr `bank` 20.58, Dr `expense:psp_fees` 0.42 / Cr `psp_clearing` 21.00.
Payout: Dr `driver_payable:D` 16.00 / Cr `payout_clearing` 16.00; bank confirms → Dr `payout_clearing` / Cr `bank`.

**Same trip with a RM 5.00 platform-funded promo** — rider pays 16.00; driver still earns on the undiscounted fare:
Dr `rider_receivable:T` 16.00, Dr `expense:promo` 5.00 / Cr `driver_payable:D` 16.00, Cr `revenue:commission` 4.00, Cr `revenue:booking_fee` 1.00.

**Cash trip** — driver collects RM 21.00 in cash; platform records what the driver owes:
Dr `driver_commission_receivable:D` 5.00 / Cr `revenue:commission` 4.00, Cr `revenue:booking_fee` 1.00.

### Payout netting
Payout amount = `driver_payable` − `driver_commission_receivable` (netting transaction posted first).
If negative, the driver must settle the debt (FPX/DuitNow payment to the platform) before going online after a
threshold. **This must be structured as debt repayment, not stored value — legal confirmation required (REG-04).**

### Reconciliation (Temporal workflows, ADR-0008)
- Daily: PSP settlement report ↔ `psp_clearing` per transaction; bank statement ↔ `bank` and `payout_clearing`.
- Breaks raise ops tickets; resolution is always a new journal transaction with a reason code.
- Invariant monitors: global trial balance = 0; no rider receivable item (per trip) open > 7 days without a dunning state.

**Note (TSD refinement):** receivables are one account per rider with `subject_id = trip_id` on each entry and an
open-items table per trip, instead of one account per trip (~1M new accounts a day). Worked examples below keep `T`
for readability. Full posting templates: [payments and ledger TSD](../04-tsd/payments-ledger.md) §5.6.

## Consequences
**Positive** — complete audit trail; cash and digital handled uniformly; reconciliation is mechanical.
**Negative / risks** — chart of accounts and tax treatment depend on legal/finance positions (REG-05, REG-09);
Finance must co-own changes to posting rules (change control on the `ledger` service).

## Validation
- Property-based tests: random sequences of trips/refunds/promos/payouts always produce a zero trial balance.
- Replay a month of simulated trips; reproduce every driver's earnings statement from entries alone.
- Reconciliation drill with PSP sandbox settlement files including deliberate breaks.
