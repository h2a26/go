# ADR-0008: Workflow orchestration — Temporal for money and long-running processes

| | |
|---|---|
| Status | **Proposed** — hosting choice confirmed by small spike |
| Date | 2026-12-02 |
| Deciders | Principal Architect, Payments lead |
| Related | ADR-0007, ADR-0012 (ledger), REG-03 (PDPA), REG-08 (e-invoicing), NFR §1 (payments degradation) |

## Context and problem statement

Several processes span minutes to days and talk to unreliable external systems:
- Charge capture with PSP retries and 3-D Secure; refunds; chargebacks
- Driver payouts (batch, bank responses, failures, re-tries) and earnings statements
- LHDN e-invoice submission with validation callbacks (REG-08)
- Driver onboarding: document checks, third-party verification, human approval, expiry reminders

Hand-rolled state machines + cron + outbox for these are a classic source of stuck money and silent failures.

## Decision drivers
1. Durable execution: survive crashes and deploys mid-process without losing or duplicating side effects.
2. Visibility: ops can see where each payment/payout is stuck.
3. Go-native developer experience; testable workflows.
4. Data residency for payloads containing PII/financial data (REG-03).

## Considered options

| Option | Verdict |
|---|---|
| **Temporal (Go SDK)** | **Chosen** |
| AWS Step Functions | Managed, but JSON/ASL state machines are awkward for complex Go logic; per-transition cost; harder local testing |
| Home-grown state machine + outbox + schedulers | Cheapest to start, most expensive to get right |
| Cadence | Predecessor of Temporal; smaller ecosystem today |

## Decision

### Scope — use Temporal for
Payment capture/refund/chargeback, payouts and settlement, e-invoicing, driver onboarding and document-expiry
workflows, scheduled rides (later), promo budget accounting (later).

### Explicitly not for
The **dispatch and live-trip hot path** (sub-second latency, high event rate) — those stay in dispatch/trip services
with Postgres + events. Trip completion *starts* a payment workflow; it never waits on one.

### Hosting
- **Preferred: Temporal Cloud** in the nearest acceptable region, **with client-side payload encryption**
  (custom Data Converter, KMS-managed keys) so Temporal never sees plaintext PII or card-adjacent data.
  Requires REG-03 cross-border review (workflow metadata and encrypted payloads leave Malaysia).
- **Fallback: self-hosted Temporal on EKS** with Aurora PostgreSQL persistence in ap-southeast-5 if residency review
  says no. Budget platform-team time for upgrades and history-shard sizing.

### Conventions
- Activities are idempotent, keyed by business IDs (`trip_id`, `payout_batch_id`) — PSP and bank idempotency keys
  derived from them.
- Every money-moving activity writes its ledger entry (ADR-0012) as part of the same step result; workflows never hold balances.
- Workflow versioning via Temporal's patching API; no breaking changes to running workflows.
- Separate namespaces per domain (`payments`, `payouts`, `onboarding`) for isolation and retention policy.

## Consequences
**Positive** — retries, timeouts and compensation are declarative; stuck payments are visible and replayable.
**Negative / risks** — new runtime to learn (deterministic workflow code rules); Cloud dependency or self-host ops;
residency review is on the critical path for the hosting choice.

## Validation (small spike)
- Kill workers mid-capture 100 times → zero double charges, zero lost captures.
- PSP sandbox down 30 min → captures complete after recovery without manual action.
- Confirm encrypted payloads are unreadable in the Temporal UI without the codec server.
