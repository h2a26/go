# Flow 5 — Refund, fare review and refund voucher

Rider asks → fare review → approval (automatic or agent) → money back (original method or voucher) → ledger →
driver recovery and notice. Also: carried cash-cancellation fees and write-offs, the other slice A money corrections.
Refs: [PAY FSD](../../03-fsd/04-payments.md) PAY-BR-06, 13–20 and §7 slice A; ADR-0008 (Temporal), ADR-0012
(ledger), ADR-0018 (parameters); REG-04.

```mermaid
sequenceDiagram
  autonumber
  participant RA as Rider app
  participant RB as rider-bff
  participant OB as ops-bff
  participant PAY as payments
  participant TRP as trip
  participant PRC as pricing
  participant TS as trust-safety
  participant PSP as PSP adapter
  participant K as Kafka
  participant LED as ledger

  RA->>RB: POST /trips/{id}/refund-requests (reason, note)
  RB->>PAY: RequestRefund(trip_id, reason, note)
  PAY->>PAY: window PAY-P-09, one open refund per trip, reason from catalog PAY-P-14
  PAY->>TRP: GetTrip (snapshot, actuals, flags, payment method)
  alt reason allows fare review
    PAY->>PRC: ReviewFare: FinalizeFare replayed, disputed input corrected, no side effects
    PRC-->>PAY: corrected fare, same parameter versions as the original
  end
  PAY-->>RB: refund_id, state (REQUESTED or IN_REVIEW)
  Note over PAY: workflow refund-{id} (Temporal) from here
  PAY->>TS: CheckRisk(REFUND)
  alt difference ≤ PAY-P-11, evidence clear, ALLOW
    PAY->>PAY: APPROVED automatically, liable party from the reason
  else otherwise
    OB->>PAY: ReviewRefund(decision, liable party, amount, destination) within OPS limits
  end
  PAY->>PAY: destination allowed by PAY-P-12 for the payment method
  alt ORIGINAL_METHOD (card, e-wallet)
    PAY->>PSP: Refund(charge, amount, key refund:{id})
    PSP-->>PAY: provider_ref
  else VOUCHER (cash trips by default)
    Note over PAY,PRC: no call: pricing issues from the event
  end
  PAY->>K: Refunded{refund_id, trip, amount, liable party, destination} (outbox)
  K->>LED: refund journal: liable party debited, PSP clearing or refund payable credited
  K->>PRC: VOUCHER only: grant a single-use rider voucher, valid PAY-P-13
  PRC->>K: VoucherIssued (outbox, pricing.promo.lifecycle.v1)
  K->>LED: refund payable moved to voucher liability
  Note over K: DRIVER liable: Refunded also reaches notification for the driver notice with evidence and appeal
```

## Voucher use and expiry

```mermaid
sequenceDiagram
  autonumber
  participant RB as rider-bff
  participant PRC as pricing
  participant TRP as trip
  participant K as Kafka
  participant LED as ledger

  RB->>PRC: CreateQuotes(rider) — the rider's unexpired voucher is offered like a promo
  TRP->>PRC: ClaimQuote — the voucher is reserved, as a promo redemption
  TRP->>PRC: FinalizeFare — discount line marked funded by voucher
  TRP->>K: FareFinalized (fare lines carry the voucher id)
  K->>PRC: voucher RESERVED → CONSUMED
  K->>LED: completion journal: the discount is debited to voucher liability, not promo expense
  Note over PRC: nightly: vouchers past PAY-P-13 → VoucherExpired (outbox)
  PRC->>K: VoucherExpired
  K->>LED: voucher liability released (treatment set by Finance)
```

## Other slice A corrections (no new interactions)
- **Carried cash-cancellation fees** (PAY-BR-13): already designed across services. payments keeps the rider's
  carried items and publishes `RiderOutstandingChanged` on `payment.account.status.v1`; pricing caches them
  (`prc-carry`) and adds the "previous cancellation fee" line to the next quote; trip's `FareFinalized` carries the
  collected items; ledger posts them; payments closes the items. Not built: payments' item list and the event.
- **Write-offs** (PAY-BR-17): a payments job, run nightly on one pod, writes off items older than `PAY-P-10` and
  publishes the change; ledger posts bad-debt expense. The rider stays blocked.
- **In-app receipts** (PAY-FR-09, receipt part): rider-bff composes the receipt from `trip.GetTrip` (fare lines) and
  payments (charge and refund state); no new service interaction.
- **Ledger invariant checks**: a ledger job, nightly on one pod; it reads only ledger tables.

## Design notes
| Decision | Why | Ref |
|---|---|---|
| Payments calls trip and pricing synchronously during a refund request | A refund is its own request path, not the booking path; the direction payments → trip → pricing keeps the no-cycle rule (neither calls payments) | Context map rules 1–2 |
| The fare review (`ReviewFare`) replays the `FinalizeFare` computation with the original parameter versions, and changes nothing | The corrected amount must be reproducible from stored inputs | NFR §3 invariant 5 |
| Pricing issues vouchers from the `Refunded` event, not from a call | Pricing owns promos and their budgets; payments stays off pricing's write path, and a pricing outage only delays the voucher | Context map rule 2 |
| A voucher is a promo grant, never a balance | No stored value without an e-money licence | REG-04, PAY-BR-18 |
| The ledger moves refund payable to voucher liability and settles it on use or expiry | Every voucher ringgit is traceable from refund to trip | ADR-0012 |
| Destination, reasons and limits are parameters | Policy changes need approval, not a release | PAY-P-12..15, ADR-0018 |

## Failure handling
| Failure | Behaviour |
|---|---|
| pricing unreachable during a fare review | The request goes to the agent queue instead of automatic approval (F21) |
| trust-safety unreachable (stand-in today) | No automatic approval; agent queue (payments TSD §6) |
| PSP refund fails or times out | The workflow retries with the same key `refund:{id}`; one refund at most (F22) |
| pricing down when `Refunded` arrives | The voucher is issued when pricing catches up (consumer lag); the rider sees "voucher pending" |
| A duplicate `Refunded` or `VoucherIssued` | One voucher per `refund_id`; ledger posts once per `journal_ref` (F18) |

## Open for Finance
- What an expired refund voucher becomes in the accounts (breakage income, or kept as a liability until the rider
  asks for a bank transfer). The flow above only fixes that the ledger records it on `VoucherExpired`.
