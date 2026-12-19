# Hardening plan (round 1)

| | |
|---|---|
| Status | **Round 1 built** 2026-12-05; open items in §5.2 |
| Inputs | [Threat model](../05-cross-cutting/threat-model.md) controls, [conventions §5.1 and §7](../04-tsd/00-service-conventions.md), [NFR §6](../01-requirements/nfr.md), every TSD's §10 and "not built" list |
| Decisions | [ADR-0017](../adr/0017-service-identity-and-authorisation.md) caller identity, [ADR-0018](../adr/0018-parameter-store.md) parameter store, [ADR-0019](../adr/0019-ci-cd-and-supply-chain.md) CI/CD and supply chain |

## 1. Why now
The booking, payment and maps paths run end to end on the local stack (ADR-0015). Every service so far trusts the
network: any process that can reach a port can call any RPC, a domain service believes whatever user or staff
identity a caller puts in metadata, FSD parameters are Go constants that change only with a deploy, and nothing
checks a change before it lands. Each further feature (trust and safety, payments phase 2, the mobile apps) would
be built on that trust and have to be revisited. Hardening first means later work inherits the controls instead of
retrofitting them.

The threat model already chose the controls; most were deferred because they need AWS (IAM, KMS, Istio, WAF).
Round 1 builds every control that does **not** need AWS, in a form that carries over unchanged when AWS arrives, and
records the AWS-bound rest as the deployment phase's work.

## 2. Round 1 scope

| # | Control | Threats | Local form | Carries to AWS as |
|---|---|---|---|---|
| H1 | **Caller identity and per-RPC allowlists**, default deny | TM-20, TM-23 | mTLS with a dev CA; each service's certificate carries its SPIFFE ID; an interceptor checks the caller against the RPC's allowlist (ADR-0017) | The same allowlist tables generate Istio `AuthorizationPolicy` for the waypoints; ztunnel does the mTLS |
| H2 | **Staff metadata only from ops-bff**; staff roles checked in the domain service | TM-23, TM-41 | `x-staff-*` refused unless the caller is ops-bff; per-RPC staff roles | Unchanged |
| H3 | **Object-level authorisation** in domain services; role claim checked again | TM-07, TM-13 | Domain services verify the forwarded token (`internal/authn`) and check ownership per resource; mismatch → `NOT_FOUND`; a test per RPC calls as a second user | Unchanged |
| H4 | **Event producer checks** | TM-22 | Consumers accept an event only if its CloudEvents `source` is the topic's owner | Plus MSK IAM produce ACLs per topic |
| H5 | **Ledger append-only by grants** | TM-31 | The service role loses `UPDATE`/`DELETE` on journal and entry tables | Unchanged (Aurora roles) |
| H6 | **RPC limits**: message size, deadlines | TM-20 (blast radius), NFR §7 | grpcx sets receive limits and a default deadline for calls without one | Unchanged |
| H7 | **Client IP to identity** for OTP limits | TM-02 | BFFs forward the client IP (from the trusted proxy hop) in metadata; identity enforces per-IP and per-prefix limits | CloudFront/ALB set the forwarded header |
| H8 | **Parameter store** with four-eyes | TM-41, OPS-BR-01, NFR §3 inv. 5 | `internal/params`: versioned sets per owning service, lifecycle, approval by a second person, activation event, every decision records the version (ADR-0018) | Unchanged |
| H9 | **CI and supply chain** | TM-50, TM-51, TM-52 | GitHub Actions: build, vet, lint, unit and integration tests, `buf breaking`, `govulncheck`, secret scan; Renovate (built with a 14-day minimum release age, removed 2026-12-19); distroless non-root images with SBOM (ADR-0019) | Plus image signing, ECR push through GitHub OIDC, ArgoCD |

## 3. Left for the AWS deployment phase
Recorded so they are not lost; each needs AWS or a vendor:
- Istio ambient install, waypoints and the generated policies applied (H1's production half); IRSA roles per
  service (TM-21); MSK IAM ACLs (TM-22's second half); KMS for field encryption, quote and token signing keys
  (identity TSD §10, pricing §10); Secrets Manager and AppConfig.
- WAF, Shield and CloudFront rules (TM-11, TM-15); GuardDuty, Pod Security Standards, Bottlerocket (TM-25).
- Backups, vault lock, SCPs, break-glass access (TM-30, TM-33, TM-45); Terraform with policy checks (TM-53).
- Image signing verified at admission (cosign + Kyverno, TM-51); CD through ArgoCD.
- Real attestation verifiers (Play Integrity, App Attest; TM-03): they need the mobile apps and Google/Apple keys.

## 4. Acceptance
Round 1 is done when:
1. A service started without a certificate, or with another service's identity, is refused by every RPC it is not
   listed for; the e2e test passes with every service on mTLS and default deny.
2. Each domain RPC that takes a user-owned resource has a test calling it as a second user and getting `NOT_FOUND`.
3. A forged event (wrong `source`) is dead-lettered, not applied; `UPDATE` on a ledger entry fails for the service role.
4. A parameter change goes propose → approve (by someone else) → active without a deploy, and the next quote, offer
   or fare records the new version.
5. The CI workflows pass locally with `act`-equivalent commands (`make ci`), and the docs' status tables say what
   is built.

## 5. Result

Verified 2026-12-05: `make ci` passes; `make test-integration` passes; `make e2e` passes all 17 steps (83 s), and the
logs of every service in that run hold no errors, no dead letters and no permission failures. The only warnings
are the expected ones: the local attestation and OTP stand-ins, surge skipped for want of supply samples, and the
unpaid-trip block the test causes on purpose. Re-run after the close-out (identity's set, `params_version` on the
decision rows, the image): all pass again, and the e2e databases hold `trip@/v1`, `payments@/v1` and
`driver-supply@/v1` on the rows that run decided.

### 5.1 What was built, and the evidence
| # | Built | Evidence |
|---|---|---|
| H1 | `internal/devca` + `make certs`; `grpcx` serves and dials TLS 1.3 with client certificates; `internal/rpcpolicy` holds every service's allowlist; `tools/meshpolicy` generates the Istio policies (`make meshpolicy`) | `grpcx` `TestPolicy`; `rpcpolicy` `TestPolicyNamesRealMethods`; e2e step "services refuse callers not on their allowlist" (as maps, and in plaintext) |
| H2 | Staff metadata refused from anyone but ops-bff; staff roles per RPC in the service | `TestPolicy`; the same e2e step (driver-bff with staff metadata) |
| H3 | Ownership rules per RPC (`rpcpolicy.SubjectsFor`, `authn.SubjectInterceptor`) in trip, payments, dispatch, pricing, ledger, driver-supply; resource-level checks (`authn.Owns`) for `GetTrip` and `GetTripPayment` | `TestEveryUserRPCRefusesASecondUser` (every listed RPC as a second user); `TestGetTripAsASecondUser`; e2e "another rider cannot see the trip" |
| H4 | `kafkax` dead-letters an event whose `source` is not an expected producer (`EVENT_SOURCE_NOT_ALLOWED`); `rpcpolicy.EventProducers` per topic | `kafkax` source test; e2e logs show no such dead letter |
| H5 | Ledger: `UPDATE`, `DELETE`, `TRUNCATE` revoked from the service role, statement triggers against `TRUNCATE`; `UPDATE (id)` given back on `journal_transactions` only, because foreign-key checks lock the referenced row (migration 0003; the row trigger still refuses every update) | Ledger store tests now run as a non-superuser role that owns the schema (`pgtest.ServicePool`): they failed with "permission denied" before 0003, which the e2e test found first |
| H6 | 4 MiB receive limit on every server; 2 s default deadline on calls without one | `grpcx` options |
| H7 | BFFs forward `x-client-ip`; identity limits OTPs per /24 or /48 and alarms on number prefixes | `TestOtpRateLimitPerNetwork`, `TestLimitKeys` |
| H8 | `internal/params` (ADR-0018) adopted by trip, dispatch, pricing, driver-supply, payments, maps and identity; decisions record their version in `params_version` (ADR-0018 "As built"); `rh.params.v1.ParamsService`; ops-bff `/v1/params` | Kit tests (four-eyes, stale proposals, scheduling, immutability, another pod reloading on `NOTIFY`); `TestDefaultParamsAreValid` per service; the trip, payments and driver-supply store tests read `params_version` back from each decision row; identity's `TestParamsGuardRevocation`; e2e "a parameter change needs a second admin" (dispatch four-eyes; identity refuses a 2 h access token) |
| H9 | `.github/workflows/{ci,integration,e2e,images}.yaml`, `make ci`, Renovate, gitleaks and golangci-lint configs, `deploy/docker/service.Dockerfile`; Go toolchain 1.26.3 → 1.26.11 | `govulncheck`: 23 reachable standard-library vulnerabilities before the toolchain bump, 0 after; golangci-lint found 55 issues on its first run (unchecked errors, unclosed test responses, unused code, errors compared without `errors.Is`), all fixed or annotated with the reason; `make ci` passes locally (gitleaks: no leaks in history or in the tree to be committed) |

### 5.2 Open items
- Acceptance 5 is met: `make ci` passes locally, the image builds (trip: arm64, distroless, 45 MB, `nonroot`), and
  `ci`, `integration` and `images` pass on GitHub. The nightly e2e has not run there yet.
- Location's parameters stay code (it has no database).
