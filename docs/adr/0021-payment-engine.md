# ADR-0021: Payment engine — ledger of record, payment instructions, simulated rails

| | |
|---|---|
| Status | **Accepted** (2026-12-17, owner) |
| Date | 2026-12-17 |
| Deciders | Owner, Principal Architect; Finance to review the chart of accounts and the close |
| Related | ADR-0012 (double-entry ledger), ADR-0008 (Temporal), ADR-0018 (parameters, four-eyes), ADR-0017 (callers), PAY FSD §7, NFR §3 invariants 3–5, REG-04, REG-05, REG-06 |

## Context and problem statement

Payments phase 1 and slice A are built. Riders' cards are held and captured, refunds, vouchers, carried fees and
write-offs work, and every money event is posted to a double-entry, append-only ledger (ADR-0012). Money stops there.
- What the PSP captures sits in `psp_clearing` forever. Nothing settles it to a bank account or books the PSP's fee.
- Drivers' earnings accumulate in `driver_payable`. There are no payouts, no bank accounts and no statements.
- The ledger has no accounting periods, no reversal primitive, no manual journal and no Finance reports.
- Nothing reconciles the ledger against what a payment provider or bank says happened.

The owner decided on 2026-12-17 that **integration with real payment rails is not in this phase**. Instead, the
system must be a complete, enterprise-grade payment engine now: well-defined debit and credit accounts, a ledger
that Finance can close and report from, and every flow working end to end, with real rails added later as adapters
without redesign.

PAY-1 (PSP vendor) and PAY-2 (payout rail) therefore stop blocking design. They become the choice of which adapter
to write later.

## Decision drivers
1. **Correctness:** money is conserved, and every sen is explainable from journal entries years later (invariants 3–5).
2. **Completeness without vendors:** every flow runs end to end on simulated rails: pay-in, settlement, payout,
   return, dispute and reconciliation.
3. **Vendor neutrality:** a real PSP, bank or payout rail is one new adapter that passes a shared contract test
   suite, with no change to postings or workflows.
4. **Finance controls:** segregation of duties, four-eyes on manual journals and on the chart of accounts, period
   close, audit trail.
5. **Small volume, high correctness** (ADR-0012: about 70 entries per second at peak). Postgres and Temporal suffice.

## Considered options

| Option | Verdict |
|---|---|
| **Keep `payments` as the money-movement orchestrator and `ledger` as the book of record; add payment instructions, simulated rails, a governed chart of accounts, periods, reconciliation and reports** | **Chosen** |
| A third service (`treasury`) for bank accounts, settlement and reconciliation | Not yet. It splits one consistency boundary (a payout's reservation and its instruction) across services for no volume reason; revisit if Finance tooling grows |
| Adopt a ledger product (TigerBeetle, Formance) now | ADR-0012's reasons stand; the gaps are in process (periods, reconciliation, controls), not in the posting engine |
| Wait for real rails before building settlement and payouts | Rejected by the owner: the engine must be complete without them |

## Decision

### D1. Two services, clear roles
- **`ledger` is the book of record.** It holds the chart of accounts, the posting engine, accounting periods and
  close, reversals and manual journals, balances, reports and statements, and the invariant monitors.
- **`payments` moves money.** It owns payment methods, instructions, rails, bank accounts, payouts, settlement
  import, reconciliation, disputes and policy (debt, holds).
- Neither service is on the booking path (context map rule 2).
- `payments` never writes the ledger's tables. It produces events (outbox) or calls `PostTransaction` with an
  idempotent `external_ref`.

### D2. Every external movement is a payment instruction
- `payment_instructions(id, kind, direction, rail, party, amount, currency, idempotency_key, state, provider_ref,
  value_date, …)`.
- Kinds: `CAPTURE`, `MIT_CHARGE`, `REFUND`, `PAYOUT`, `COLLECTION` (a driver paying debt), `SETTLEMENT` (PSP to our
  bank), `RETURN`, `CHARGEBACK`.
- One state machine: `CREATED → SUBMITTED → ACCEPTED → SETTLED`, or `FAILED`, or `RETURNED` after `SETTLED`. Every
  change is a conditional update on version.
- **Each state change posts its journal**, always the same way per kind:
  - *Reserve* on submit: the money is set aside in a clearing account.
  - *Clear* on settle: from clearing to the bank or the party.
  - *Reverse* on fail or return: back where it came from.
- A workflow (Temporal) drives each instruction against its rail, with the instruction ID as the rail's idempotency
  key.
- Today's charges and refunds already follow this lifecycle. They are **mapped onto instructions** (one instruction
  per PSP call) rather than rewritten, so built behaviour does not change.

### D3. Rails behind ports, simulated locally
- Ports:
  - `Acquirer`: today's `psp.PSP`, plus settlement reports and disputes.
  - `PayoutRail`: submit batch, item status, account-name check, returns.
  - `BankStatements`: the platform's bank accounts' daily statement.
- **Local adapters are simulators, not mocks.** `devpsp` gains daily settlement reports (gross, fee, net, a value
  date T+1 business day) and disputes. A new `simrail` pays out with configurable delay. It uses test account numbers
  that fail, are returned after settling, or fail the name check. A new `simbank` keeps the platform's bank accounts
  and issues statements from what the rails did.
- Reconciliation therefore runs against real files and statements.
- One **contract test suite** per port runs against every adapter, so a vendor adapter is accepted by passing it.

### D4. A governed chart of accounts
- Accounts come from a **registry**. Each entry has:
  - a pattern (`driver_payable:{driver}`);
  - a class (`ASSET`, `LIABILITY`, `EQUITY`, `REVENUE`, `EXPENSE`) and its normal side;
  - whether its balance is maintained;
  - whether it may go negative;
  - its owner type.
- The registry is a four-eyes parameter set owned by Finance (ADR-0018). A posting to an account that matches no
  pattern is refused (`UNKNOWN_ACCOUNT`).
- ADR-0012's chart is the starting registry. It gains:
  - `bank:{operating|collection|payout}`;
  - `payout_clearing`, `settlement_clearing:{rail}` and `dispute_clearing:{rail}`;
  - `suspense` (money not yet explained);
  - `expense:psp_fees`, `expense:payout_fees` and `expense:chargebacks`;
  - `equity:opening` (opening balances of the simulated bank).
- Templates name accounts only through the registry.

### D5. Accounting periods and close
- Every journal has an **accounting date**: the business date in Malaysia time (MYT) of the event, and
  `occurred_at` keeps the exact time.
- **Daily close** runs after the watermark passes the cut-off plus a margin:
  - the trial balance for the day must be zero;
  - balances are snapshotted per account (`account_balances_daily`);
  - the day is locked.
- A late event for a closed day posts into the **open day**, with its original `occurred_at` and a
  `late_for` date. Nothing is back-dated into a closed day.
- **Month close** is a Finance action (four-eyes) after the month's reconciliations have no open breaks above a
  threshold. It produces the month's trial balance, balance sheet and P&L.

### D6. Corrections without edits
- Entries are never changed (ADR-0012).
- `Reverse(txn, reason)` posts the exact mirror of a journal, linked by `reverses`. A journal is reversed at most
  once.
- **Manual journals** are proposed and approved by two different Finance users through ops-bff, with a reason code,
  and audited (`ProposeAdjustment` / `ApproveAdjustment`, ADR-0012).
- Money that arrives unexplained goes to `suspense` and is moved out only by a manual journal or a reconciliation
  match.

### D7. Reconciliation, three-way and daily
- For each rail and day, three things are matched by `provider_ref` and amount:
  - instructions and the ledger;
  - the rail's report;
  - the bank statement.
- A match posts the settlement (for example `bank` net and `expense:psp_fees` against `psp_clearing` gross).
- An item still unmatched after the rail's settlement window becomes a **break**. Breaks are queued for Finance with
  an age and a suggested correcting journal. They are counted by age (`rh_recon_breaks{rail,age}`).
- A day is reconciled when it has no open breaks.

### D8. Payouts
- A daily batch reads ledger positions **as of the cut-off**. It nets commission debt, then applies the minimum
  (`PAY-P-03`).
- These are skipped and carried over:
  - drivers without a verified bank account, or within its cool-off (PAY-BR-08);
  - drivers under a hold: Finance, or trust-safety's `HOLD_PAYOUT`.
- It reserves into `payout_clearing`, submits one `PAYOUT` instruction per driver and clears or reverses on the
  outcome.
- Bank accounts are verified with the rail's name check and changed only with step-up: decided 2026-12-17, an **OTP
  re-check** in identity (a fresh code to the account's phone gives a 5-minute step-up token that payments requires
  to add or change a bank account), with the `PAY-P-04` cool-off and the name match.

### D9. Reports and statements
- `ledger` serves the trial balance, balance sheet and P&L for a closed day or month, and account history with
  running balance.
- It also serves driver statements (weekly and monthly, PAY-BR-11, as data; PDF later), with deduction lines that
  are configurable and empty until counsel (REG-06).
- Exports for Finance are CSV from the reader.

### D10. Controls and invariants
- **Monitors:** today's (trial balance, balance sums, receivable items, voucher and refund payables) plus these:
  - conservation: platform bank balances plus clearing accounts equal what the parties are owed or owe;
  - no instruction stuck in `SUBMITTED` beyond its rail's window;
  - every closed day has a zero trial balance.
- **Roles:** `finance` proposes and approves manual journals, holds and month close, and never both on one item. The
  services' DB roles keep the journal insert-only.

## Consequences

**Positive**
- Every flow works and can be tested end to end now, and Finance can close a day and a month.
- Real rails become adapter work with a test suite to pass.
- Settlement and payouts close the loop: money is conserved from the rider's card to the driver's bank, and a
  monitor proves it.

**Negative / risks**
- More moving parts: instructions, three simulators, close jobs, reconciliation.
- Simulated rails can drift from real ones. The contract suite and a review against the first vendor's sandbox
  mitigate this.
- The ledger tables change (accounting date, reversal link, period lock).
  - New journals get the new columns.
  - Existing rows get their accounting date once, from the migration run as the schema owner; the service's own
    role still cannot update journals.

## Validation
- Each slice is tested by unit tests, Postgres, Kafka and Temporal integration tests, and an e2e step.
  - The e2e run must show money conserved from a card capture to the driver's bank account, through settlement,
    payout and reconciliation.
  - It must also show a day closed with a zero trial balance.
- The contract test suites pass for every simulated adapter.
- **Reopen if** a vendor's model cannot fit the instruction state machine, or Finance needs a separate treasury
  service.

## Proposed build slices (replacing PAY FSD §7's B and C ordering; real rails and tax stay future)

| Slice | Covers |
|---|---|
| **E1 Ledger of record** | Chart-of-accounts registry (four-eyes), accounting date and daily close, reversal, manual journals (four-eyes, Finance), trial balance, balance sheet, P&L and account history |
| **E2 Instructions, settlement and reconciliation** | `payment_instructions` with today's captures and refunds mapped; `devpsp` settlement reports; `simbank` statements; three-way reconciliation, breaks queue, `suspense` |
| **E3 Payouts** | Bank accounts (name check, cool-off, step-up), daily batch with netting and holds (Finance and trust-safety `HOLD_PAYOUT`), `simrail` with failures and returns, `BANK_TRANSFER` refunds, driver statements as data |
| **E4 Collections and disputes** | Drivers paying commission debt by a simulated FPX/DuitNow checkout (PAY-FR-08); chargebacks through simulated disputes with evidence packs (PAY-FR-11) |
