# Regulatory Register (Malaysia)

| | |
|---|---|
| Status | Draft — **every item must be confirmed by Malaysian legal counsel before it drives a design decision** |
| Owner | Founders + Legal; architecture impact owned by Principal Architect |
| Last updated | 2026-12-15 |

This register records what we *believe* applies, and — the part architecture cares about — what each item forces
into the system. Status values: `To verify` → `Confirmed` → `Designed` → `Implemented`.

| ID | Area | Expected requirement (to verify) | Architecture impact | Status |
|---|---|---|---|---|
| REG-01 | **E-hailing operator licensing** (APAD, Peninsular Malaysia) | Platform must hold an e-hailing intermediation/operator licence; conditions may include data reporting to the authority. Sabah & Sarawak have separate commercial-vehicle licensing. | Regulator-reporting pipeline from the data platform; per-state configuration of rules; launch gating by licence region (geofence) | To verify |
| REG-02 | **Driver eligibility** | Drivers hold a PSV licence for e-hailing; vehicles hold an e-hailing vehicle permit (EVP), valid commercial insurance; vehicle age/inspection rules apply. | Driver Supply service: document capture, expiry tracking, automatic suspension on expiry, audit trail of who approved | To verify |
| REG-03 | **Personal data** — PDPA 2010 (incl. 2024 amendments) | Consent and notice; Data Protection Officer; breach notification to the Commissioner within a set period; data portability; cross-border transfer rules. | Data classification (PII tiers), field-level encryption for IC numbers/documents, retention & deletion jobs, consent records, breach runbook, DR region choice (ap-southeast-1) checked against transfer rules | To verify |
| REG-04 | **Stored value / e-money** — Bank Negara Malaysia | Holding customer balances requires e-money approval. **Decision: no wallet at MVP.** | No rider balance accounts in ledger; driver commission balance (for cash trips) must be structured so it isn't stored value — **legal opinion required**. Cash-trip refunds proposed as single-use vouchers with no cash value (PAY-BR-18) | To verify |
| REG-05 | **Collecting on behalf of drivers** | Platform collects card/e-wallet fares and pays drivers; structure (merchant of record vs. payment facilitation) has licensing and tax consequences. | PSP choice must support split settlement or we act as merchant of record with a payout ledger; impacts ledger chart of accounts. **Proposed 2026-12-15:** limited payment collection agent for the driver, as Grab and Uber (PAY-BR-20); the ledger's driver payable already fits | To verify |
| REG-06 | **Gig worker protections** — Gig Workers Act 2025 and self-employment social security (PERKESO) | Possible obligations: written terms, earnings statements, deductions/contributions remitted by platform, dispute processes. | Earnings statements per period; configurable statutory deductions in payout calculation; deactivation workflow with appeal and audit | To verify |
| REG-07 | **Bike-taxi** | Legal status of motorcycle e-hailing has varied by period and area. | Product tier flag per city; Valhalla motorcycle costing available (ADR-0002); do not hard-code tiers | To verify |
| REG-08 | **E-invoicing** — LHDN MyInvois | Phased mandatory e-invoicing; may require e-invoices for rider receipts above thresholds and self-billed e-invoices for driver payouts. | Invoicing component in Payments; async submission with retry (Temporal); store LHDN validation IDs on receipts | To verify |
| REG-09 | **Tax** — SST (service tax), income tax reporting | Service tax may apply to platform fees; driver income reporting. | Tax engine as configurable rules by line item; ledger accounts per tax type | To verify |
| REG-10 | **Fares and surge** | Authority may cap or require disclosure of surge/fare structure. | Pricing service: configurable surge caps per city/tier, rider-facing fare breakdown stored with each quote | To verify |
| REG-11 | **Consumer protection** | Clear refund/cancellation terms; pricing transparency. | Quote snapshot is immutable and linked to the trip; cancellation policy versioned | To verify |
| REG-12 | **Accessibility & anti-discrimination** | Dispatch must not discriminate by protected attributes. | Dispatch features audited; no rider demographic inputs to matching | To verify |
| REG-13 | **Cybersecurity** — Cybersecurity Act 2024 and sectoral guidelines | Likely not designated as critical infrastructure at startup scale; re-check as we grow. | Baseline: ISO 27001-aligned controls, audit logging, incident response | To verify |
| REG-14 | **Airport and transport-hub access** | Pickups at KLIA and some hubs need concessions/permits. | Zone rules + queue management in Dispatch, geofenced pickup points | To verify |

## What the local build already assumes (2026-12-15)

Nothing here is confirmed by counsel; every status above stays `To verify`. The backend runs locally on these working
assumptions, and each says where counsel's answer would land: a **parameter** is a versioned, four-eyes configuration
change with no release ([ADR-0018](../adr/0018-parameter-store.md)); **code** means a build.

| ID | Working assumption in the build | If counsel says otherwise |
|---|---|---|
| REG-02 | Drivers upload MyKad, licence, PSV and, per vehicle, registration and EVP; an expired document suspends the driver or the vehicle; vehicle age 14 / 14 / 10 years per service type (owner's decision S3: placeholders) | Age, seats and model lists: parameter (`SVC-P-01..04`). Document kinds per city: code today (versioned configuration is planned, driver-supply TSD §8) |
| REG-03 | IC number and legal name field-encrypted; no personal data or coordinates in logs; selfies deleted after 30 days | Retention periods and deletion: code (account deletion is not built yet, identity TSD §12) |
| REG-04 | No rider wallet; a cash-trip driver's commission is a debt in the ledger that blocks cash jobs above a limit, not a stored balance | Ledger structure: code |
| REG-05 | The platform captures card fares through a PSP and owes drivers their earnings in its ledger (local stand-in PSP only) | PSP model and posting templates: code (payments TSD open question 1) |
| REG-07 | Service types are configuration with behaviour classes in code; only the `car` class exists | A bike type needs a `bike` class built first, then configuration only |
| REG-10 | Surge capped per city and type, plus an emergency cap per city; every quote keeps its fare lines | Caps: parameter |
| REG-11 | Quotes are signed and immutable; fare and cancellation rules are versioned parameter sets, and a trip records the version it used | — |
| REG-12 | Dispatch reads no rider demographics | — |

Not built, so not yet assumed: regulator reporting (REG-01), earnings statements and statutory deductions (REG-06),
e-invoices (REG-08), tax lines (REG-09), airport zones and queues (REG-14).

## Items that block launch

REG-01, REG-02, REG-03, REG-05 and REG-08 are launch blockers. Each needs a counsel-confirmed position before
the corresponding FSD section is finalised.
