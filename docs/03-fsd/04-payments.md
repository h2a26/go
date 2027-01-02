# FSD — Payments and Earnings (`PAY`)

| | |
|---|---|
| Status | Draft — phase 2 scoped 2026-12-15 (§7): collection model and refund destinations proposed, counsel to confirm REG-04/05; PSP vendor, payout rail, REG-06/08/09 open |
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
| PAY-FR-01 | Add, list, remove payment methods, choose the default card; card data never touches our servers (PSP tokens only) | MVP |
| PAY-FR-02 | Pre-authorise cashless trips at booking for `PAY-P-01` × upfront total, in parallel with dispatch | MVP |
| PAY-FR-03 | Capture the final amount after `FareFinalized`; if final > authorised, capture the authorised amount and charge the difference | MVP |
| PAY-FR-04 | Retry failed captures on schedule `PAY-P-02`; then create an unpaid balance | MVP |
| PAY-FR-05 | Refunds (full/partial) requested by the rider in-app per trip or by ops, reviewed per PAY-BR-14..16, paid to the original method ([OPS](08-ops-console.md) role limits) | MVP |
| PAY-FR-06 | Driver earnings per trip, day and week, with full breakdown (fare, surge, tolls, waiting, top-ups, commission, deductions) | MVP |
| PAY-FR-07 | Automatic daily payouts to a verified bank account | MVP |
| PAY-FR-08 | Drivers settle commission debt in-app via FPX/DuitNow | MVP |
| PAY-FR-09 | Receipts by email/in-app; e-invoices per REG-08 | MVP |
| PAY-FR-10 | Daily reconciliation of PSP settlement and bank payouts against the ledger; breaks become ops tickets. Slice E2 (ADR-0021 D2, D7): every movement through a rail is a payment instruction, matched three ways (instruction and ledger, rail report, bank statement); breaks are queued for Finance | MVP |
| PAY-FR-11 | Chargeback handling with an auto-generated evidence pack (trip trace, timestamps, receipt) | MVP |
| PAY-FR-12 | Tips (100% to driver) | Later |
| PAY-FR-13 | Instant cash-out for drivers | Later |
| PAY-FR-14 | **Ledger of record** (ADR-0021, slice E1): a chart of accounts Finance governs; every journal dated to a business day and each day closed with a zero trial balance; corrections by reversal or manual journal only; trial balance, balance sheet, profit and loss, and any account's history with a running balance, for Finance | MVP |

## 3. Business rules

| ID | Rule |
|---|---|
| PAY-BR-01 | A trip completes regardless of payment state. Payment status (`PENDING`, `AUTHORIZED`, `CAPTURED`, `FAILED`, `UNPAID`, `CASH`, `REFUNDED`) is tracked separately. |
| PAY-BR-02 | Pre-auth failure before pickup: rider is asked to switch method (another card or cash) within 2 min; otherwise the trip is cancelled free of charge and the driver is compensated with the cancellation fee from the platform. |
| PAY-BR-03 | A rider is charged **at most once** per trip; every PSP call uses an idempotency key derived from `trip_id` (NFR §3 invariant 4). |
| PAY-BR-04 | Driver earnings for cashless trips are credited at trip completion regardless of capture success; failed captures are platform risk, not driver risk. |
| PAY-BR-05 | A rider with a **blocking** outstanding balance cannot book until it is settled (card, FPX or DuitNow). Blocking = a failed charge after the `PAY-P-02` retries, or carried fees above `PAY-P-08` (PAY-BR-13). |
| PAY-BR-06 | Refunds never exceed what the rider actually paid for the trip (platform-funded promo is not refunded as money). Cashless trips: back to the original payment method (the PSP sets the timing, typically a few business days). A trip whose charge failed and that the rider paid later from their balance (PAY-BR-05) goes back to what paid the balance: the card, FPX or DuitNow, not the card that failed. Where a refund goes is set by PAY-BR-18. |
| PAY-BR-07 | Payout = `driver_payable` − `driver_commission_receivable` (netting first). Paid daily if ≥ `PAY-P-03`. |
| PAY-BR-08 | Changing payout bank account needs step-up verification, name match with the driver's identity, and a `PAY-P-04` cool-off before the next payout. Step-up is an OTP re-check: a fresh code to the account's phone (decided 2026-12-17, ADR-0021 D8). |
| PAY-BR-09 | **Cash commission debt:** a driver may owe up to `PAY-P-05`. Above it, cash trips stop being offered (DSP-BR-08). If debt stays above the limit for `PAY-P-06`, the driver cannot go online until settled. Structured as debt repayment, not stored value. [REG-04] |
| PAY-BR-10 | Statutory deductions for drivers (if any) are configurable lines in the payout calculation and shown on statements. [REG-06] |
| PAY-BR-11 | Earnings statements weekly and monthly, downloadable as PDF. [REG-06] Slice E3 serves them as data (opening and closing amount owed to the driver, earnings, adjustments, deductions, payouts); the PDF comes later (owner, 2026-12-17). |
| PAY-BR-13 | **Cash-rider cancellation and no-show fees are carried to the next trip** (the model Grab uses in Malaysia). The fee is credited to the cancelled driver at once (TRP-BR-03/06); the rider is not blocked. The rider's next quote shows a separate "previous cancellation fee" line (not surged, not discounted, no commission), and the next completed trip collects it: added to the card charge, or collected in cash by the next driver for the platform. If carried fees exceed `PAY-P-08`, they become blocking (PAY-BR-05). Cashless riders are charged at cancellation; a failed charge follows PAY-FR-04. |
| PAY-BR-14 | **Refund requests:** riders ask in-app from the trip's help page within `PAY-P-09`, choosing a reason. Fare complaints first get an automatic **fare review**: the fare is recomputed from stored inputs with the disputed item corrected (e.g. planned route instead of the detour, unplanned toll removed, waiting time from GPS). Differences up to `PAY-P-11` with supporting evidence are refunded automatically; everything else goes to an agent within OPS role limits. A rider with many refund requests gets no automatic refund (SAF-BR-16). |
| PAY-BR-15 | **Who bears a refund** is set by the reason code. Driver-caused (unexplained detour, unplanned toll charged, false waiting or no-show, trip not ended on time, wrong cash amount collected): recovered from the driver's earnings, with notice, the evidence and an appeal path (DRV-BR-08); this applies even after payout, through netting against later earnings. Platform-caused (pricing, map or app error) and goodwill: platform expense. The driver is never charged for goodwill refunds. |
| PAY-BR-16 | Refunds are posted through payments and ledger only (OPS-FR-04); each one records reason code, liable party, requester, approver and evidence. |
| PAY-BR-17 | **Outstanding balances are not forgiven.** A rider's blocking balance keeps the account blocked until paid, however old. After `PAY-P-10` it is written off **in the accounts only** (bad-debt expense), and a later payment is booked as a recovery. A driver's commission debt is written off the same way only after the driver is deactivated; it stays payable if they return. No external collection agency at launch. |
| PAY-BR-18 | **Refund destination is a policy, not code.** Each refund goes to one destination allowed by `PAY-P-12` for the trip's payment method: `ORIGINAL_METHOD` (the PSP refunds the card or e-wallet), `VOUCHER` (a single-use, platform-funded discount on a future trip for the refund amount, valid `PAY-P-13`; not cash, not transferable, no balance is ever held), or `BANK_TRANSFER` (DuitNow to an account in the rider's name, once the payout rail exists). Defaults: cashless → `ORIGINAL_METHOD`; cash → `VOUCHER`, with `BANK_TRANSFER` added when available. An agent may pick any allowed destination within OPS limits; the rider may ask for an unexpired voucher to be turned into a bank transfer once that exists. No rider balance or wallet is created (REG-04). |
| PAY-BR-19 | **Refund reasons are a catalog, not code.** Each reason code in `PAY-P-14` names the liable party (driver, platform, goodwill), whether the automatic fare review applies, and the evidence required; PAY-BR-15 is applied through it. Adding or changing a reason is a parameter change with four-eyes approval. |
| PAY-BR-20 | **Collection model:** the driver provides the ride; the platform collects digital payments as the driver's **limited payment collection agent** through its own PSP merchant account, keeps the commission and platform fees, and owes the rest to the driver in the ledger (`driver_payable`) until payout (PAY-BR-07). This is the model Grab (Malaysian transport terms §6) and Uber (rider payments terms) use; it is not a marketplace split by the PSP. [REG-05] |
| PAY-BR-21 | **Books are corrected, never edited.** A posted journal is never changed. A mistake is fixed by a reversal (the exact mirror of a journal, at most once per journal) or a manual journal with a reason code and a note. Both are proposed by one Finance user and approved by another (four-eyes), and both post into the open day. |
| PAY-BR-22 | **Days close; closed days stay closed.** Each business day (MYT) closes once `PAY-P-16` has passed after its midnight, only if its debits equal its credits; its balances are then fixed. An event that arrives for a closed day is booked on the open day and marked late, with its real time kept. A month is closed by two Finance users once all its days are closed. |
| PAY-BR-23 | **The chart of accounts is Finance's** (`PAY-P-17`). It names every account kind, its class, report line and general-ledger code. A posting to an account not in the chart is refused. Account kinds the system posts to cannot be removed or reclassified; Finance may add platform accounts (for example an expense line) for manual journals. |
| PAY-BR-24 | **Every movement through a rail is a payment instruction** (ADR-0021 D2): a capture, a card charge, a refund, later a payout or a collection. It records the amount, the party, the rail and the rail's reference, and moves through one lifecycle: submitted, accepted by the rail, settled, or failed. It is settled only when the rail's settlement report lists it with the same amount; the settlement batch is settled only when the bank statement shows its payout. |
| PAY-BR-25 | **Unexplained money is never guessed.** Money the rail or the bank reports that no instruction explains, and any difference in amount, is booked to `suspense`. Each is a **break** that Finance resolves: by a manual journal (PAY-BR-21, four-eyes) that moves the money where it belongs, or with a written reason when no money has to move. A break that matching can still clear (an instruction not yet settled after `PAY-P-18`, a payout not yet in the bank, a journal not yet in the ledger) clears itself when the match arrives. |
| PAY-BR-27 | **Bank accounts** (E3, ADR-0021 D8). A driver or rider has at most one payout account (a Malaysian bank and account number). Adding or replacing it needs a step-up made in the last `IDN-P-07` (PAY-BR-08). The payout rail's name check must find the account. For a **driver**, the holder name it returns must match the driver's verified legal name: case, punctuation, spacing, word order and the connectors `BIN`, `BINTI`, `A/L`, `A/P` and `@` are ignored. Riders have no verified name, so for them the check proves only that the account exists, and its holder name is shown back to them. A new account replaces the old one and cannot be paid for `PAY-P-04`. The account number is stored encrypted and shown only as its last four digits. |
| PAY-BR-28 | **Daily payouts** (PAY-FR-07, PAY-BR-07). Once a day closes (PAY-BR-22), each driver is paid what the closed day's balances say they are owed, net of commission debt, if it reaches `PAY-P-03`. The batch for a day is made once; running it again pays no one twice. A driver is skipped and paid in a later batch if they have no account, the account is cooling off, or a hold is open. Each payment is one payout instruction (PAY-BR-24). The money is set aside when it is sent, cleared when the rail pays it, and given back to the driver's balance if it fails or is returned. The platform bears the rail's fee (owner, 2026-12-18). |
| PAY-BR-29 | **Payout holds** (owner, 2026-12-18). A Finance user or the safety lead can hold a driver's payouts at once, with a reason; trust-safety's `HOLD_PAYOUT` signal holds them automatically. Releasing a hold needs two Finance users: one asks, a different one approves. The earnings stay owed while held. Every hold and release is audited. |
| PAY-BR-30 | **Failed and returned payouts.** A payout the rail refuses, or that the bank returns after paying it, goes back to the driver's balance and is paid again in a later batch. The account is marked invalid and the driver is asked to add one again (with step-up and cool-off). |
| PAY-BR-31 | **Refunds by bank transfer** (PAY-BR-18, E3). Once riders can add an account, `BANK_TRANSFER` is an allowed destination for cash trips in `PAY-P-12`. The refund is paid to the rider's account through the payout rail once the account's cool-off has passed. A rider may ask for an unexpired refund voucher to be paid out this way instead; the voucher is then cancelled. A transfer that fails or is returned becomes a voucher again. |
| PAY-BR-32 | **Paying what is owed by FPX or DuitNow** (PAY-FR-08, E4). A rider with a blocking outstanding balance (PAY-BR-05), or a driver with commission debt (PAY-BR-09), pays through the provider's hosted FPX or DuitNow page. A rider pays the whole blocking balance. A driver pays any amount of at least `PAY-P-22` (or the whole debt, if smaller) up to the whole debt; the default is the whole debt. A checkout is valid for `PAY-P-23`; one not paid by then lapses and nothing is owed for it. Once the provider confirms the payment, a rider can book again at once, and a driver's cash trips and going online come back as soon as the debt is at or under `PAY-P-05`. A payment confirmed twice is applied once. |
| PAY-BR-33 | **Chargebacks** (PAY-FR-11, E4). When a cardholder disputes a card payment, the provider takes the amount and its dispute fee from the platform at once. A chargeback the platform loses (or accepts) is a platform expense, as is the fee; the driver keeps their earnings for the trip. The disputed card is then removed from the rider's account and trust-safety is told, as a risk signal; the rider owes nothing more because of it. A chargeback the platform wins gives the amount back (the fee stays an expense). |
| PAY-BR-34 | **Answering a chargeback** (PAY-FR-11, E4). The system builds an evidence pack for each dispute: the trip's timeline (requested, accepted, arrived, started, completed), distance and duration, the receipt, any refunds already paid and whether the card was authenticated with 3-D Secure. It never contains raw locations. Unless a Finance user accepts the chargeback first, the pack is submitted `PAY-P-24` before the provider's deadline. A Finance user may also submit it at once. A trip already refunded is contested with the refund as evidence. |
| PAY-BR-35 | **The default card.** A rider with saved cards always has one default. The first card is it; the rider can choose another. When the default goes, by the rider or after a lost chargeback (PAY-BR-33), the card added last takes its place. The default decides only where a booking starts: the rider picks the method for each trip (RID-FR-15). |
| PAY-BR-26 | **A month closes only when its reconciliation is clean:** no open break dated in or before the month above `PAY-P-19` in total, and reconciliation has run since the month ended. |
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
| PAY-P-12 | Allowed refund destinations per payment method (PAY-BR-18) | card, e-wallet: `ORIGINAL_METHOD`; cash: `VOUCHER` | per city |
| PAY-P-13 | Refund voucher validity | 90 days | global |
| PAY-P-14 | Refund reason catalog (PAY-BR-19): code, liable party, fare review yes/no, evidence | the PAY-BR-15 reasons | global |
| PAY-P-15 | PSP routing: which adapter serves each payment method, per city | the local stand-in for every method | per city |
| PAY-P-16 | Margin after midnight (MYT) before a day closes (PAY-BR-22) | 30 min | global |
| PAY-P-17 | Chart of accounts (PAY-BR-23): kinds, class, normal side, report line, GL code; four-eyes, Finance | the ADR-0012 chart plus ADR-0021's additions | global |
| PAY-P-18 | Settlement window: business days after a rail accepts a movement by which its settlement must be reported, and after a batch's value date by which the bank must show it (PAY-BR-25) | 3 business days; 1 business day for the bank | global |
| PAY-P-19 | Break tolerance for month close (PAY-BR-26): open breaks allowed, in total | RM 0 | global |
| PAY-P-20 | Business-day calendar: weekends and public holidays when rails do not settle | Saturday and Sunday; holidays empty until Finance lists them | global |
| PAY-P-21 | Payout batch time (PAY-BR-28): how long after a day closes its payouts are made | 02:00 MYT, after the day close | global |
| PAY-P-22 | Smallest driver debt payment (PAY-BR-32), unless the whole debt is smaller | RM 10 | global |
| PAY-P-23 | How long an FPX or DuitNow checkout stays open (PAY-BR-32) | 30 min | global |
| PAY-P-24 | How long before the provider's deadline a chargeback's evidence is submitted (PAY-BR-34) | 1 day | global |

## 5. Acceptance criteria (examples)
- **Given** a capture that fails three times, **then** the rider has an unpaid balance, cannot book, and the driver's earnings are unaffected.
- **Given** a cash rider who cancelled late (RM 5 fee), **then** they can book again at once, their next quote shows a RM 5 "previous cancellation fee" line, and the cancelled driver was credited at cancellation time.
- **Given** a fare complaint where the matched route was a 4 km unexplained detour, **then** the fare review refunds the difference automatically (if ≤ `PAY-P-11`) and recovers it from the driver, who is notified with the evidence.
- **Given** a goodwill refund, **then** the driver's earnings do not change.
- **Given** a driver with RM 120 commission debt, **then** cash trips are not offered to them; after 3 days unpaid they cannot go online.
- **Given** a replayed `FareFinalized` event, **then** no second capture or ledger posting happens.
- **Given** an approved RM 8 refund on a cash trip, **then** the rider gets a single-use RM 8 voucher valid `PAY-P-13`, no balance exists anywhere for the rider, and the ledger shows a refund liability settled when the voucher is used or expires.
- **Given** an approved RM 8 refund on a card trip, **then** RM 8 is refunded to that card once, even if the request is retried.
- **Given** ops adds a refund reason to `PAY-P-14`, **then** it is offered to agents after approval with no release.
- **Given** a Finance user proposes a manual journal, **then** it posts only when a different Finance user approves it, and the trial balance still balances.
- **Given** a capture event that arrives after its day closed, **then** it is booked on the open day, marked late, and the closed day's balances do not change.
- **Given** a journal reversed once, **then** a second reversal of it is refused.
- **Given** a captured card trip, **when** the PSP's settlement batch and then the bank statement show it, **then**
  the capture is settled, the PSP fee is an expense, the bank balance holds the net amount and no break is open.
- **Given** a credit on the bank statement that no settlement explains, **then** it is booked to `suspense` and a
  break opens; Finance moves it with an approved manual journal and resolves the break citing that journal.
- **Given** a capture still not in any settlement report `PAY-P-18` after it was accepted, **then** a break opens,
  and it clears by itself if the PSP reports it later.
- **Given** an open break dated in November above `PAY-P-19`, **then** November cannot be proposed for close.
- **Given** a driver who adds a bank account without a fresh step-up, **then** it is refused; with one, and a holder
  name matching their legal name, it is saved, and their next payout waits for `PAY-P-04`.
- **Given** a driver owed RM 80 with RM 15 of commission debt at the day's close, **then** the next batch pays RM 65,
  the debt is cleared, and a second run of that batch pays nothing more.
- **Given** a driver whose payouts are on hold, **then** they are skipped until two different Finance users release
  the hold, and the money stays owed to them.
- **Given** a payout the bank returns, **then** the driver's balance is owed the amount again, their account is
  invalid, and the money is paid once they add a new account.
- **Given** an approved RM 8 refund on a cash trip for a rider with a bank account, **when** the agent picks
  `BANK_TRANSFER`, **then** RM 8 is paid to that account once and no voucher is issued.

- **Given** a driver with RM 120 commission debt, **when** they pay RM 30 by FPX, **then** the debt is RM 90, cash
  trips are offered again and the online block lifts; a payment of RM 5 is refused.
- **Given** a rider blocked by a failed capture, **when** they pay by DuitNow, **then** they can book again, and a
  checkout they abandon lapses after `PAY-P-23` owing nothing more.
- **Given** a disputed card payment, **then** the amount and fee leave the platform's provider balance at once; if
  no Finance user accepts it, the evidence pack is submitted `PAY-P-24` before the deadline; if it is lost, the
  card is removed, the driver's earnings are unchanged and the loss is a platform expense.

## 6. Open questions
1. ~~Marketplace split vs. merchant of record~~ — proposed 2026-12-15: PAY-BR-20 (collection agent, as Grab and Uber);
   counsel to confirm under REG-05. Still open: **which PSP** (Finance), and e-wallet auto-debit coverage; the vendor
   no longer blocks design, because PSPs are adapters chosen by `PAY-P-15`.
2. Payout rail and timing (DuitNow bulk via bank vs. PSP payouts) and cost per payout. **No longer blocks design**
   (2026-12-17, ADR-0021): rails are adapters; locally a simulated rail. The vendor is chosen when real rails come.
3. ~~Whether the platform absorbs failed captures fully or recovers via collections~~ — decided: PAY-BR-17 (blocked until paid; written off in the accounts after `PAY-P-10`; no collection agency at launch).
4. Is a refund voucher outside e-money rules (REG-04)? Proposed: yes, as a platform-funded discount with no cash
   value (Grab treats its vouchers the same way); counsel to confirm. If not, cash refunds are `BANK_TRANSFER` only.

## 7. Phase 2 scope (decided 2026-12-15; re-sliced 2026-12-17)

**Re-sliced 2026-12-17 (owner, ADR-0021).** Integration with real payment rails is not in this phase. The system is
built now as a complete payment engine on simulated rails: the ledger of record with a governed chart of accounts
and period close, every external movement a payment instruction, settlement, payouts and three-way reconciliation.
Real PSPs, banks and payout rails come later as adapters that pass the same contract tests. Slices B–C below are
replaced by:

| Slice | Covers | State |
|---|---|---|
| **E1 Ledger of record** | Chart-of-accounts registry (four-eyes, Finance), accounting date and daily close, reversals, manual journals (four-eyes, Finance), trial balance, balance sheet, P&L, account history | **Built 2026-12-17** (TSD §5.12, §12) |
| **E2 Instructions, settlement, reconciliation** | Payment instructions (today's captures and refunds mapped, PAY-BR-24), simulated PSP settlement reports and bank statements, three-way reconciliation (PAY-FR-10), breaks and suspense (PAY-BR-25), month close gated on reconciliation (PAY-BR-26) | **Built** 2026-12-18 (TSD §5.13, §12) |
| **E3 Payouts** | Bank accounts with OTP step-up, name check and cool-off (PAY-BR-08, PAY-BR-27), daily payouts with netting and holds (PAY-FR-07, PAY-BR-07, PAY-BR-28..30), simulated payout rail with failures and returns, `BANK_TRANSFER` refunds (PAY-BR-31), earnings statements as data (PAY-BR-10/11). Decided 2026-12-18: riders' bank transfers are in E3; one person holds, two release; the platform bears the payout fee. Built in parts: **E3a** step-up, bank accounts and the payout rail; **E3b** daily payouts, holds, failures and returns, payout reconciliation; **E3c** bank-transfer refunds and statements | **Built** 2026-12-18: E3a, E3b and E3c (TSD §5.14, §12) |
| **E4 Collections and disputes** | Riders and drivers paying what they owe by a simulated FPX/DuitNow checkout (PAY-FR-08, PAY-BR-32), chargebacks with evidence packs (PAY-FR-11, PAY-BR-33, 34). Decided 2026-12-18: a driver pays any part of at least RM 10; riders use the same checkout; a lost chargeback is the platform's, and the card is removed; disputes are contested automatically unless Finance accepts first. Built in parts: **E4a** the checkout; **E4b** chargebacks | **Built 2026-12-18** |
| Future | Real PSP, bank and payout-rail adapters (PAY-1, PAY-2); e-wallets; tax and e-invoices (slice D, REG-08/09) | Waits |

The original slicing, kept for reference:

Phase 1 (built): card holds and captures, retries and unpaid balances, cash commission debt, driver earnings, the
ledger. Phase 2 is split by what blocks each part:

| Slice | Covers | Blocked by | State |
|---|---|---|---|
| **A. Money corrections** | Refunds and goodwill with fare review, reason catalog and destinations (PAY-FR-05, PAY-BR-14..16, 18, 19); carried cash-cancellation fees (PAY-BR-13); write-offs (PAY-BR-17); in-app receipts (PAY-FR-09, receipt part); nightly ledger invariant checks | Nothing external; the stand-in PSP gains a refund call | **In scope now** |
| B. Real PSP | PSP adapters and routing (PAY-P-15), e-wallets, FPX/DuitNow settlement (PAY-FR-08), chargebacks (PAY-FR-11), PSP settlement reconciliation (PAY-FR-10) | PSP vendor (Finance); REG-05 counsel | Specified; waits |
| C. Payouts | Bank accounts with step-up (PAY-BR-08), daily payouts (PAY-FR-07), payout reconciliation, `BANK_TRANSFER` refunds, earnings statements (PAY-BR-11) | Payout rail (open question 2); identity step-up; REG-06 | Specified; waits |
| D. Tax | E-invoices (PAY-FR-09, PAY-BR-12), SST lines | REG-08, REG-09 counsel | Specified; waits |

Slice A needs from other services: rider and ops routes in the BFFs, a pricing voucher (pricing owns promos), a
notice to a driver when a refund is recovered from earnings (notification; a stand-in until it exists), and
`CheckRisk(REFUND)` (trust-safety; a stand-in that allows until it exists).
