# FSD — Ops Console (`OPS`)

| | |
|---|---|
| Status | Draft |
| Owner services | `ops-bff` + domain services (each owns its own actions) |
| Related | ADR-0006, ADR-0013 (staff SSO, RBAC, just-in-time elevation), NFR §6 (audit), every other FSD |

## 1. Roles

| Role | Can do | Cannot do |
|---|---|---|
| CS agent L1 | Search trips/riders/drivers (PII masked), view trace, refunds up to `OPS-P-01`, answer tickets | View P0 PII, change pricing, suspend drivers |
| CS agent L2 | L1 + refunds up to `OPS-P-02`, fare adjustments, reveal contact details with reason | Pricing, payouts |
| Onboarding reviewer | Driver document review, approve/reject with reasons, view driver P0 documents (each view recorded), refuse a driver in review (DRV-BR-14) | Refunds, pricing |
| Safety agent (first line; outsourced partner, SAF-BR-12) | Safety case queue, live P1 view, suspend drivers/riders pending review, call 999, reveal contact details on a case assigned to them | Pricing, payouts, export or bulk search, close a P1, permanent deactivation, legal holds, police disclosures |
| Safety lead (in-house, on call 24/7) | Safety agent + close P1 cases, clear suspensions after allegations, decide drivers' appeals (DRV-BR-13), permanent deactivation, legal holds, approve police disclosures (SAF-BR-11..13), hold a driver's payouts at once (PAY-BR-29; releasing is Finance's, four-eyes) | Pricing, releasing payouts |
| Finance | Refunds above `OPS-P-02`, payout holds/releases, reconciliation breaks, chargebacks; the books: manual journals and reversals, day and month close, the chart of accounts (PAY-BR-21..23), all four-eyes between two Finance users | Pricing changes alone |
| City ops manager | Fare rules, surge caps, zones, pickup points, promos, driver broadcasts — with approval | Refunds above L2 limit |
| Admin | Role assignment (with second approver), break-glass | Act without audit |

Staff sign in with company SSO + phishing-resistant MFA; sensitive actions need just-in-time elevation (ADR-0013).

## 2. Functional requirements

| ID | Requirement | Priority |
|---|---|---|
| OPS-FR-01 | Global search by trip ID, phone, plate, driver ID, email; results with PII masked by default | MVP |
| OPS-FR-02 | **Reveal PII** requires a reason code; every reveal audited | MVP |
| OPS-FR-03 | Trip view: timeline of states and events, quote snapshot, fare breakdown, map-matched trace replay, offers and dispatch explanation, payments and ledger entries | MVP |
| OPS-FR-04 | Refunds and adjustments within role limits; posted through payments and ledger (never direct balance edits) | MVP |
| OPS-FR-05 | Driver onboarding queue with document viewer, automated-check results, approve/reject per document | MVP |
| OPS-FR-06 | Driver and rider actions: suspend, reactivate, deactivate, with reason and evidence; appeals queue (DRV-BR-08) | MVP |
| OPS-FR-07 | Safety case queue prioritised P1–P4 with SLA timers; live P1 view (SAF-BR-09) | MVP |
| OPS-FR-08 | Config management: fare rules, fees, surge caps, emergency surge cap switch, dispatch parameters, zones and pickup points (map editor), promos | MVP |
| OPS-FR-09 | Live ops map: supply, demand, surge, unmet demand by H3 cell; filters by tier | MVP |
| OPS-FR-10 | Driver broadcast messages by area and segment | MVP |
| OPS-FR-11 | Finance: reconciliation breaks, payout batches, holds, chargeback evidence packs | MVP |
| OPS-FR-12 | Audit log viewer: who did what, when, before/after, reason | MVP |
| OPS-FR-13 | Reports export (from the data lake), including regulator reports [REG-01] | MVP |

## 3. Business rules

| ID | Rule |
|---|---|
| OPS-BR-01 | **Four-eyes** for pricing, surge caps, commission, dispatch weights and promos above `OPS-P-03` budget: one person proposes, another approves. |
| OPS-BR-02 | Config changes are versioned, have an effective time (now or scheduled), and can be rolled back to a previous version in one action. |
| OPS-BR-03 | The emergency surge cap (PRC-BR-08) can be switched on by a city ops manager **without** second approval and must be reviewed within 24 h. |
| OPS-BR-04 | Every write action records actor, role, reason code, free-text note, before/after, and correlation ID; the audit log is append-only and retained per policy. |
| OPS-BR-05 | Agents cannot act on their own accounts or on accounts flagged as related to them. |
| OPS-BR-06 | Bulk actions (e.g. mass suspension) need Admin approval and are rate-limited. |

## 4. Parameters (illustrative)

| ID | Name | Default |
|---|---|---|
| OPS-P-01 | L1 refund limit per trip | RM 20 |
| OPS-P-02 | L2 refund limit per trip | RM 200 |
| OPS-P-03 | Promo budget needing second approval | RM 5,000 |

## 5. Open questions
1. Ticketing tool: build in-console or integrate an existing helpdesk (with masked PII sync)?
2. Outsourced CS: separate role set and stricter PII reveal limits?
