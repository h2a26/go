# TSD — Payments and Ledger (`payments`, `ledger`)

| | |
|---|---|
| Status | Draft — collection model PAY-BR-20 (limited payment collection agent, proposed 2026-12-15); PSP vendor and payout rail not chosen (PAY open questions 1–2), so adapters keep the design provider-neutral. Phase 2 slice A (refunds, vouchers, carried fees, write-offs, receipts, invariant checks) specified for build |
| FSD | [Payments and earnings](../03-fsd/04-payments.md), [Pricing](../03-fsd/02-pricing.md) (fare lines), [Trip lifecycle](../03-fsd/01-trip-lifecycle.md) (fees) |
| ADRs | 0007, 0008, 0012, 0017 (callers), 0018 (parameters) |
| Stores | Aurora `ledger` cluster: schema `payments`, schema `ledger` (separate DB roles); Temporal namespaces `payments`, `payouts` |

## 1. Responsibilities

| Service | Does | Does not |
|---|---|---|
| `payments` | Payment methods (PSP tokens), pre-auth, capture, refunds, chargebacks, rider unpaid balances, driver debt status, bank accounts, payouts, e-invoices, PSP webhooks, settlement import and reconciliation | Compute fares (pricing), hold balances (ledger), block trips directly (emits status events) |
| `ledger` | Chart of accounts, posting engine, balances, earnings statements, watermark, invariant monitors | Talk to PSPs or banks, decide policy (debt limits, payouts) |

Neither service is on the booking path (context map rule 2). Both react to events; a PSP or ledger outage delays
money, never a trip.

## 2. API

### 2.1 `rh.payments.v1.PaymentsService` (gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `CreateSetupSession(owner, kind)` / `ConfirmMethod(session_id)` | rider-bff | PSP-hosted card entry with 3-D Secure; we receive a token only (PAY-FR-01). Calls `trust-safety.CheckRisk(ADD_CARD)` first: `STEP_UP` forces a 3-D Secure challenge, `DENY` refuses (SAF-BR-06) |
| `ListMethods` / `RemoveMethod` / `SetDefault` | rider-bff | One default per owner (PAY-BR-35), held by the index `one_default_method`. `SetDefault` and `RemoveMethod` lock the owner's active cards first, so two at once cannot leave two or none |
| `GetTripPayment(trip_id)` | BFFs, ops-bff | Charge state, amounts, attempts, refunds; with trip's fare lines it is the in-app receipt (PAY-FR-09) |
| `CreateSettlementCheckout(owner, purpose)` | rider-bff, driver-bff | FPX / DuitNow QR to settle a rider unpaid balance or driver commission debt (PAY-FR-08) |
| `RequestRefund(trip_id, reason, amount?, note, request_id)` | rider-bff, ops-bff | Rider request within `PAY-P-09`, or agent-initiated; `reason` must be in the catalog `PAY-P-14`; idempotent by `request_id`; starts the refund workflow (§5.9) |
| `ReviewRefund(refund_id, decision, liable_party, amount, destination)` | ops-bff | Agent decision within OPS role limits; four-eyes above `OPS-P-02`; `destination` must be allowed by `PAY-P-12` for the trip's method |
| `GetRefund(refund_id)` / `ListRefunds(filter)` | rider-bff (own trips), ops-bff (queue) | State, amount, destination, voucher id when issued, evidence refs (agents only) |
| `ListRefundReasons(audience)` | rider-bff, ops-bff | The active catalog `PAY-P-14` for the app's help page or the agent console |
| `GetOutstanding(rider_id)` | rider-bff | Carried fees and blocking balance (RID-FR-27) |
| `GetBankAccount` / `SetBankAccount(bank_code, account_number)` | driver-bff, rider-bff | Slice E3a (§5.14): step-up token, rail name check, driver name match, cool-off (PAY-BR-08, 27) |
| `ListPayouts(driver_id or day)` | driver-bff (own), ops-bff (Finance) | Slice E3b (§5.14): payouts and skips; a day's batch summary |
| `PlaceHold`, `RequestHoldRelease`, `ApproveHoldRelease`, `ListHolds` | ops-bff (Finance; `PlaceHold` also the safety lead) | Slice E3b (§5.14): payout holds, release four-eyes (PAY-BR-29) |
| `ConvertRefundToBank(refund_id, rider_id)` | rider-bff (own) | Slice E3c (§5.14): an unused, unexpired refund voucher paid out by bank transfer, once per refund (PAY-BR-31; `NO_BANK_ACCOUNT`, `VOUCHER_NOT_CONVERTIBLE`) |
| `RequestEInvoice(trip_id, tax_id, details)` | rider-bff | Within `PAY-P-07` (PAY-BR-12) |
| `GetAccountStatus(user_id)` | ops-bff | Unpaid balance, debt, blocks |
| `ListInstructions`, `ListSettlementBatches`, `ListBreaks`, `ResolveBreak`, `RunReconciliation` | ops-bff (Finance) | Slice E2 (§5.13) |

HTTP: `POST /webhooks/psp/{psp}` and `/webhooks/rail/{rail}` exposed through ALB + WAF (provider IP allowlist,
signature verification). The handler stores the event, deduplicates by provider event ID, and signals the workflow.
**Amounts and states are always re-read from the provider API**, never taken from the webhook body.

### 2.2 `rh.ledger.v1.LedgerService` (gRPC)

| RPC | Caller | Notes |
|---|---|---|
| `PostTransaction(external_ref, type, occurred_at, entries[], metadata)` | payments (netting, payouts, settlement), ledger's own consumers | Idempotent by `external_ref`; returns the existing transaction on replay |
| `ProposeAdjustment` / `ApproveAdjustment` | ops-bff | Manual journal with reason code; four-eyes; Finance role only |
| `GetBalances(account_codes[])` | payments, ops-bff | Balance-maintained accounts only |
| `GetDriverPosition(driver_id)` | payments, driver-bff | `payable`, `commission_receivable`, `net` |
| `GetEarnings(driver_id, from, to, granularity)` | driver-bff | Per trip, day, week with line breakdown (PAY-FR-06) |
| `GetStatement(driver_id, period)` | driver-bff | Weekly/monthly PDF source (PAY-BR-11) |
| `GetWatermark()` | payments payout workflow | Time before which all money events are posted (§5.7) |
| `ProposeAdjustment` / `ApproveAdjustment` / `RejectAdjustment` / `ListAdjustments` | ops-bff (Finance) | Slice E1 (§5.12): manual journal or reversal, four-eyes between two Finance users |
| `GetTrialBalance(date)`, `GetStatements(from, to)`, `GetAccountHistory(code, from, to)`, `ListAccounts(prefix)` | ops-bff (Finance) | §5.12; `final` when every day asked for is closed |
| `ListDays(from, to)`, `ProposeMonthClose` / `ApproveMonthClose`, `ListMonths` | ops-bff (Finance) | §5.12; month close also needs a clean reconciliation (§5.13) |
| `LookupJournals(account, refs[])`, `ReportReconStatus(days[])` | payments | Slice E2 (§5.13): the ledger leg of reconciliation, and the open breaks month close checks |
| `GetPayables(day)` | payments | Slice E3b (§5.14): each driver's closing and current payable and receivable for a closed day (`DAY_NOT_CLOSED`) |
| `GetDriverStatement(driver, from, to)` | driver-bff | Slice E3c (§5.14): statement as data (PAY-BR-11) |

`ErrorInfo.reason`: `UNBALANCED_TRANSACTION`, `UNKNOWN_ACCOUNT`, `INSUFFICIENT_BALANCE` (payout reservation),
`PSP_DECLINED`, `METHOD_NOT_CAPABLE`, `REFUND_EXCEEDS_CAPTURE`, `BANK_COOL_OFF`, `NAME_MISMATCH`, and for E1 `ADJUSTMENT_NOT_FOUND`,
`ADJUSTMENT_DECIDED`, `SAME_STAFF`, `ALREADY_REVERSED`, `NOT_REVERSIBLE`, `MONTH_NOT_READY`, `MONTH_NOT_PROPOSED`,
`JOURNAL_NOT_FOUND`, `DAY_UNBALANCED` (the close only), and for E2 `BREAK_NOT_FOUND`, `BREAK_RESOLVED`,
`ADJUSTMENT_REQUIRED`, `RECON_NOT_CURRENT`, `RECON_BREAKS_OPEN` (§5.13), and for E3 `STEP_UP_REQUIRED`,
`ACCOUNT_NOT_FOUND`, `LEGAL_NAME_MISSING`, `HOLD_NOT_FOUND`, `HOLD_RELEASED`, `NO_BANK_ACCOUNT`, `DAY_NOT_CLOSED` (§5.14).

### 2.3 Provider adapters (payments `internal/adapters`)
```go
type PSP interface {
    Capabilities(methodKind string) Caps            // supports_preauth, supports_recurring, supports_refund
    Authorise(ctx, AuthReq) (AuthResult, error)      // IdempotencyKey required on every mutating call
    Capture(ctx, CaptureReq) (CaptureResult, error)  // partial capture releases the remainder
    Void(ctx, VoidReq) error
    ChargeMIT(ctx, ChargeReq) (ChargeResult, error)  // merchant-initiated charge on a saved token
    Refund(ctx, RefundReq) (RefundResult, error)
    CreateCheckout(ctx, CheckoutReq) (Checkout, error) // FPX, DuitNow QR
    GetPayment(ctx, pspRef string) (PaymentStatus, error)
    VerifyWebhook(r *http.Request) (WebhookEvent, error)
    FetchSettlement(ctx, day civil.Date) (SettlementFile, error)
}
type PayoutRail interface {
    SubmitBatch(ctx, Batch) (RailBatchRef, error)
    GetItemStatus(ctx, ref string) (ItemStatus, error)
    VerifyAccountName(ctx, bank, accountNo string) (NameCheck, error)
}
```
Rules check `Caps`, never method names (PAY FSD §1). A contract test suite runs every adapter against its sandbox.

**Routing (`PAY-P-15`).** Adapters register by name at start; the `payments` parameter set maps
`(city, method kind) → adapter name`. A charge records the adapter that served it, and every later call on that
charge (capture, void, refund, status) goes to the same adapter whatever the routing says now, so a routing change
never strands a charge. A routing proposal naming an adapter that is not registered is refused (`Def.Change`). The
local build registers only `devpsp`, which gains `Refund` (full or partial, idempotent by key; a test card that
refuses refunds) for slice A.

## 3. Data model

### 3.1 Schema `payments`
```sql
CREATE TABLE payment_methods (
  id uuid PRIMARY KEY, owner_id uuid NOT NULL, owner_type text NOT NULL,     -- RIDER | DRIVER
  psp text NOT NULL, psp_token bytea NOT NULL,                              -- KMS-encrypted PSP token, never a PAN
  kind text NOT NULL, brand text, last4 text, exp_month smallint, exp_year smallint,
  fingerprint text,                                                         -- PSP card fingerprint (promo abuse, PRC-BR-11)
  caps jsonb NOT NULL, state text NOT NULL, is_default boolean NOT NULL DEFAULT false, created_at timestamptz NOT NULL
);

CREATE TABLE charges (
  id uuid PRIMARY KEY, trip_id uuid, rider_id uuid NOT NULL, method_id uuid,
  purpose text NOT NULL,          -- TRIP | TRIP_DIFF | CANCEL_FEE | RIDER_SETTLEMENT | DRIVER_SETTLEMENT
  state text NOT NULL,            -- §5.1 state machine
  authorised_minor bigint NOT NULL DEFAULT 0, captured_minor bigint NOT NULL DEFAULT 0,
  refunded_minor bigint NOT NULL DEFAULT 0, final_minor bigint,
  idempotency_key text NOT NULL UNIQUE,  -- e.g. trip:{id}:capture
  psp text, psp_ref text, auth_expires_at timestamptz,
  version int NOT NULL DEFAULT 0, created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL
);
CREATE UNIQUE INDEX one_charge_per_trip_purpose ON charges (trip_id, purpose) WHERE trip_id IS NOT NULL; -- invariant 4

CREATE TABLE charge_attempts (charge_id uuid NOT NULL, n int NOT NULL, op text NOT NULL,
  result text NOT NULL, psp_code text, at timestamptz NOT NULL, PRIMARY KEY (charge_id, n));

CREATE TABLE refunds (
  id uuid PRIMARY KEY, trip_id uuid NOT NULL, charge_id uuid REFERENCES charges,   -- null for cash trips
  amount_minor bigint NOT NULL, reason_code text NOT NULL,                        -- from the catalog PAY-P-14
  liable_party text NOT NULL,                                                     -- DRIVER | PLATFORM | GOODWILL
  destination text,                                                               -- ORIGINAL_METHOD | VOUCHER | BANK_TRANSFER; set at approval (PAY-P-12)
  review jsonb,                                                                   -- fare-review inputs, recomputed fare, evidence refs
  requested_by text NOT NULL, approved_by text, state text NOT NULL, psp_ref text, -- REQUESTED → IN_REVIEW → APPROVED → PAID | REJECTED
  request_id text NOT NULL UNIQUE, params_version text NOT NULL,                  -- the payments set behind window, limits, destination
  created_at timestamptz NOT NULL
);
CREATE UNIQUE INDEX one_open_refund_per_trip ON refunds (trip_id) WHERE state IN ('REQUESTED','IN_REVIEW','APPROVED');

CREATE TABLE chargebacks (id uuid PRIMARY KEY, charge_id uuid NOT NULL, psp_case_id text NOT NULL UNIQUE,
  amount_minor bigint NOT NULL, reason_code text, state text NOT NULL, evidence_uri text, due_at timestamptz);

CREATE TABLE rider_outstanding (                  -- what a rider owes, per originating trip (PAY-BR-05, 13, 17)
  trip_id uuid PRIMARY KEY, rider_id uuid NOT NULL,
  kind text NOT NULL,                               -- CARRIED_FEE (cash cancel/no-show) | FAILED_CHARGE
  amount_minor bigint NOT NULL,
  state text NOT NULL,                              -- OPEN | COLLECTING (on trip X) | SETTLED | WAIVED | WRITTEN_OFF
  collecting_trip_id uuid, opened_at timestamptz NOT NULL, closed_at timestamptz
);
CREATE INDEX rider_outstanding_open ON rider_outstanding (rider_id) WHERE state IN ('OPEN','COLLECTING','WRITTEN_OFF');

CREATE TABLE driver_debt_status (
  driver_id uuid PRIMARY KEY, net_debt_minor bigint NOT NULL,              -- receivable − payable, if positive
  over_limit_since timestamptz, cash_allowed boolean NOT NULL, online_blocked boolean NOT NULL,
  ledger_txn_seen uuid NOT NULL, updated_at timestamptz NOT NULL           -- last JournalPosted applied
);

CREATE TABLE bank_accounts (
  id uuid PRIMARY KEY, driver_id uuid NOT NULL, bank_code text NOT NULL,
  account_no_enc bytea NOT NULL, account_no_bidx bytea NOT NULL,           -- P0: KMS field encryption + blind index
  holder_name_enc bytea NOT NULL, name_match text NOT NULL, cool_off_until timestamptz NOT NULL,
  state text NOT NULL, created_at timestamptz NOT NULL
);
CREATE UNIQUE INDEX one_active_bank_account ON bank_accounts (driver_id) WHERE state = 'ACTIVE';

CREATE TABLE payout_batches (id uuid PRIMARY KEY, business_date date NOT NULL UNIQUE, cutoff_at timestamptz NOT NULL,
  state text NOT NULL, rail_ref text);
CREATE TABLE payouts (id uuid PRIMARY KEY, batch_id uuid NOT NULL, driver_id uuid NOT NULL, bank_account_id uuid NOT NULL,
  amount_minor bigint NOT NULL, state text NOT NULL, rail_item_ref text, failure_code text,
  UNIQUE (batch_id, driver_id));

CREATE TABLE einvoices (id uuid PRIMARY KEY, subject_type text NOT NULL, subject_id uuid NOT NULL, kind text NOT NULL,
  tax_id_enc bytea, lhdn_uuid text, state text NOT NULL, submitted_at timestamptz, validated_at timestamptz,
  UNIQUE (subject_type, subject_id, kind));

CREATE TABLE provider_events (provider text NOT NULL, event_id text NOT NULL, payload bytea NOT NULL,
  received_at timestamptz NOT NULL, processed_at timestamptz, PRIMARY KEY (provider, event_id));

-- slice E2 (§5.13)
CREATE TABLE payment_instructions (
  id uuid PRIMARY KEY, kind text NOT NULL,          -- CAPTURE | MIT_CHARGE | REFUND (PAYOUT, COLLECTION later)
  direction text NOT NULL, rail text NOT NULL, party_type text NOT NULL, party_id uuid NOT NULL,
  amount_minor bigint NOT NULL CHECK (amount_minor > 0), currency char(3) NOT NULL DEFAULT 'MYR',
  idempotency_key text NOT NULL UNIQUE, source_type text NOT NULL, source_id uuid NOT NULL, ledger_ref text NOT NULL,
  state text NOT NULL,                              -- SUBMITTED | ACCEPTED | SETTLED | FAILED
  provider_ref text, failure_code text, accepted_at timestamptz, batch_id text, value_date date,
  created_at timestamptz NOT NULL, updated_at timestamptz NOT NULL);
CREATE UNIQUE INDEX instruction_by_provider_ref ON payment_instructions (rail, provider_ref);
CREATE TABLE settlement_batches (rail text NOT NULL, batch_id text NOT NULL, value_date date NOT NULL,
  gross_minor bigint NOT NULL, fee_minor bigint NOT NULL, net_minor bigint NOT NULL, unexplained_minor bigint NOT NULL,
  bank_account text, bank_ref text, imported_at timestamptz NOT NULL, PRIMARY KEY (rail, batch_id));
CREATE TABLE settlement_lines (rail text NOT NULL, batch_id text NOT NULL, line int NOT NULL, provider_ref text NOT NULL,
  kind text NOT NULL, gross_minor bigint NOT NULL, fee_minor bigint NOT NULL, net_minor bigint NOT NULL,
  instruction_id uuid, match text NOT NULL,         -- MATCHED | AMOUNT_MISMATCH | UNKNOWN
  PRIMARY KEY (rail, batch_id, line));
CREATE TABLE bank_lines (account text NOT NULL, bank_ref text NOT NULL, value_date date NOT NULL,
  amount_minor bigint NOT NULL, reference text NOT NULL, rail text, batch_id text, imported_at timestamptz NOT NULL,
  PRIMARY KEY (account, bank_ref));
CREATE TABLE ledger_expectations (external_ref text PRIMARY KEY, account text NOT NULL, debit_minor bigint NOT NULL,
  credit_minor bigint NOT NULL, subject_date date NOT NULL, created_at timestamptz NOT NULL, confirmed_at timestamptz);
CREATE TABLE recon_breaks (id uuid PRIMARY KEY, kind text NOT NULL, rail text NOT NULL, subject text NOT NULL,
  amount_minor bigint NOT NULL, subject_date date NOT NULL, detected_at timestamptz NOT NULL,
  state text NOT NULL,                              -- OPEN | RESOLVED
  resolution text, journal_ref text, note text, resolved_by text, resolved_at timestamptz, UNIQUE (kind, subject));
-- plus outbox, processed_events (conventions §4)
```

### 3.2 Schema `ledger`
```sql
CREATE TABLE accounts (
  id uuid PRIMARY KEY, code text NOT NULL UNIQUE,   -- e.g. driver_payable:{driver_id}, revenue:commission
  kind text NOT NULL, owner_type text, owner_id uuid, currency char(3) NOT NULL DEFAULT 'MYR',
  normal_side text NOT NULL, balance_maintained boolean NOT NULL, created_at timestamptz NOT NULL
);

CREATE TABLE journal_transactions (                 -- partitioned monthly by id (UUIDv7)
  id uuid PRIMARY KEY, external_ref text NOT NULL, type text NOT NULL, template_version int NOT NULL,
  occurred_at timestamptz NOT NULL, posted_at timestamptz NOT NULL, metadata jsonb NOT NULL
);
CREATE TABLE journal_refs (external_ref text PRIMARY KEY, txn_id uuid NOT NULL);   -- idempotency (not partitioned)

CREATE TABLE ledger_entries (                       -- partitioned monthly by txn_id
  txn_id uuid NOT NULL, line smallint NOT NULL, account_id uuid NOT NULL,
  direction char(1) NOT NULL CHECK (direction IN ('D','C')), amount_minor bigint NOT NULL CHECK (amount_minor > 0),
  line_kind text NOT NULL,                          -- FARE | SURGE | TOLL | WAITING | TOPUP | COMMISSION | BOOKING_FEE | PROMO | ...
  subject_id uuid,                                  -- trip, payout or charge this line is about
  PRIMARY KEY (txn_id, line)
);
CREATE INDEX ledger_entries_account ON ledger_entries (account_id, txn_id);

CREATE TABLE account_balances (account_id uuid PRIMARY KEY, balance_minor bigint NOT NULL, version bigint NOT NULL);

CREATE TABLE receivable_items (                     -- open items per trip for rider_receivable (mirrors rider_outstanding in money terms)
  trip_id uuid PRIMARY KEY, rider_id uuid NOT NULL, original_minor bigint NOT NULL, open_minor bigint NOT NULL,
  opened_at timestamptz NOT NULL, closed_at timestamptz
);
CREATE INDEX receivable_open ON receivable_items (opened_at) WHERE open_minor > 0;

CREATE TABLE driver_earnings_daily (                -- read model for PAY-FR-06, rebuilt from entries if needed
  driver_id uuid NOT NULL, business_date date NOT NULL, line_kind text NOT NULL, amount_minor bigint NOT NULL,
  trips int NOT NULL, PRIMARY KEY (driver_id, business_date, line_kind)
);
-- DB grants: the ledger role has INSERT/SELECT only on journal_transactions, journal_refs, ledger_entries.
```

**Refinement of ADR-0012:** `rider_receivable` is one account **per rider**, not per trip (a per-trip account would
create ~1M accounts a day). Each entry carries `subject_id = trip_id`, and `receivable_items` tracks open amounts per
trip, so "no receivable open > 7 days without dunning" is still a simple query. Hot platform accounts
(`revenue:*`, `expense:*`, `psp_clearing:*`, `tax_payable:*`) are not balance-maintained (ADR-0012); their balances are
aggregated from entries.

## 4. Events

| Produces | Topic | Producer |
|---|---|---|
| `ChargeAuthorized`, `ChargeCaptured`, `ChargeFailed{stage: AUTH|CAPTURE|FINAL}`, `ChargeVoided`, `Refunded`, `ChargebackOpened/Closed`, `SettlementPaid`, `ItemWrittenOff` | `payment.charge.lifecycle.v1` | payments (outbox) |

`ItemWrittenOff{rider_id, trip_id, kind, amount_minor, params_version}` (key `trip_id`) is written by the write-off job
(§5.10); the ledger posts bad-debt expense. `ChargeCaptured.allocations[].recovery` marks money for an item already
written off, which the ledger books as recovery income instead of against the receivable.

`Refunded{refund_id, trip_id, rider_id, driver_id, charge_id?, amount_minor, commission_minor, reason_code,
liable_party, destination, voucher_expires_at?, psp_ref?, params_version}` is written when the money is owed: after `PSP.Refund` succeeds
for `ORIGINAL_METHOD`, at approval for `VOUCHER`. Consumers: ledger (journal), pricing `prc-voucher` (issues the
voucher when `destination = VOUCHER`), notification (driver notice when `liable_party = DRIVER`; until notification
exists the driver sees it in earnings), trust-safety (refund-abuse signals).
| `PayoutRequested`, `PayoutSettled`, `PayoutFailed` | `payment.payout.lifecycle.v1` | payments (outbox) |
| `SettlementBatchReconciled{rail, batch_id, value_date, payments_minor, refunds_minor, fees_minor, unexplained_minor, net_minor}`, `BankLineReconciled{account, bank_ref, value_date, amount_minor, rail?, batch_id?}` | `payment.settlement.v1` (new, key `rail` or `account`) | payments (outbox), slice E2 (§5.13) |
| `RiderOutstandingChanged{rider_id, items[trip_id, kind, amount, state], blocked, blocking_minor}`, `DriverDebtStatusChanged{driver_id, cash_allowed, online_blocked, net_debt_minor}` | `payment.account.status.v1` (new, key `user_id`) | payments (outbox) |
| `Notice` (action required, receipts) | `device.outbound.v1` | payments (outbox) |
| `JournalPosted{txn_id, type, accounts[], subject_ids[]}` | `ledger.journal.posted.v1` | ledger (outbox) |

| Consumes | Group | Effect |
|---|---|---|
| `trip.trip.lifecycle.v1` `TripRequested` | `pay-auth` | Start `AuthoriseWorkflow` for cashless methods |
| `trip.trip.lifecycle.v1` `PaymentMethodChanged` | `pay-auth` | Signal it: re-authorise or switch to cash |
| `trip.trip.lifecycle.v1` `FareFinalized` | `pay-capture` | Start `CaptureWorkflow` (or nothing for cash) |
| `trip.trip.lifecycle.v1` `TripCancelled` | `pay-capture` | Void the hold; charge a cashless cancellation fee, or open a `CARRIED_FEE` item for a cash rider (§5.4); release items this trip was collecting |
| `trip.trip.lifecycle.v1` `TripRequested` | `pay-outstanding` | Mark the carried items listed in the quote `COLLECTING` on this trip |
| `ledger.journal.posted.v1` (driver accounts) | `pay-debt` | Recompute `driver_debt_status` (§5.5) |
| `safety.case.lifecycle.v1` `RiskFlagged{HOLD_PAYOUT}` | `pay-risk` | Set or clear a payout hold for the driver (SAF-BR-03) |
| `trip.trip.lifecycle.v1` `FareFinalized`, `TripCancelled` | `led-trip` | Completion and fee journals (§5.6) |
| `payment.charge.lifecycle.v1` | `led-pay` | Capture, refund, chargeback, write-off journals |
| `payment.payout.lifecycle.v1` | `led-payout` | Payout journals: reserved, paid, reversed, returned; refund transfers: sent, paid, redirected (§5.14) |
| `payment.settlement.v1` | `led-settle` | Settlement batch and bank line journals (§5.13) |
| `pricing.promo.lifecycle.v1` `VoucherIssued`, `VoucherExpired`, `VoucherCancelled` | `led-voucher` | Refund payable → voucher liability; voucher liability released on expiry (§5.6); back to refund payable when the rider converts it (§5.14) |

Consumers of `payment.account.status.v1`: **trip** keeps a local `rider_payment_blocks` copy (from `blocked`) and rejects
`CreateTrip` with `UNPAID_BALANCE` (PAY-BR-05) without calling payments; **pricing** keeps the carried items per rider
to add the "previous cancellation fee" line to quotes (pricing TSD §5.1); **driver-supply** uses
`DriverDebtStatusChanged` for online eligibility (DRV-BR-01) and writes a `cash_ok` bit into `drv:{id}`, which dispatch
filters on (DSP-BR-08).

## 5. Key algorithms

### 5.1 Trip charge state machine
```mermaid
stateDiagram-v2
  [*] --> AUTHORIZING: TripRequested, cashless
  AUTHORIZING --> AUTHORIZED
  AUTHORIZING --> AUTH_FAILED
  AUTH_FAILED --> AUTHORIZING: rider picks another method
  AUTH_FAILED --> SWITCHED_TO_CASH: rider picks cash
  AUTH_FAILED --> VOIDED: trip cancelled at deadline
  AUTHORIZED --> CAPTURING: FareFinalized
  AUTHORIZED --> VOIDED: TripCancelled, no fee
  CAPTURING --> CAPTURED
  CAPTURING --> RETRYING: PSP failure
  RETRYING --> CAPTURED
  RETRYING --> UNPAID: schedule PAY-P-02 exhausted
  UNPAID --> SETTLED: rider pays via FPX, DuitNow or a new card
  UNPAID --> WRITTEN_OFF: collections exhausted
  CAPTURED --> REFUNDED: full or partial refund
  CAPTURED --> CHARGEBACK
```
Every transition is a conditional update on `(id, state, version)`; the workflow is the only writer.

### 5.2 AuthoriseWorkflow (`auth-{trip_id}`)
1. `PSP.Authorise(token, PAY-P-01 × upfront total, key=trip:{id}:auth)` — runs in parallel with dispatch.
2. Declined or 3-D Secure challenge required → `ChargeFailed{stage=AUTH}`; trip sets a 2-min action deadline and tells
   the rider (trip TSD §4). The workflow waits for a `PaymentMethodChanged` signal: new card → step 1 with
   key `trip:{id}:auth:{n}`; cash → `SWITCHED_TO_CASH`. Trip's sweeper cancels the trip at the deadline (PAY-BR-02).
3. Methods without `supports_preauth` skip to `AUTHORIZED` with `authorised_minor = 0` (charged at capture).

### 5.3 CaptureWorkflow (`capture-{trip_id}`) — protects invariant 4
```
final := FareFinalized.rider_total
if final <= authorised:   PSP.Capture(final, key=trip:{id}:capture)              // remainder released
else:                     PSP.Capture(authorised, key=trip:{id}:capture)
                          if caps.supports_recurring: PSP.ChargeMIT(final-authorised, key=trip:{id}:diff)
                          else: diff becomes unpaid (receivable item stays open)
on failure: retry on PAY-P-02 schedule with Temporal timers; if the hold expired, use ChargeMIT(final, key=trip:{id}:capture-mit)
exhausted: state UNPAID, ChargeFailed{stage=FINAL}, rider_outstanding FAILED_CHARGE item, RiderOutstandingChanged{blocked=true}
```
- The Temporal workflow ID (`capture-{trip_id}`, reuse policy *reject duplicate*) and PSP idempotency keys make
  replayed `FareFinalized` events harmless (PAY acceptance criterion 3).
- Before any retry after a timeout, the activity first calls `PSP.GetPayment` with the idempotency key to learn
  whether the earlier attempt succeeded.
- Driver earnings were already credited at `FareFinalized` (PAY-BR-04); capture failure only changes who owes whom.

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
     items → `SETTLED` at once. `TripCancelled` (including no driver found) → items back to `OPEN`.
     **Cashless allocation:** each capture of the trip (`TRIP`, then `TRIP_DIFF`) pays the trip's `COLLECTING` items
     first, oldest first, each one only whole; what is left is allocated to the trip itself. `ChargeCaptured.allocations`
     lists them, so the ledger closes each earlier trip's receivable, and the items paid are `SETTLED` in the same
     transaction. If the schedule runs out (`UNPAID`), items not yet paid go back to `OPEN` and the `FAILED_CHARGE`
     item is what is left of the trip alone, so nothing is owed twice.
     **Refunds** of the trip are limited to what was paid for it, less its carried fees (those belong to the earlier
     trips).
  4. If an item was closed in the meantime (e.g. waived by an agent), the collected amount is refunded automatically
     as a platform-liable refund — a rider never pays an item twice.
  5. A driver reporting "rider didn't pay" (DRV-FR-08) opens an ops case; if confirmed, the driver's collection
     posting is reversed and the items return to `OPEN`.
- Platform-paid compensation (PAY-BR-02 cancellation, fee payer `PLATFORM`): no charge; ledger template only.

### 5.5 Driver debt status (PAY-BR-09)
On `JournalPosted` touching `driver_payable:{d}` or `driver_commission_receivable:{d}`:
`GetDriverPosition(d)` → `net_debt = max(0, receivable − payable)`;
`cash_allowed = net_debt ≤ PAY-P-05`; `over_limit_since` set when first above; `online_blocked = now − over_limit_since ≥ PAY-P-06`.
A 15-min timer job re-evaluates drivers with `over_limit_since` set (time alone can flip `online_blocked`).
Emit `DriverDebtStatusChanged` only when a flag changes. Ignore events whose `txn_id` sorts before `ledger_txn_seen`
(UUIDv7 order) — position is re-read, so ordering only avoids needless work.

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

### 5.7 Daily payout (`payout-batch-{business_date}`, Temporal schedule 02:00 MYT)
*Superseded by §5.14 (slice E3): payouts read a closed day's balances, and every payout is a payment instruction. Kept for the history of the design.*
1. Cut-off = 00:00 MYT. Wait until `ledger.GetWatermark() ≥ cutoff + 5 min` (covers outbox and consumer lag, HLA F12).
   Watermark = min over the ledger's consumed partitions of the last posted event time, counting a partition with zero
   lag as "now".
2. For each driver, take balances **as of the cut-off** (current balance minus entries posted for events after the
   cut-off), so the payout does not depend on when the job runs and can be recomputed later. If payable > 0, post
   netting (`n = min(payable, receivable)`); amount = payable − n.
3. Skip if amount < `PAY-P-03`, no `ACTIVE` bank account, within `cool_off_until` (PAY-BR-08), or a payout hold is
   active (Finance, or trust-safety `RiskFlagged{HOLD_PAYOUT}`, SAF-BR-03); carried to tomorrow.
4. Reserve (`INSUFFICIENT_BALANCE` → skip), insert `payouts` row, `PayoutRequested`.
5. `PayoutRail.SubmitBatch` with idempotency key = batch ID; poll and webhook → per-item `PayoutSettled` /
   `PayoutFailed` → settle or reverse the reservation. Failed bank details → driver notified, account set `INVALID`.

### 5.8 Reconciliation (`recon-{provider}-{date}`, daily)
Import the settlement file → `settlement_lines` → match by `provider_ref` to captures, refunds, chargebacks and
payouts → post settlement journals for matches → unmatched after T+3 business days become ops tickets with the
suggested correcting journal. Invariant monitors (nightly on the reader): trial balance = 0 per day partition;
`account_balances` equals the sum of entries for a 1% sample (100% weekly); open receivables > 7 days without dunning.
Slice A adds: no `voucher_liability:*` or `refund_payable:*` account below zero for more than an hour (a refund and
its voucher are posted by different consumer groups, so a moment below zero is expected); no trip's receivable item
paid more than it owed for more than an hour (a carried fee collected twice, a capture applied twice). Each check
reports a count per check as a metric and logs each violation (account code or trip ID, never a person's details);
the trial balance and balance checks run over every entry locally, where the volume is small.

### 5.9 Refunds (`refund-{refund_id}`, PAY-BR-06, 14–16)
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
  AP --> DRV["liable DRIVER: notify driver<br/>with evidence and appeal"]
```
- **Inputs:** `trip.GetTrip` gives the snapshot, actuals, flags (`LOW_MATCH_CONFIDENCE`, `UNPLANNED_TOLL`) and the
  payment method; the parameter set gives the window, limits and destinations, and its version is stored on the row.
- **Fare review** (reasons whose `fare_review` is not `NONE`) reads `trip.GetFareInputs` and calls
  `pricing.ReviewFare`, which replays the `FinalizeFare` computation with the stored snapshot
  and actuals and the original parameter versions, changing only the disputed input, and writes nothing. It is
  approved automatically, with the reason's liable party and the default destination, only when all hold: the
  replay reproduces the trip's final total, the correction has evidence, the difference is positive, at most
  `PAY-P-11` for the trip's city and at most what is refundable. Otherwise the refund waits for an agent with the
  review stored as a suggestion (no automatic rejection). A trip without stored inputs (finalised before they were
  kept, or `FALLBACK`) goes to an agent. The commission share is the replay's commission difference. Corrections:
  planned-route distance instead of an unexplained detour, unplanned tolls removed, waiting time recomputed from the
  driver's GPS at pickup. The refund is the difference. Evidence (trace, matched route, timestamps) is stored in `review`.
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
  `BANK_TRANSFER` → the payout rail (slice C; not offered until it exists). No rider balance is ever created (REG-04).
- **Driver recovery:** a DRIVER-liable refund debits `driver_payable`; if the driver was already paid, the balance goes
  negative and is netted from later earnings at payout (§5.7) and counts toward their debt position (§5.5). The driver
  is notified with the reason and evidence and can appeal; an upheld appeal posts the reverse as a PLATFORM refund.
- Abuse controls: refund rate per rider and per payment fingerprint feeds trust-safety (`Refunded` events); before
  auto-approval the workflow calls `trust-safety.CheckRisk(REFUND)`, and anything but `ALLOW` sends the request to an
  agent; repeated goodwill requests go to an agent instead of auto-approval.

### 5.10 Write-off (PAY-BR-17)
A nightly job writes off `FAILED_CHARGE` items older than `PAY-P-10`: item `WRITTEN_OFF` (`written_off_at` kept),
`ItemWrittenOff`, posting above. The rider **stays blocked**: written-off items still count in `GetOutstanding` and
`blocked`. If they pay later (`PayOutstanding` takes `OPEN` and `WRITTEN_OFF` items), the allocation for a
written-off item is marked `recovery` and posted as recovery income; the block lifts. A declined settlement puts an
item back as it was (`OPEN` or `WRITTEN_OFF`).
Carried fees are never written off while the rider keeps booking (they are collected on the next trip); a rider who
never books again has their carried items written off at `PAY-P-10` too, and they are collected if the rider returns.
Driver commission debt is written off only after deactivation and `PAY-P-10`; a returning driver must settle first.
Grab does not publish its internal write-off rules; this follows its published practice of restricting accounts
with unpaid fees, plus standard accounting (bad-debt expense, recovery income).

### 5.11 E-invoices (REG-08, provisional)
`einvoice-{doc}` workflow: build the document from trip, fare lines and tax details → submit to LHDN MyInvois →
wait for validation (signal or poll) → store the LHDN UUID and send the rider a copy. Riders without a request are
covered by the consolidated monthly document if REG-08 confirms that model. Driver documents follow the payout cycle.

### 5.12 Ledger of record (slice E1, ADR-0021 D4–D6, D9; PAY-FR-14, PAY-BR-21..23)

**Chart of accounts (`PAY-P-17`, set `ledger.chart`, four-eyes, Finance).** One entry per account kind:
`prefix` (an owned kind such as `driver_payable`, where the code is `prefix:{owner uuid}`) or `code` (a platform
account such as `revenue:commission`), with `name`, `class` (`ASSET`, `LIABILITY`, `EQUITY`, `REVENUE`, `EXPENSE`),
`normal_side`, `report_line` (the statement line it adds to) and `gl_code` (Finance's general ledger, for exports).
- The structure of what the templates post (kind, class, side, owner type, maintained) is code (`postings.Describe`).
- The set must list every kind and code the code posts to, with the same class and side, so it cannot drift.
  Finance may rename, regroup, give GL codes and **add platform accounts** for manual journals.
- A posting to a platform code not in the active chart is refused with `UNKNOWN_ACCOUNT`.
- Proposals and approvals are Finance's: the ledger's parameter policy lets `finance`, not `admin`, write.

**Accounting date.** `journal_transactions` gains `accounting_date`, `late_for` and `reverses`.
- `ledger_period(closed_through)` is one row. Posting reads it `FOR SHARE`, and the day close takes it `FOR UPDATE`,
  so a post and a close never interleave.
- The accounting date is the MYT date of `occurred_at`. If that day is already closed, it is `closed_through + 1`,
  and `late_for` keeps the real date.
- Migration 0004 sets the date on existing journals once, as the schema owner. The service's role still cannot
  update journals.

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

### 5.13 Instructions, settlement and reconciliation (slice E2, ADR-0021 D2, D3, D7; PAY-FR-10, PAY-BR-24..26)

**Payment instructions** (table `payment_instructions`, PAY-BR-24). Every money call to a rail is one instruction.
- Built kinds: `CAPTURE` (from a hold), `MIT_CHARGE` (a saved card), `REFUND` (to the card). `PAYOUT` and
  `COLLECTION` come with E3 and E4. Each records direction (`IN`, `OUT`), rail (the adapter), party (the rider),
  amount, the PSP idempotency key (unique), its source (`CHARGE` or `REFUND` and its ID) and the ledger journal the
  movement posts (`charge:{id}:capture`, `refund:{id}`).
- Lifecycle `SUBMITTED → ACCEPTED → SETTLED`, or `SUBMITTED → FAILED`. `CREATED` is kept for batch kinds (E3), which
  are prepared before they are sent. `RETURNED` (after `SETTLED`) comes with payouts.
  - The instruction is written `SUBMITTED` (idempotent on the key) **before** the PSP call.
  - A definite answer moves it to `ACCEPTED` (with the PSP's reference and time) or `FAILED` (with the decline code).
  - An error leaves it `SUBMITTED`; the retry uses the same key, so the PSP answers once.
  - Every change is a conditional update on `(id, state)`.
- Today's charge and refund code is unchanged: the instruction is recorded around the PSP call, next to it
  (`app.Service.call`). A decline is still a decline; captures and refunds post their journals as before.
- Instructions start with E2: movements made before it have none and are not reconciled.

**Rail ports** (`internal/rails`). The `Acquirer` port gains settlement next to `psp.PSP`; the bank is a port of its own.
```go
type Settlements interface {      // what an acquirer settles to us
    Rail() string
    Batches(ctx, after string) ([]BatchHeader, error)   // batches cut after the cursor, oldest first
    Batch(ctx, id string) (Batch, error)                // lines: provider ref, PAYMENT | REFUND, gross, fee, net
}
type BankStatements interface {
    Accounts() []string                                  // the platform's accounts at this bank (operating)
    Statement(ctx, account string, day civil.Date) (Statement, error)  // lines: bank ref, value date, amount ±, reference
}
```
One contract test suite per port (`rails/railtest`) runs against every adapter; the simulators pass it.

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

### 5.14 Payouts, bank accounts and bank-transfer refunds (slice E3, ADR-0021 D3, D8, D9; PAY-FR-07, PAY-BR-07, 08, 10, 11, 27..31)

E3 replaces §5.7's design (a watermark and live balances) with one built on E1 and E2. Payouts read the balances of
a **closed day**, which are fixed (PAY-BR-22), so no watermark is needed. Every payout is a payment instruction
(§5.13). Built in three parts: **E3a** (step-up, bank accounts, the payout rail), **E3b** (the daily batch, holds,
failures and returns, payout reconciliation) and **E3c** (bank-transfer refunds, statements).

**Step-up (E3a, identity §5.5).** `identity.StartStepUp(purpose)` and `CompleteStepUp(challenge_id, code)` are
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

**Bank accounts (E3a, PAY-BR-27).** Table `bank_accounts`.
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

**Payout rail (E3a, ADR-0021 D3).** Port `rails.PayoutRail`:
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

**Daily batch (E3b, PAY-BR-28).** Leader job `payments:payout-batch`, checked every minute.
- It makes the batch for day D once `PAY-P-21` (02:00 MYT) has passed on D+1 and the ledger has closed D. The
  `payout_batches` row (day primary key) makes the batch happen once; each driver's `payouts` row is unique per day,
  so a batch cut short is finished by the next run. The first batch is of the latest due day: days before it are
  not paid by batch. A day before the ledger's first journal was never open, so `GetPayables` answers it empty.
- `ledger.GetPayables(day)` returns, in pages of 500 by driver ID, each driver's closing `driver_payable` and
  `driver_commission_receivable` of the closed day, and their current balances.
  - `available = min(closing payable, current payable)`, so a reversal posted since the close is never paid out.
  - `netting = min(available, closing receivable, current receivable)`, `amount = available − netting`.
- Every driver with `available > 0` gets a `payouts` row:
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
  - Each is marked `SUBMITTED` before the call and `ACCEPTED` with the rail's reference after it, the same as E2's
    `call`. A retry sends the same item to the same account.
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

**Holds (E3b, PAY-BR-29).** Table `payout_holds`.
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

**Bank-transfer refunds (E3c, PAY-BR-31).**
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

**Statements (E3c, PAY-BR-10, 11, D9).** `ledger.GetDriverStatement(driver, from, to)`, at most 93 days, built from
the lines on the driver's own two accounts (`driver_payable`, `driver_commission_receivable`):
- the opening (end of the day before `from`) and closing net amount owed (payable minus receivable);
- earnings by line kind (fares, commission, top-ups, refund recoveries, adjustments); netting moves money between
  the two accounts and so nets to nothing;
- deductions: empty until REG-06 (statutory deductions will be lines of their own);
- payouts: paid (`PAYOUT` lines), returned (`PAYOUT_RETURN` lines);
- so `opening + earnings − deductions − paid + returned = closing` holds by construction; `provisional` while a day
  of the period is not closed.

driver-bff `GET /v1/statements?period=WEEK|MONTH&start=` serves the week (Monday to Sunday) or month (MYT),
`STATEMENT_PERIOD` otherwise. A period not over yet is `provisional` too. The PDF comes later.

**Not in E3:** real payout rails; instant cash-out (PAY-FR-13); collections and disputes (E4); the notification of a
bank-account change (logged until notification exists); the app screens (Figma first).

### 5.15 Collections and chargebacks (slice E4, ADR-0021 D2, D3; PAY-FR-08, 11, PAY-BR-32..34)

Owner decisions 2026-12-18: a driver pays any part of their debt of at least `PAY-P-22` (RM 10); riders use the same
checkout for a blocking balance; a lost chargeback is the platform's and the card is removed; disputes are contested
automatically unless Finance accepts first. Built in two parts: **E4a** the checkout, **E4b** chargebacks.

**Checkout (E4a, PAY-BR-32).** The PSP port gains an optional `psp.Checkouts`:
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
    `request_id`; one open checkout per owner (a new one cancels the old at the PSP's side by letting it lapse).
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

**Chargebacks (E4b, PAY-BR-33, 34).** The PSP port gains an optional `psp.Disputes`: `Disputes(after) → events
{seq, case_id, payment_ref, amount, fee, reason, state OPENED|WON|LOST, due_at}`, `SubmitEvidence(case_id, pack)` and
`AcceptDispute(case_id)`. The stand-in opens one from its sandbox (`POST /sandbox/disputes {payment_ref, reason,
outcome}`), decides a contested case one business day after the evidence (by `outcome`; an uncontested one is
lost at its deadline) and books the debit, fee and any reversal in its settlement batches.
- Job `payments:dispute-events` (every minute) reads the feed from `dispute_cursor` and applies each event once:
  - **OPENED**: a `chargebacks` row (migration 0013: case, charge, trip, amount, fee, reason, state
    `OPEN → SUBMITTED → WON | LOST`, or `ACCEPTED → LOST`, `due_at`, the pack as JSON); instruction kind
    `CHARGEBACK` (`OUT`); `ChargebackOpened`; ledger `cb:{id}:debit` (`{id}` the chargeback's, not the provider's case): Dr `dispute_clearing:{psp}`, Cr
    `psp_clearing:{psp}` (amount), and Dr `expense:chargebacks`, Cr `psp_clearing:{psp}` (fee).
  - **WON**: `cb:{id}:won`: Dr `psp_clearing:{psp}`, Cr `dispute_clearing:{psp}`.
  - **LOST**: `cb:{id}:lost`: Dr `expense:chargebacks`, Cr `dispute_clearing:{psp}`; the card is removed (state
    `REMOVED`, reason `CHARGEBACK`). `ChargebackClosed{outcome}` either way. Trust-safety's `ts-pay` (slice T5b) reads
    both events as risk signals. The driver's earnings never change.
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
| PSP outage | Activities retry with backoff; trips complete; captures finish after recovery (F10) |
| Webhook lost | Workflows poll `GetPayment` on timers; webhooks only speed things up |
| Capture timed out, unknown result | `GetPayment` by idempotency key before retrying — never a blind second capture |
| Ledger consumer down | Events wait in Kafka; payout waits for the watermark (F12) |
| Temporal unavailable | Workflows pause and resume (F13); consumers keep offsets uncommitted until the start succeeds |
| Unbalanced template (bug) | Posting rejected; event goes to DLQ; alert pages Payments on-call — no partial posting is possible |
| Settlement batch or statement unreadable | The run fails and is retried next time (`rh_recon_runs_total{result="error"}`); what is not imported is aged as usual, so a long outage shows as breaks |
| Ledger consumer behind when reconciliation runs | Expected journals are rechecked each run; `NOT_IN_LEDGER` only after an hour |
| Bank rail rejects the batch | Batch retried with the same key; reservations stay until a final item status |
| trust-safety `CheckRisk` unavailable | Card adds always require 3-D Secure; refunds go to the agent queue instead of auto-approval |
| pricing or trip unreachable during `RequestRefund` | The request is stored `IN_REVIEW` without a fare review and goes to the agent queue (HLA F21) |
| `PSP.Refund` times out, unknown result | `GetPayment` by the key before retrying; at most one refund reaches the card (HLA F22) |
| pricing down when `Refunded` arrives | The voucher is issued when `prc-voucher` catches up; `GetRefund` shows it pending |

## 7. SLOs, capacity and scaling
- Capture success within 5 min of `FareFinalized`: 99.9% (NFR §1 payments 99.9%).
- Ledger posting lag p99 < 30 s from event time; ~6M entries/day, ~70/s peak — 2 pods each for ledger consumers and
  API; payments 3 pods + Temporal workers (2 per task queue).
- `journal_refs` grows ~1.5M rows/day; refs older than 13 months move to an archive table (replays that old exceed
  Kafka retention anyway).

## 8. Configuration
`PAY-P-01..15` in the `payments` set (`internal/params`, four-eyes). Per-city values (`PAY-P-05`, 06, 08, 11, 12,
15) are a map keyed by city with a default. Checks that depend on other state run only on proposal and approval
(`Def.Change`): adapters named in `PAY-P-15` must be registered; `PAY-P-11` must not exceed `OPS-P-01`. Posting
templates are code, not parameters. Refund role limits come from OPS. The ledger has its own set, `ledger.chart`
(`PAY-P-17`, four-eyes, Finance only), and `ledger` (`PAY-P-16`, `close_margin_minutes`; `PAY-P-19`,
`recon_tolerance_minor`). `PAY-P-18` and `PAY-P-20` are the `Recon` part of the `payments` set
(`settlement_days`, `bank_days`, `holidays`).

## 9. Observability
`rh_payments_capture_latency_seconds`, `rh_payments_charge_state_total{state}`, `rh_payments_psp_errors_total{psp,op,code}`,
`rh_payments_unpaid_open_minor`, `rh_payments_payout_amount_minor`, `rh_ledger_posting_lag_seconds`,
`rh_ledger_trial_balance_minor` (must be 0), `rh_ledger_dlq_messages`; reconciliation (E2, §5.13):
`rh_recon_breaks{kind,age}` (open breaks by age band 0-1d, 1-3d, 3d+), `rh_recon_runs_total{result}`,
`rh_payment_instructions_submitted_stale`.
Alerts: trial balance ≠ 0 (page), any ledger DLQ message (page), capture success < 99% over 1 h, recon breaks
in the 3d+ band, a failed recon run twice in a row, payout batch not settled by 12:00 MYT.

## 10. Security and privacy
- PCI scope minimised: card entry is PSP-hosted (SDK or hosted fields); we store tokens only (target SAQ A).
- Bank accounts, tax IDs and PSP tokens are field-encrypted with KMS keys only the payments role can use; P0 access is
  audited and served to ops only masked.
- Separate DB roles for `payments` and `ledger`; ledger entry tables are insert-only; schema changes need Finance
  approval in review.
- Bank-account change requires a step-up token from identity (`acr=step_up`, identity TSD §5.5).

## 11. Testing
- `SYNTHETIC` payment method (production probes, [observability](../05-cross-cutting/observability.md) §8): never
  calls a PSP, posts only to `test:*` ledger accounts, excluded from payouts, reconciliation and finance reports.
- Property test (ADR-0012): random sequences of trips, cancellations, refunds, promos, chargebacks and payouts → trial
  balance 0, a payout never exceeds the driver's payable net of debt, earnings statement equals sum of entries, and a
  carried fee is collected at most once.
- Scenario tests for each FSD acceptance criterion in PAY §5 (carried fee, fare review with driver recovery, goodwill).
- Temporal replay tests for every workflow version; worker-kill chaos during capture (ADR-0008 spike criteria).
- PSP sandbox suite per adapter, including timeouts that succeeded on the provider side.
- Reconciliation drill with seeded breaks; payout drill with a rejected item and a bank-detail failure.

## 12. Implementation status
Built as two services, local only (`ENV=local`), on Temporal SDK v1.51.0 (ADR-0008) against the local dev server
(`TEMPORAL_HOSTPORT`, namespace `rh`, task queue `payments`):

- **`services/ledger`** (gRPC `:9900`, admin `:9901`; `make run-ledger`): the §5.6 templates in `internal/postings`
  (completion cashless and cash, cancellation fee with commission, PLATFORM compensation, capture by allocation),
  each journal checked to balance before it is written and again by a deferrable constraint trigger. Posting is
  idempotent on `journal_refs` (`trip:{id}:completion`, `trip:{id}:cancel-fee`, `trip:{id}:compensation`,
  `charge:{id}:capture`), and in the same transaction updates `account_balances`, `receivable_items` and
  `driver_earnings_daily` (by MYT business date) and writes `JournalPosted` to the outbox. Consumers `led-trip`
  (`FareFinalized`, `TripCancelled`) and `led-pay` (`ChargeCaptured`); a capture that arrives before its completion
  leaves the receivable negative until the completion posts. RPCs `GetBalances`, `GetDriverPosition`,
  `GetEarnings` (at most 93 days; `CASH_COLLECTED` is shown but not in the net) and `GetJournal`. The trial balance is
  a gauge, `rh_ledger_trial_balance_minor`, read every minute; posting lag is `rh_ledger_posting_lag_seconds`.
- **`services/payments`** (gRPC `:9910`, admin `:9911`; `make run-payments`): hosted card setup
  (`CreateSetupSession`, `ConfirmMethod`, `ListMethods`, `RemoveMethod`, `SetDefault`; the first card is the default), the §5.1
  charge machine with every change a conditional update on `(id, version)`, and two workflows:
  `AuthoriseTrip` (`auth-{trip}`) holds 1.2 × the upfront fare; `CollectTrip` (`capture-{trip}` / `cancel-{trip}`)
  captures the final fare from the hold (a fare above the hold is a `TRIP_DIFF` merchant-initiated charge), or
  charges a cancellation fee from the hold and voids the rest, retrying on PAY-P-02 (`PAYMENTS_CAPTURE_SCHEDULE`,
  default `0s,1h,24h,72h`) and then marking the charge `UNPAID` with a `FAILED_CHARGE` item that blocks the rider
  (PAY-BR-05) until `PayOutstanding` settles it. Workflow IDs are `REJECT_DUPLICATE`, so a redelivered event starts
  nothing; activities carry the event's `traceparent`. `pay-debt` recomputes `driver_debt_status` from the ledger's
  `GetDriverPosition` on each `JournalPosted` (RM100 limit, online block after 72 h, a sweep for the time rule) and
  publishes `DriverDebtStatusChanged`; driver-supply applies it to `cash_ok`, trip applies `RiderOutstandingChanged`
  to its booking block.
- **Stand-in PSP** (`internal/psp/devpsp`, page on `PAYMENTS_DEVPSP_ADDR`, `:9912`): behind the `psp.PSP` port, test
  cards only. `4111 1111 1111 1111` and `5555 5555 5555 4444` succeed, `4000 0000 0000 0002` declines everything,
  `4000 0000 0000 9995` authorises and then declines every capture (`INSUFFICIENT_FUNDS`). Tokens are opaque
  strings; the card number is never stored or logged.
- **Refunds, slice A1 (2026-12-15, §5.9):** `RequestRefund` (a rider's on their own completed trip within PAY-P-09,
  or an agent's at any time; one open refund per trip; idempotent on `request_id`), `ReviewRefund`, `GetRefund`,
  `ListRefunds` (a trip's, or the agent queue) and `ListRefundReasons` (PAY-P-14 by audience), with migration 0004
  (`refunds`). The refundable amount is what the rider paid (card: captured `TRIP`/`TRIP_DIFF` charges; cash:
  the final fare) less approved and paid refunds. An approval within the reviewer's role limit picks the destination
  from PAY-P-12 (`BANK_TRANSFER` is never chosen until payouts exist): `ORIGINAL_METHOD` starts `RefundToMethod`
  (`refund-{id}`), whose activity refunds through the charge's own adapter keyed `refund:{id}` and then writes
  `Refunded`; a PSP decline sends the refund back to the queue with the provider's code. `VOUCHER` writes
  `Refunded` at approval with the PAY-P-13 expiry. The commission share is the refunded part's pro-rata commission,
  rounded down. Payments reads the trip (`GetTrip`, which now carries `completed_at_ms` and `final_breakdown`) over
  `PAYMENTS_TRIP_ADDR`. The ledger posts `Refunded` (`refund:{id}`): DRIVER → `driver_payable` (A − c, earnings line
  `REFUND_RECOVERY`) and `revenue:commission` (c); PLATFORM → `expense:refunds`; GOODWILL → `expense:goodwill`;
  credited to `psp_clearing:{psp}` (card) or `refund_payable:{rider}` (voucher, until A2 issues it). The stand-in
  PSP refunds at most what a ref took. Routes: rider `GET /refund-reasons`, `POST /trips/{id}/refund-requests`,
  `GET /refunds/{id}`; ops `GET|POST /trips/{id}/refunds`, `GET /refunds/queue`, `GET /refunds/{id}`,
  `POST /refunds/{id}/review` (CS L1, CS L2, Finance; audited).
- **Tests:** posting property test (random breakdowns balance; an unmirrored line is `UNBALANCED_TRANSACTION`),
  ledger store tests (10 concurrent posts of one journal post once; capture before completion; cash debt; the
  journal is insert-only), workflow tests in the Temporal test suite (PAY-P-02 timing, waiting for the
  authorisation does not use an attempt), payments scenarios against Postgres, and the e2e ride (card held,
  captured, driver earnings; a refund approved by CS L1 goes back to the card and lowers the driver's payable by
  the refund less its commission; a failed capture blocks the rider until paid). Refund scenarios against Postgres:
  the fare review (approved automatically within PAY-P-11 with evidence; to an agent with the difference as the
  suggestion when there is no evidence, the replay does not reproduce, the fare was a fallback, or the difference is
  above the limit; no review for other reasons), agent-only reasons refused to riders, a retried request, a second open refund, another rider's refund and trip
  are not found, role limits, the requester cannot review their own, at most what was paid, a retried PSP activity
  refunds once, a cash refund is a voucher, the window.
- **Ledger of record, slice E1 (2026-12-17, §5.12; ADR-0021):**
  - *Chart:* `internal/chart` holds the chart of accounts as the four-eyes set `ledger.chart` and the close margin
    as the set `ledger`. The ledger now serves `rh.params.v1.ParamsService`, and its sets are changed by Finance,
    not admin (`internal/rpcpolicy`). `postings.Describe` knows account families by structure; ADR-0021's
    `bank:*`, `settlement_clearing:*`, `dispute_clearing:*`, `payout_clearing`, `suspense`, `equity:opening` and
    the payment-cost expenses are known so manual journals can use them. Every posting checks the chart.
  - *Migrations:* 0004 (`param_sets`) and 0005 (accounting date, `late_for`, `reverses`, `ledger_period`,
    `ledger_days`, `account_balances_daily`, `ledger_months`, `adjustments`). Existing journals are dated by a
    column type change run by the table owner, with no UPDATE.
  - *Day close:* the leader-only `ledger:day-close` job, each minute, with `rh_ledger_close_failures_total` and
    `rh_ledger_closed_through_days`.
  - *RPCs:* the §2.2 E1 rows, Finance staff only.
  - *ops-bff:* `GET /v1/ledger/trial-balance`, `/statements`, `/account-history`, `/journal`, `/days`,
    `/adjustments` and `/months`; `POST /v1/ledger/adjustments`, `/adjustments/{id}/approve|reject` and
    `/months/{month}/propose-close|approve-close`. All are Finance only, and the changes are audited. Finance may
    also propose and approve parameter sets, and only the ledger's accept that.
  - *Dev sign-in:* devidp gains `finance2` for four-eyes.
  - *Tests:*
    - the chart against the code (a missing or reclassified kind is refused; Finance can add an expense);
    - the day close at the margin;
    - a late capture booked on the open day while the closed day's balances do not move, and closed days that
      cannot be edited;
    - statements that balance;
    - four-eyes adjustments (idempotent proposal; the same approver is refused; retried approval; an account not
      in the chart, an unbalanced journal, or a receivable line without its trip is refused);
    - a reversal that zeroes the driver's payable and writes an `ADJUSTMENT` earnings line, is refused a second
      time, and cannot itself be reversed;
    - month close (not ready, four-eyes);
    - account history paged with a running balance carried across pages.
  - *e2e step "Finance adjusts the books four-eyes and the statements balance":* an opening balance approved by
    the second Finance user; `expense:office` refused until Finance adds it to the chart (admin cannot); a
    reversal posted once; statements, bank history and days consistent; the open month cannot be closed.
- **Instructions, settlement and reconciliation, slice E2 (2026-12-18, §5.13; ADR-0021 D2, D3, D7):**
  - *Instructions:* every capture, MIT charge and PSP refund is written `SUBMITTED` before the provider call
    (idempotent on the PSP key) and finished `ACCEPTED` or `FAILED`; acceptance records the ledger journal it
    expects (`ledger_expectations`). Migration 0008.
  - *Rails:* the ports in `internal/rails` and their contract suite `internal/rails/railtest`. The local
    simulators (`internal/rails/sim`, tables `devrails_*`) are fed by devpsp's `Book`: a nightly batch per business
    day (fee `DEVPSP_FEE_BPS`), paid into simbank's `operating` account on the value date, plus the sandbox
    `POST /sandbox/settlements` and `POST /sandbox/bank/credits` on devpsp's port.
  - *Engine:* `internal/recon`, the leader-only job `payments:recon` (`PAYMENTS_RECON_EVERY`, 15 min) and
    `RunReconciliation`; ageing per PAY-P-18/20; open breaks reported to the ledger each run.
  - *Ledger:* consumer `led-settle` on `payment.settlement.v1` posts `SETTLEMENT` and `BANK_LINE` journals;
    `LookupJournals` and `ReportReconStatus` (migration 0006); `ProposeMonthClose` refuses `RECON_NOT_CURRENT` or
    `RECON_BREAKS_OPEN` above `recon_tolerance_minor` (PAY-P-19).
  - *ops-bff:* `GET /v1/recon/instructions`, `/batches`, `/breaks`; `POST /v1/recon/breaks/{id}/resolve` and
    `/v1/recon/run`, Finance only, the writes audited.
  - *Tests:* business days; the simulators pass the contract suite (ordering, line arithmetic, each movement settled
    once, statements that add up, no future statements); a three-way scenario (match, refund, amount mismatch,
    unknown line, unexplained credit, not accepted, not in ledger, not settled after the window, auto-clearing,
    resolve rules, the status report); instructions recorded by capture, retries, declines and refunds; settlement
    postings conserve money; month close refused until reconciliation is current and clean.
  - *e2e step "the card payment settles three ways and Finance clears unexplained money":* the trip's capture is
    an instruction; a sandbox batch and an unannounced transfer; Finance runs reconciliation, the capture is
    `SETTLED` and the settlement and payout journals are posted; the transfer is an `UNEXPLAINED_BANK_LINE` that
    `NO_ACTION` cannot close, moved out of suspense by a four-eyes journal and resolved once; cs1 is refused.
- **Chargebacks, slice E4b (2026-12-18, §5.15; PAY-FR-11, PAY-BR-33, 34):**
  - *payments:* `psp.Disputes`; the stand-in's disputes in the simulated rail (`devrails_0003`: `sim_disputes`, its
    feed, `CHARGEBACK` and `CHARGEBACK_REVERSAL` operations with the dispute fee); migration 0013 (`chargebacks`,
    `dispute_cursor`, instruction kinds `CHARGEBACK` and `CHARGEBACK_REVERSAL`, `payment_methods.removed_reason`);
    `ApplyDisputes` (job `payments:dispute-events`), `SubmitDueEvidence` (job `payments:dispute-submit`),
    `List/Get/Submit/AcceptChargeback` (Finance); events `ChargebackOpened`, `ChargebackClosed`; reconciliation
    matches the dispute lines and reports `chargebacks_minor`.
  - *ledger:* templates `CHARGEBACK`, `CHARGEBACK_WON`, `CHARGEBACK_LOST` in `led-pay`; the settlement journal takes
    `chargebacks_minor` from `psp_clearing`.
  - *ops-bff:* `GET /v1/chargebacks`, `GET /v1/chargebacks/{id}`, `POST /v1/chargebacks/{id}/submit` and `/accept`
    (Finance; audited `chargeback.submit`, `chargeback.accept`).
  - *Tests:* the three journals, the settlement with a debit and with a reversal, an unbalanced batch, the consumer
    (unit); the stand-in refusing unknown payments, too large and repeated disputes; a debit and its fee settling on
    one line, contested and won a day later with its reversal settled, accepted and lost at once, each line matched
    with nothing unexplained (integration); on a trip's payment, the case knows the charge, trip, rider and card, the
    pack has no locations, goes `PAY-P-24` before the deadline once, and a lost case removes the card with the rider
    owing nothing (integration).
  - *e2e step "a disputed card payment is contested with its evidence and won":* the stand-in opens a dispute on the
    trip's capture; cs1 is refused; Finance sees it with its pack (no locations), submits it (accepting after is
    refused), the scheme decides it won, and the ledger posts `cb:{id}:debit` and `:won`.
  - *Not yet:* trust-safety reading the chargeback events (`ts-pay`, slice T5b); real PSP dispute feeds (slice D).
- **Refunds of trips paid later from the balance (2026-12-30, §5.9; PAY-BR-06):** `store.SettledLater` finds the
  settlement charge and the trip's part of it; `paidFor` counts it, and the refund's `payment_method` names what paid.
  No migration. *Tests:* two trips paid by one settlement card, each refunded up to its own part and not twice; one paid
  by FPX, with an earlier trip's fee in its fare lines; an unpaid trip refused (integration). *e2e:* the trip paid by
  DuitNow is refunded back to DuitNow.
- **Checkout for unpaid balances and commission debt, slice E4a (2026-12-18, §5.15; PAY-FR-08, PAY-BR-32):**
  - *payments:* `psp.Checkouts` and the stand-in's hosted page `/checkout/{id}` (bank `TESTFAIL` declines,
    `action=cancel` abandons); migration 0012 (`checkouts`; instruction kind `COLLECTION`, source `CHECKOUT`);
    `CollectionParams` (`PAY-P-22` RM 10, `PAY-P-23` 30 min, `PAY-P-24` 1 day); `CreateCheckout` (a rider's whole
    balance, its items claimed on a `RIDER_SETTLEMENT` charge; a driver's whole debt or a part of at least
    `PAY-P-22`), `GetCheckout`, which settles a checkout the provider answered, and the `payments:checkout-sweep` job
    (every minute) for the rest and the lapsed. A paid checkout is one `COLLECTION` instruction; a rider's captures
    like `PayOutstanding`, a driver's emits `DriverDebtPaid`. Reconciliation matches `COLLECTION` lines.
  - *ledger:* template `DEBT_PAID` (`debt:{checkout}:paid`, kind `DEBT_PAYMENT`) in `led-pay`; the statement gains
    `debt_paid_minor`.
  - *BFFs:* rider-bff `POST /v1/outstanding/checkout`, driver-bff `POST /v1/debt/checkout`, `GET /v1/checkouts/{id}`
    on both.
  - *Tests:* `DebtPayment` bounds (unit); the `DEBT_PAID` journal and its consumer (unit); a rider's checkout declined,
    lapsed, then paid and settled once with its instruction and `ChargeCaptured`, another rider refused; a driver's
    nothing due, too small, too large, whole, part, replay, paid once with `DriverDebtPaid`, a rider's token refused
    (integration).
  - *e2e:* "a failed capture blocks the rider until paid by DuitNow" now pays by checkout: FPX at a declining bank
    leaves the block, DuitNow lifts it; "a driver without debt has nothing to pay by FPX". A driver's paid checkout is
    the integration tests' (a run has no cash trips to owe commission on).
  - *Found on the way (platform):* grpc-go looked up a `_grpc_config` TXT record before using any address; a slow
    resolver spent the Temporal SDK's 5 s connect timeout and the OTLP export timeout. `grpcx` clients, the payments
    Temporal client and the OTLP exporters now disable DNS service config (the round-robin config is set in code);
    `grpcx` caps reconnect backoff at 2 s; leader-elected jobs log a dependency's `Unavailable` as a WARN and retry on
    the next tick.
- **Bank-transfer refunds and statements, slice E3c (2026-12-18, §5.14; PAY-BR-10, 11, 31):**
  - *ledger:* templates `REFUND_SENT`, `REFUND_TRANSFER_PAID`, `REFUND_REDIRECTED` (`led-payout`) and
    `VOUCHER_CANCELLED` (`led-voucher`); `GetDriverStatement` (`store/statement.go`).
  - *payments:* migration 0011 (`refund_transfers`); `PAY-P-12` cash default `[VOUCHER, BANK_TRANSFER]`, bank only
    by name; an agent's `BANK_TRANSFER` approval creates the transfer; `payouts/refunds.go` (create, send with the
    cool-off, outcomes, redirect to a voucher) inside `Send` and `Outcomes`; `ConvertRefundToBank`.
  - *pricing:* `CancelVoucher` and `VoucherCancelled` (migration 0005: state `CANCELLED`, one live voucher per
    refund); `prc-voucher` issues a voucher from `RefundRedirected` (DLQ `payment.payout.lifecycle.v1.dlq.pricing-voucher`).
  - *BFFs:* rider-bff `POST /v1/refunds/{id}/to-bank`; driver-bff `GET /v1/statements`.
  - *Tests:* the four new journals and their consumers (unit); bank only by name and never for cards (unit); the
    statement reconciling for an earner and a debtor, a day's movement with a payout and its return, a bad period
    (integration); refund transfers against the simulated rail (no account refused, paid with the fee, failed and
    returned both becoming vouchers with the account made invalid, one waiting for its cool-off, the events and the
    expected journals) (integration).
  - *e2e steps "the rider turns a refund voucher into a bank transfer" and "the driver's week statement adds up":*
    refused without an account; the rider steps up and adds one; converted, replayed, the voucher cancelled; the
    ledger posts `voucher:{id}:cancelled` and `refund:{id}:sent`. The week's statement is provisional and adds up; a
    week that does not start on a Monday is refused. The transfer's payment waits a day for the cool-off, so the
    integration tests show it.
- **Daily payouts, holds, failures and returns, slice E3b (2026-12-18, §5.14; PAY-BR-28..30):**
  - *ledger:* `GetPayables` (`store/payables.go`); templates `PAYOUT_RESERVED`, `PAYOUT_PAID`, `PAYOUT_REVERSED`,
    `PAYOUT_RETURNED`; consumer `led-payout` on `payment.payout.lifecycle.v1` (DLQ
    `payment.payout.lifecycle.v1.dlq.ledger`). The ledger now also stops `led-settle` on shutdown.
  - *payments:* migration 0010 (`payout_batches`, `payouts`, `payout_holds`, `payout_cursor`; instruction kind
    `PAYOUT`, states `CREATED` and `RETURNED`, `from_account` and the bank references); `payouts.Batch`, `Send` and
    `Outcomes` (jobs `payments:payout-batch`, `payout-submit`, `payout-events`, every minute); holds and
    `ApplyRiskFlag` (consumer `pay-risk` on `safety.case.lifecycle.v1`, DLQ `safety.case.lifecycle.v1.dlq.payments`);
    reconciliation matches transfer bank lines and ages unbanked ones; `ListPayouts` and the hold RPCs.
  - *BFFs:* ops-bff payouts and holds (audited); driver-bff `GET /v1/payouts`.
  - *Tests:* the payout journals and `led-payout` (unit); `GetPayables` (closed day, current balances, paging, a day
    not closed, a day before the ledger began) and the payout journals' trial balance (integration); the payout cycle
    against the simulated rail (an open day waits, one batch per day, every skip reason, netting with and without a
    transfer, a reversal since the close, a hold after the batch cancelling a payout, paid, failed with the account
    made invalid, returned on the next business day, bank lines matched and not posted, the expected journals, the
    driver's own list, the two-person release, `SAME_STAFF`, `RELEASE_NOT_REQUESTED`, `HOLD_RELEASED`); risk holds
    (once per flag, cleared flag leaving one approval). The existing reconciliation test caught card refunds being
    aged as bank transfers, fixed with `from_account`.
  - *e2e step "the day's payout batch is made and a hold takes two to release":* yesterday's batch, the driver's
    empty list, a hold refused to CS and placed by the safety lead, release refused to the lead, `SAME_STAFF`, released
    by a second Finance user. Money paid out end to end needs a closed day with earnings, which a run on one day
    cannot have; the integration tests cover it.
  - *Since built (E3c):* bank-transfer refunds and voucher conversion; statements.
- **Step-up, bank accounts and the payout rail, slice E3a (2026-12-18, §5.14; ADR-0021 D3, D8):**
  - *identity:* `StartStepUp` / `CompleteStepUp` for the purpose `BANK_ACCOUNT` (identity §5.5); `IDN-P-07` is 5 min.
  - *driver-supply:* `CheckLegalName` with `domain.SameName`.
  - *payments:* `internal/payouts` (`GetBankAccount`, `SetBankAccount`; migration 0009, the account number and
    holder name field-encrypted with `PAYMENTS_LOCAL_SECRET`); the `payouts` parameters (PAY-P-03, 04, 21);
    `rails.PayoutRail` with its contract suite `railtest.PayoutRail`; `simrail` in `rails/sim` (migration
    `devrails_0002`, job `devrail:process`, sandbox `POST /sandbox/payees`, fee `DEVRAIL_FEE_MINOR`).
  - *BFFs:* `POST /v1/step-up`, `/v1/step-up/verify`, `GET` and `PUT /v1/bank-account` (the `PUT` with
    `StepUp` and `Sensitive`), rider and driver.
  - *Tests:* the name rule; step-up (no user token, unknown purpose, a step-up code cannot sign in, another
    session cannot answer, a wrong code, a used code, the claims and 5-minute lifetime, a sign-in code cannot step
    up, an ended session cannot); the legal-name check (match, mismatch, no name yet, unknown driver); bank accounts
    (no step-up, unknown bank, bad number, unknown account, another's name, a staff token, cool-off, the same
    account again, replacement, nothing stored in clear, the events, a rider's account, a driver without a legal
    name); the simulated rail passes the payout contract suite (name check, idempotent submission, one outcome per
    transfer, a return only after payment, order) and books each payment, fee and return at the bank.
  - *e2e step "the driver steps up and adds a payout account in their own name":* refused without step-up; a step-up
    code; an account in another name refused; the driver's own saved, cooling off, read back masked.
  - *Not yet (E3b, E3c):* the daily batch, holds, failures and returns, payout reconciliation, bank-transfer refunds,
    statements.

Deviations from the sections above:
- **One consumer group, `pay-trip`,** handles `TripRequested`, `FareFinalized` and `TripCancelled` in partition order,
  instead of `pay-auth` and `pay-capture`, so a cancellation cannot overtake its own authorisation. A collection
  that finds the authorisation still running waits for it.
- **No method switch after a failed authorisation.** `AUTH_FAILED` is final for the charge and `ChargeFailed{AUTH}`
  is published, but trip does not consume it yet, so there is no 2-minute switch window or `PaymentMethodChanged`.
- **Not partitioned.** `journal_transactions` and `ledger_entries` are plain tables. Insert-only is enforced twice:
  the `ledger_insert_only` trigger refuses `UPDATE` and `DELETE`, and since hardening round 1 the service role has no
  `UPDATE`, `DELETE` or `TRUNCATE` on them (migration 0002), except `UPDATE (id)` on `journal_transactions`, which
  Postgres needs for the foreign-key lock from `ledger_entries` (migration 0003; the trigger still refuses the update).
- **PSP tokens are not KMS-encrypted** (they are stand-in tokens; the column is `bytea` for when they are).
- **The earnings read model is built from the posted journal**, not rebuilt from entries; `TemplateVersion` is 1
  for every template.
- **`JournalPosted` is keyed by the first driver** on the journal, else its subject, so one driver's positions are
  in order for `pay-debt`.
- **Parameters** (hardening round 1, ADR-0018): PAY-P-01, 02, 05, 06, 08 and (slice A1) 09, 11–15 are the `payments` set in
  `internal/params` (four-eyes, changed through ops-bff); the others are not used yet. Each decision records the
  version behind it in `params_version`: a `TRIP` charge's hold, a `TRIP_DIFF` or `CANCEL_FEE` charge's retry
  schedule (carried in the workflow input from the event that started it), and `driver_debt_status`'s limits.
- **Fare review (slice A1b, 2026-12-16):** a reason with a `fare_review` reads `trip.GetFareInputs` and calls
  `pricing.ReviewFare` (`PAYMENTS_PRICING_ADDR`) when the refund is requested, and stores the result in `review`
  (correction, original and corrected totals, difference, commission difference, evidence, outcome, and why an agent
  is needed). It approves automatically, as reviewer `system:fare-review`, with the default destination and the
  replay's commission difference, under the §5.9 conditions; otherwise the difference becomes the agent's suggested
  amount. A review that cannot run (no inputs kept, a `FALLBACK` fare, trip or pricing unavailable) never fails the
  request: the refund goes to an agent. Approval is one step shared with `ReviewRefund`.
- **`FALSE_WAITING` has no evidence yet.** The review removes the waiting only when the arrival was not
  geofence-verified, and that is a suggestion for the agent, never automatic: recomputing the arrival from the trace
  is later work (pricing TSD §5.7).
- **Staff refund limits are in the `payments` set** (`Refunds.RoleLimits`: `cs_l1` RM20, `cs_l2` RM200, `finance`
  unlimited), not read from the ops console's OPS-P-01/02, so the service that moves the money checks them; ops-bff
  only routes and audits. A role that is not listed cannot approve.
- **PSP routing (PAY-P-15)** is validated (known kinds; on proposal, only registered adapters) and refunds go back to
  the adapter that took the money, but new charges still use the only adapter, the stand-in, until a second exists.
- **Vouchers (slice A2, 2026-12-16):** pricing issues the voucher from `Refunded` (pricing TSD §12). The ledger's
  group `led-voucher` on `pricing.promo.lifecycle.v1` posts `VoucherIssued` without a parent (Dr `refund_payable`,
  Cr `voucher_liability:{refund}`) and `VoucherExpired` (Dr `voucher_liability`, Cr `revenue:voucher_breakage`,
  provisional); a completion with a voucher line debits `voucher_liability` (§4). The accounts are per refund, owner
  type `REFUND`. Because `Refunded` and `VoucherIssued` are posted by different groups, `refund_payable` or a voucher
  liability can be below zero for a moment; the A4 invariant checks flag it once it lasts. A voucher's journal names its refund as
  subject.
- **Carried fees (slice A3, 2026-12-16):** a cash rider's cancellation or no-show fee opens a `CARRIED_FEE` item
  (migration `0005_carried.sql` adds `collecting_trip_id`); `TripRequested.carried` marks the quote's items
  `COLLECTING`; a cancellation gives them back; a cash `FareFinalized` settles them and the ledger posts
  `trip:{id}:carried`; a card capture pays them first (`domain.AllocateCarried`), names them in
  `ChargeCaptured.allocations` and settles them; an exhausted schedule reopens the unpaid ones and the failed charge
  is the trip's own. `RiderOutstandingChanged` items carry their state. Refunds exclude the trip's carried fees.
  Tests: the allocation rule; against Postgres, carried once, released, paid first by a card with its allocations,
  settled by a cash trip, reopened after a failed card, and the refundable amount. Not built: step 4 (an item closed
  meanwhile, refunded automatically) and step 5 (a driver reporting the rider did not pay); a quote built from a
  stale `carry:` cache can collect an item that was already settled, which the A4 check `overpaid_receivable` flags.
  No e2e step yet (it needs a cash ride cancelled after the grace period).
- **Write-offs, receipts and invariant checks (slice A4, 2026-12-16):**
  - Write-offs: PAY-P-10 (`WriteOffAge`, 90 days, at least 30) joins the `payments` set. The leader-elected job
    `payments:write-off` (`PAYMENTS_WRITEOFF_EVERY`, 24h) writes off `FAILED_CHARGE` items opened before the cutoff,
    200 at a time with `SKIP LOCKED` (migration `0006_write_offs.sql`: `written_off_at`, `WRITTEN_OFF` in the open
    index), writes `ItemWrittenOff` and the rider's `RiderOutstandingChanged`. The item still counts and blocks.
    `PayOutstanding` takes `OPEN` and `WRITTEN_OFF` items, marks a written-off one's allocation `recovery`, and a
    decline puts it back as it was. The ledger posts `trip:{id}:writeoff` (Dr `expense:failed_capture`, Cr
    `rider_receivable`) in `led-pay`, and a recovery allocation as Cr `revenue:bad_debt_recovery`.
  - Receipts: rider-bff `GET /trips/{id}/receipt` (bffs TSD §12). `ListRefunds` now admits rider-bff for one trip,
    a rider seeing only their own refunds and never the queue.
  - Invariant checks: the leader-elected job `ledger:invariants` (`LEDGER_INVARIANTS_EVERY`, 24h) checks the trial
    balance per Malaysian business day, `account_balances` against the entries (every account locally), voucher
    liabilities and refund payables below zero and receivable items paid beyond what they owed (both only after
    `store.Settle`, an hour). It records `rh_ledger_invariant_violations{check}` and `rh_ledger_stale_receivables`
    and logs each violation by account code or trip ID.
  - Tests: postings for a write-off and a recovery; against Postgres, write-off timing, once only, still blocking,
    a decline keeping it written off and a payment marked as a recovery; the invariant checks on a clean ledger and
    on a trip paid twice plus a voucher used without one issued; the receipt's lines, ownership and refunds; e2e
    step "the receipt adds up and shows the refunds".
  - Not built: carried items written off for a rider who never books again, driver debt write-off (needs
    deactivation, `driver:{d}:writeoff:{date}`), the 1% sample (all accounts are checked locally), and alerting
    rules on the new metrics.
- **Risk checks (2026-12-17, trust-safety TSD §13.12):** a rider's `CreateSetupSession` (with `device_id` from
  rider-bff) calls `trust-safety.CheckRisk(ADD_CARD)`: `STEP_UP` asks the PSP for 3-D Secure
  (`psp.SetupOptions.ThreeDS`; the stand-in page asks for a code) and `ConfirmMethod` refuses an unauthenticated card
  (`CARD_NOT_AUTHENTICATED`, `setup_sessions.step_up`, migration `0007`); `DENY` refuses the setup
  (`CARD_ADD_LIMITED`). A rider's own new refund request calls `CheckRisk(REFUND)`; anything but `ALLOW` turns off the
  automatic fare-review refund and records `risk_reasons` in the review. When trust-safety does not answer (300 ms),
  both are taken as `STEP_UP` (`rh_payments_risk_unavailable_total`). Tests: `TestCardSetupRisk`, the risk cases in
  `TestFareReview`; e2e step "repeated card adds need 3-D Secure, then are refused".
- **Not built:** payouts and bank accounts (so `HOLD_PAYOUT`, SAF-BR-03), reconciliation, chargebacks, e-invoices,
  `pay-outstanding` (its work is in `pay-trip`), `pay-risk`, the `SYNTHETIC` method, `Notice`s to the apps and a real PSP adapter.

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
