# Threat Model

| | |
|---|---|
| Status | **Deferred** (see [Phase 5 index](README.md)). Draft — reviewed against the 12 TSDs; external pen test and ASVS L2 review still to run before launch |
| Last updated | 2026-12-03 |
| Inputs | [NFR §6](../01-requirements/nfr.md), [ADR-0013](../adr/0013-identity-and-auth.md), [AWS deployment](../02-hla/aws-deployment.md), [TSDs](../04-tsd/README.md), [REG-03, REG-13](../00-business/regulatory-register.md) |

## 1. Method and scope
- **STRIDE per trust boundary** (§4), then a per-service summary (§5) so each TSD owner sees their share.
- Risk = likelihood × impact, each High / Medium / Low. "Residual" is the risk left after the listed controls.
- Threat IDs `TM-nn` are stable; a control that changes must update the row.
- In scope: apps and their APIs, the device connection plane, services and data stores, staff tooling, CI/CD and the
  AWS organisation. Out of scope: physical security of AWS, the internal security of vendors (covered by contracts).

## 2. Assets

| Asset | Class | Where | Why it matters |
|---|---|---|---|
| IC numbers, driver documents, selfies, bank accounts | P0 | `accounts` (field-encrypted), S3 `driver-documents`, `ledger` cluster | Identity theft; PDPA breach notification |
| Phone numbers, names, emergency contacts, chat | P1 | identity (field-encrypted), notification | Harassment, account takeover |
| **Live and historical location** of riders and drivers | P1 | `valkey-geo`, traces in S3, Kafka | Stalking and physical harm — the highest-impact privacy asset |
| Money: charges, refunds, payouts, ledger | — | `ledger` cluster, PSP, bank rail | Direct financial loss |
| Accounts and sessions | — | identity, `valkey-edge` | Takeover leads to all of the above |
| Pricing rules, quote signing keys, promo budgets | — | `platform`, KMS | Fare manipulation, promo drain |
| Staff privileges and the audit log | — | IdP, `ops.audit.v1`, S3 Object Lock | Insider abuse, loss of accountability |
| Build pipeline and images | — | GitHub, ECR, ArgoCD | One compromise reaches every service |

## 3. Attackers

| ID | Attacker | Goal | Typical means |
|---|---|---|---|
| AT1 | Fraudulent driver | Earn more than earned | GPS spoofing, emulators, account renting, detours, fake waiting, collusion with riders |
| AT2 | Fraudulent rider | Ride free or cheap | Promo farming, refund abuse, chargebacks, unpaid cash trips, stolen cards |
| AT3 | External attacker | Data, money, disruption | SMS pumping, OTP interception or SIM swap, API scraping, IDOR, DDoS, card testing |
| AT4 | Stalker or abuser | Find a specific person | Booking near someone, abusing share links, nearby-cars map, chat |
| AT5 | Malicious or careless insider | Data or money | Ops console abuse, P0 reveals, self-dealing refunds |
| AT6 | Compromised workload or vendor | Lateral movement | Pod RCE, leaked credentials, poisoned dependency, compromised SaaS |

## 4. Trust boundaries and threats

```mermaid
flowchart LR
  subgraph Internet["Untrusted: internet"]
    APP["Rider and driver apps"]
    WEB["Share-trip page viewers"]
    PSPW["PSP, SMS, CPaaS webhooks"]
  end
  subgraph Edge["Boundary B1: edge"]
    CF["CloudFront + WAF"]
    NLB["NLB QUIC passthrough"]
  end
  subgraph Mesh["Boundary B2: service mesh, SPIFFE mTLS"]
    BFF["BFFs"]
    GW["device-gateway"]
    SVC["Domain services"]
  end
  subgraph Data["Boundary B3: data stores"]
    DB["Aurora, Valkey, MSK, S3"]
  end
  subgraph Staff["Boundary B4: staff"]
    OPS["Ops console via IdP-aware proxy"]
  end
  subgraph Build["Boundary B5: supply chain"]
    CI["GitHub, CI, ECR, ArgoCD, Terraform"]
  end
  VND["Vendors: PSP, KYC, Google, SMS, Temporal Cloud"]
  APP --> CF --> BFF
  APP --> NLB --> GW
  WEB --> CF
  PSPW --> CF
  OPS --> BFF
  BFF & GW --> SVC --> DB
  SVC --> VND
  CI --> Mesh
```

### B1 — Internet to edge (apps, web, webhooks)

| ID | STRIDE | Threat | Controls | Residual |
|---|---|---|---|---|
| TM-01 | S | OTP interception, SIM swap, or social engineering gives an attacker the account | WhatsApp-first OTP; driver device binding with liveness on new devices (identity TSD §5.4); step-up for payout, bank and phone changes; bank-change cool-off (PAY-BR-08); new-device sign-in notice by push to the previous device and by SMS (identity TSD §5.4) | Medium — SIM swap on riders remains possible; impact bounded by step-up |
| TM-02 | S | SMS pumping (toll fraud) through the OTP endpoint | Per-phone, per-device, per-IP and per-prefix limits; attestation-based risk; WhatsApp-only mode; spend alarm (identity TSD §5.1) | Low |
| TM-03 | S | Modified app, emulator or script posing as a driver app | Play Integrity / App Attest at sign-in and every 20 h (`att`, `att_at` claims); `GoOnline` refuses stale attestation | Medium — attestation bypasses exist; backed by SAF-BR-01 behaviour signals |
| TM-04 | T | GPS spoofing to inflate fares or jump the queue | `is_mock`, speed and teleport checks (SAF-BR-01/02); fare from map-matched trace with confidence fallback to the upfront fare (PRC-BR-04) | Medium |
| TM-05 | T | Forged or altered quote at booking | Quotes signed with Ed25519 and claimed once (pricing TSD §5) | Low |
| TM-06 | T | Forged PSP, SMS or CPaaS webhook | Signature check, provider IP allowlists where offered, deduplication by provider event ID, state confirmed by polling the provider before money moves (payments TSD §6) | Low |
| TM-07 | I | **IDOR**: a user reads or changes another user's trip, receipt or chat by changing an ID | Object-level authorisation in the domain service, not only in the BFF (conventions §5.1, added by this review); IDs are UUIDv7, never sequential; contract tests per endpoint with a second user | Low once §5.1 is enforced — **was a gap** |
| TM-08 | I | Stalking through the nearby-cars map | Anonymous, jittered, cell-based snapshots; no driver IDs; only served cells answered (bffs TSD §5.4). No per-IP scraping rule on this path (cost model §2): scraping yields only what any rider sees | Low |
| TM-09 | I | Share-trip link forwarded or guessed | 128-bit token stored as a hash, expires `SAF-P-02` after the trip, revocable, no phone numbers (trust-safety TSD §5.2) | Low |
| TM-10 | I | Locating a specific driver by repeatedly booking near them and cancelling | Driver details only after assignment; cancellation fees (TRP-BR-01..04; a `DRIVER_ASKED` claim avoids them, so repeated claims are reviewed, TRP-BR-12); booking and cancel rate limits; repeated book-and-cancel with the same driver flagged (trust-safety TSD §5.4, extra rule) | Medium — inherent to ride-hailing |
| TM-11 | D | Volumetric DDoS on CloudFront or the NLB UDP listener | Shield Standard; WAF rate rules; QUIC address validation and Retry under load; per-IP connection and handshake caps on the gateway; connections without an authenticated request within 5 s closed (gateway TSD §3.2) | Medium — **Shield Advanced** decision at Year 1 (§6) |
| TM-12 | D | Fake bookings that tie up drivers | Per-user and per-device booking limits; cancellation fees; risk restrictions; `UNPAID_BALANCE` booking blocks | Low |
| TM-13 | E | Rider token used on driver endpoints | `role` claim checked by endpoint policy (bffs TSD §3) and again by the domain service | Low |
| TM-14 | S | Card testing through the card-add flow | PSP-hosted card entry; `CheckRisk(ADD_CARD)` counting attempts; 3-D Secure step-up (SAF-BR-06) | Low |
| TM-15 | D | Flooding the WAF-less nearby-cars distribution to run up request charges | Request-rate alarm attaches a pre-built WAF web ACL with per-IP limits; Origin Shield and the cell allowlist keep origin load bounded | Low |

### B2 — Inside the mesh

| ID | STRIDE | Threat | Controls | Residual |
|---|---|---|---|---|
| TM-20 | S | A compromised pod calls services it should not | Istio ambient mTLS with SPIFFE identities; per-RPC allowlists in every TSD §10; default deny | Low |
| TM-21 | E | Compromised pod uses its AWS role broadly | IRSA (or Pod Identity) role per service, least privilege, no `*` actions on data; S3 prefixes and KMS keys per data domain | Low |
| TM-22 | T | Forged Kafka events (e.g. a fake `FareFinalized`) | MSK IAM auth; produce ACL only for the owning service per topic; consumers trust only expected producers (CloudEvents `source` checked) | Low |
| TM-23 | R | Staff identity spoofed in gRPC metadata | `x-staff-*` trusted only from ops-bff's SPIFFE ID (bffs TSD §5.5) | Low |
| TM-24 | I | PII in logs, traces or metrics | Logging rules (conventions §9); collector redaction processor (observability §6); log-scan job alerts on phone or IC patterns | Medium — needs the scanner to stay tuned |
| TM-25 | E | Container escape or node takeover | Pod Security Standards `restricted`; read-only root, non-root, no privileged pods; Bottlerocket nodes; GuardDuty EKS Runtime Monitoring (AWS deployment §3) | Low |

### B3 — Data stores

| ID | STRIDE | Threat | Controls | Residual |
|---|---|---|---|---|
| TM-30 | I | Database snapshot or backup exfiltrated | KMS per cluster; snapshots copied only to the backup account; SCP denies sharing snapshots outside the organisation | Low |
| TM-31 | T | Ledger rows altered directly | Append-only by grants: the service role has no `UPDATE`/`DELETE` on `journal_transactions` and `ledger_entries` (only `account_balances` is updated, inside the posting function, and is checked against the entries, payments TSD §5.8); daily journal hash chain written to S3 Object Lock and checked next day | Low |
| TM-32 | I | P0 fields read by anyone with SQL access | Field-level encryption with per-domain KMS keys; blind indexes for lookups; human SQL access to prod only through break-glass (§4, B4) | Low |
| TM-33 | D | Ransomware-style deletion with stolen admin credentials | AWS Backup vault lock in a separate account; deletion protection on Aurora; S3 versioning and Object Lock for audit; SCPs (DR doc §3) | Low |
| TM-34 | I | Location history kept longer than needed | Retention jobs per REG-03; traces in S3 with lifecycle rules; raw pings 3 days in Kafka | Medium — period not yet set by Legal |
| TM-35 | I, T | A photo of an IC or licence is read, or swapped, on its way or in the store | Signed URLs for 5 minutes that fix the key, size and checksum; random keys, no public access; URLs and keys never logged; a reviewer's view is audited before the URL is signed (driver-supply TSD §5.8). The app sends the photo without its session headers and keeps none | Low |

### B4 — Staff and the ops console

| ID | STRIDE | Threat | Controls | Residual |
|---|---|---|---|---|
| TM-40 | S | Phished staff account | Company IdP with phishing-resistant MFA (FIDO2); IdP-aware proxy in front of the console (§6 decision); session bound to device posture | Low |
| TM-41 | E | Agent exceeds role (large refunds, mass suspensions) | Role limits OPS-P-01/02; JIT elevation; four-eyes for bulk actions (OPS-BR-06) and config (OPS-BR-01) | Low |
| TM-42 | I | Agent browses P0 data out of curiosity | Masked by default; reveal needs a reason and is audited (OPS-FR-02); weekly reveal review; anomaly alert on reveal volume per agent | Medium |
| TM-43 | R | Agent denies an action | Audit before action to `ops.audit.v1`, stored with Object Lock (bffs TSD §5.5) | Low |
| TM-44 | T | Agent refunds themselves or a friend | OPS-BR-05 self-action refusal; refunds to the original method only; refund patterns per agent monitored | Low |
| TM-45 | E | Engineer uses prod access to change data | No standing human prod access; break-glass role with two-person approval, session recording (SSM), auto-expiry 1 h, pages Security | Low |

### B5 — Supply chain and the AWS organisation

| ID | STRIDE | Threat | Controls | Residual |
|---|---|---|---|---|
| TM-50 | T | Malicious dependency or base image | Go module proxy with checksums; `govulncheck` and SCA in CI; Renovate with review; distroless bases; SBOM per image | Medium |
| TM-51 | T | Unreviewed code or image reaches prod | Branch protection with 2 reviewers for prod paths; images signed (cosign) and verified at admission (Kyverno); ArgoCD syncs only from the protected branch | Low |
| TM-52 | E | Long-lived cloud credentials leak from CI | GitHub OIDC to AWS with per-repo roles; no access keys; secret scanning on push | Low |
| TM-53 | E | Terraform change opens a hole | Plan on PR, policy checks (checkov) and SCP guardrails; apply only from CI | Low |
| TM-54 | I | Vendor breach exposes our data | Minimum data to vendors; Temporal payloads encrypted client-side (ADR-0008); PDPA processor agreements; vendor review before onboarding | Medium |

## 5. Per-service summary (STRIDE per service, NFR §6)

| Service | Top threat | Main control | Owner TSD |
|---|---|---|---|
| rider-bff, driver-bff | TM-07 IDOR, TM-11 DDoS | Domain-side authorisation; WAF and limits | [BFFs](../04-tsd/bffs.md) |
| ops-bff | TM-40..45 insider | IdP proxy, JIT, audit before action | [BFFs](../04-tsd/bffs.md) |
| device-gateway, push-router | TM-11 connection floods; TM-03 fake clients | Connection caps, 5 s auth deadline, attestation | [Gateway](../04-tsd/device-gateway-push-router.md) |
| identity | TM-01 takeover, TM-02 pumping | Device binding, step-up, OTP limits | [Identity](../04-tsd/identity.md) |
| driver-supply | TM-03 account renting; P0 documents | Liveness; S3 SSE-KMS, audited views | [Driver supply](../04-tsd/driver-supply.md) |
| location | TM-04 spoofing; TM-34 history retention | Integrity flags; retention jobs | [Location](../04-tsd/location.md) |
| maps | Places content scraping via our adapter | Per-rider autocomplete limits; session tokens | [Maps](../04-tsd/maps.md) |
| pricing | TM-05 quote forgery; promo drain | Signed quotes; budget lock; `BLOCK_PROMO` | [Pricing](../04-tsd/pricing.md) |
| dispatch | Queue jumping with fake positions | Integrity flags exclude suspect drivers | [Dispatch](../04-tsd/dispatch.md) |
| trip | TM-07 IDOR on trips; fare disputes | Ownership checks; immutable quote snapshot | [Trip](../04-tsd/trip.md) |
| payments, ledger | TM-06 webhook forgery; TM-31 ledger tampering | Signatures and polling; append-only grants, hash chain | [Payments and ledger](../04-tsd/payments-ledger.md) |
| notification | Chat used to move users off-platform | Redaction; masked numbers | [Notification](../04-tsd/notification.md) |
| trust-safety | Abuse of reporting to get drivers suspended | Agent review; reversible actions; appeal (DRV-BR-08) | [Trust & safety](../04-tsd/trust-safety.md) |

## 6. Decisions made in this phase
1. **Ops console access path (closes bffs TSD open question 1):** an IdP-aware proxy, **AWS Verified Access**, in
   front of an internal ALB for ops-bff and the console's static site. If Verified Access is not offered in
   ap-southeast-5 (ADR-0011 availability gate), run a self-hosted IdP-aware proxy (Pomerium) on EKS behind an internal
   ALB. No VPN: device-posture and per-request identity checks are stronger than network access.
2. **Object-level authorisation in domain services:** BFFs and the device gateway forward the user's access token
   in gRPC metadata; domain services verify it with `internal/authn` (local, JWKS, same incident-grace rules as the
   BFFs) and check that the subject owns or takes part in the resource. Staff calls use role checks instead.
   Added to [conventions §5.1](../04-tsd/00-service-conventions.md).
3. **Ledger hash chain:** a daily job hashes each day's journal transactions in order, chains the hash with the
   previous day's, and writes it to S3 Object Lock; the next run verifies the chain (TM-31).
4. **Shield Advanced:** not at launch (Shield Standard + WAF); revisit at Year 1 or after the first volumetric
   incident. It costs about USD 3,000 per month plus data fees and adds DDoS cost protection and response-team access.
5. **Bug bounty:** private programme three months after launch, public after a year.

## 7. Security testing before launch
- OWASP ASVS L2 checklist for the three BFF APIs and the device protocol, owned per endpoint group.
- External pen test of APIs, apps (OWASP MASVS) and the ops console; findings above Medium fixed before launch.
- Threat-model review gate: a new endpoint, topic or vendor integration updates this document in the same PR.
- Details of the automated checks are in the [test strategy](test-strategy.md) §7.

## 8. Personal data breach response (REG-03)
Times below assume the PDPA 2024 amendments as currently understood (to be confirmed by counsel).

| Step | Time from detection | Who |
|---|---|---|
| Triage, contain, preserve evidence (no log deletion, snapshot affected stores) | 0–4 h | Security on-call, incident commander |
| Assess scope: data classes (P0/P1), number of people, likely harm | ≤ 24 h | Security, DPO, service owners |
| Notify the Personal Data Protection Commissioner | ≤ 72 h | DPO with Legal |
| Notify affected people when significant harm is likely | ≤ 7 days after notifying the Commissioner | DPO, Comms |
| Post-incident review and control changes in this document | ≤ 14 days | Security |

Supporting design: access logs for P1/P0 reads, the audit topic, and per-domain KMS keys (revoking one key cuts off
one data domain).

## 9. Controls built so far
Hardening round 1 ([hardening.md](../06-delivery/hardening.md)) built every control that does not need AWS. The
rest are recorded there (§3) for the deployment phase.

| Threat | Built (local stack, CI) | Still to build |
|---|---|---|
| TM-02 | Per-phone, per-device and per-IP OTP limits (the BFFs forward the client IP); per-prefix velocity alarm | Attestation-based risk, WhatsApp-only mode, spend alarm |
| TM-07 | Object-level authorisation in trip, payments, dispatch, pricing, ledger and driver-supply; a test calls every user RPC as a second user | Receipts and chat (not built yet) follow the same rules |
| TM-10 | A rider's repeated cancels after assignment with one driver open a `FRAUD` case and block the pair (trust-safety TSD §13.10, `SAF-P-13`) | — |
| TM-14 | `CheckRisk(ADD_CARD)` counts setups per rider and device: 3-D Secure from the third, refused from the sixth (SAF-P-14) | A real PSP's 3-D Secure |
| TM-13 | The role claim is checked again in the domain service (`authn.Subject.Role`) | — |
| TM-20 | mTLS with SPIFFE identities from a dev CA; per-RPC allowlists, default deny, in every service | Istio ambient and the generated policies on EKS |
| TM-22 | Consumers dead-letter an event whose CloudEvents `source` is not an expected producer of the topic | MSK IAM produce ACLs |
| TM-23 | Staff metadata refused unless the caller is ops-bff; staff roles checked per RPC in the service | — (mesh mode adds a waypoint DENY policy) |
| TM-31 | Ledger insert-only by trigger and by grants (`UPDATE`, `DELETE`, `TRUNCATE` revoked) | Daily hash chain to S3 Object Lock |
| TM-35 | Signed uploads and views, the audit before each view, deletion of unused photos after `DRV-P-12`; tests that a URL takes no other content and that the app sends no session header | The bucket with SSE-KMS and no public access; image checks by the OCR vendor |
| TM-41 | Four-eyes parameter changes through ops-bff, audited before they are sent | Role limits, JIT elevation, bulk-action four-eyes |
| TM-50 | `govulncheck` in CI (Go 1.26.12: 0 reachable vulnerabilities), Renovate (no minimum release age since 2026-12-19, ADR-0019), distroless images with SBOM | SCA beyond Go; the workflows have not run on GitHub yet |
| TM-51 | Actions pinned by SHA, read-only workflow tokens | Branch protection (paid on private repositories), cosign and Kyverno, ArgoCD |
| TM-52 | gitleaks on every push (`make secrets`) | GitHub OIDC to AWS |

## 10. Open questions
1. Location-history retention period and anonymisation method (REG-03) — drives TM-34.
2. Whether the Cybersecurity Act 2024 designates us later (REG-13) — would add reporting duties.
3. Whether biometric selfies may be processed by a vendor outside Malaysia (driver-supply open question 2).
