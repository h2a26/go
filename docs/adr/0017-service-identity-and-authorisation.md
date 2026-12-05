# ADR-0017: Service identity and per-RPC authorisation, locally and on the mesh

| | |
|---|---|
| Status | **Accepted** (local half built in hardening round 1; mesh half applied with the AWS deployment) |
| Date | 2026-12-05 |
| Deciders | Principal Architect |
| Related | ADR-0005 (Istio ambient mTLS), ADR-0013 (tokens), ADR-0015 (local stack), conventions §5.1, threat model TM-07/13/20/23 |

## Context and problem statement
ADR-0005 puts mTLS and authorisation in the mesh: ztunnel gives every pod a SPIFFE identity, and per-RPC
allowlists (every TSD §10) are Istio `AuthorizationPolicy`. The laptop has no mesh, so today any process that
reaches a port can call any RPC, and the allowlists exist only as prose. Two things also need the caller's identity
inside the service, not only at the mesh: staff metadata (`x-staff-*`) is to be trusted only from ops-bff (TM-23),
and services must know whether a call carries a user (object-level checks, TM-07) or is service-to-service.

## Decision drivers
1. Allowlists must be code, tested on every local run, not prose that drifts from what the services call.
2. One source of truth for local enforcement and production mesh policy.
3. Production keeps ADR-0005: no sidecars, no application-managed certificate rotation in AWS.
4. Running a service on a laptop stays a single `make run-*` with no extra infrastructure.

## Considered options
1. **Local mTLS with a dev CA and in-process allowlists; the same tables generate mesh policy.** Each service gets a
   certificate whose URI SAN is its SPIFFE ID (`spiffe://cluster.local/ns/rh/sa/<service>`, Istio's format).
   grpcx serves and dials with it; an interceptor reads the peer's ID and checks the RPC's allowlist.
2. Signed caller tokens in metadata, no TLS. Simple to debug, but a different mechanism from production, and a
   stolen token works from anywhere.
3. Mesh only: write the policies for Istio and enforce nothing locally. Policies are never exercised until AWS.

## Decision
Option 1.
- **Identity.** `make certs` (`tools/devca`) creates a local CA and one certificate per service and for the
  developer in the ignored `data/certs/`. Leaf certificates last 1 year; the CA key never leaves the laptop. The
  SPIFFE IDs use Istio's format so the tables need no translation.
- **Policy as code.** Each service declares a table: full RPC method → callers (service names), and for staff RPCs
  the staff roles. Anything not listed is denied (`PERMISSION_DENIED`, reason `CALLER_NOT_ALLOWED`); health checks
  are open; reflection and every RPC are open to the developer identity only with `ENV=local`.
- **Modes** (`MESH_MODE`): `mtls` — the service terminates TLS and enforces its table (local, CI, any
  environment without a mesh; the default); `mesh` — plaintext to ztunnel, the waypoint enforces the generated
  `AuthorizationPolicy` and the service trusts it. `mesh` is refused with `ENV=local`.
- **Staff and user metadata.** `x-staff-*` from any caller but ops-bff is refused. User tokens are verified by
  `internal/authn` in every service that has user-owned resources; ownership checks follow conventions §5.1.
- **Generation.** `tools/meshpolicy` prints the Istio `AuthorizationPolicy` per service from the same tables, for the
  deployment phase (`make meshpolicy` writes `deploy/k8s/mesh/authorization-policies.yaml`; `make generated` in CI
  fails if it is stale).
- **As built.** `internal/grpcx` (mesh.go) serves and dials with TLS 1.3 and client certificates; the tables are
  `internal/rpcpolicy` (one file for the whole call graph, `TestPolicyNamesRealMethods` keeps them honest); per-RPC
  user ownership rules sit beside them (`SubjectsFor`, conventions §5.1). The e2e test calls trip as maps, as
  driver-bff with staff metadata and in plaintext, and expects each to be refused.

## Consequences
**Positive**
- Every e2e run proves the allowlists: a missing entry fails the test; an extra one shows in review as code.
- Production gets exactly the tested policy. TM-23 holds in both modes: in `mtls` the service refuses staff metadata
  from any caller but ops-bff; in `mesh` the generated DENY policy (`<svc>-staff-only-from-ops-bff`) does it at the
  waypoint, and in both the service checks the staff role per RPC itself.

**Negative / risks**
- Local debugging with `buf curl` needs the developer certificate flags (`make certs` prints them).
- In `mesh` mode per-RPC enforcement depends on waypoints being deployed for every namespace that needs L7 policy;
  the deployment phase must verify a plaintext or wrong-identity call is refused (ADR-0005 validation).
- Tools that call services (fleetsim's platform mode) need a certificate; they use the developer identity.

## Validation
- e2e passes with every service in `mtls` mode and default deny.
- A test calls each service with a wrong identity and gets `PERMISSION_DENIED`.
- Reopen if Istio ambient cannot express per-method policy for gRPC on waypoints in the target version.
