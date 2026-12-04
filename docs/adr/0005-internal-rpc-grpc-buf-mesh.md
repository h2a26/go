# ADR-0005: Internal RPC — gRPC + Buf; mTLS and load balancing on EKS

| | |
|---|---|
| Status | **Proposed** |
| Date | 2026-12-02 |
| Deciders | Principal Architect, Platform lead |
| Related | ADR-0003 (shared schemas), ADR-0006 (BFFs), NFR §6 (mTLS), NFR §7 |

## Context and problem statement

~10 Go services call each other synchronously on latency-critical paths (quote: BFF → Pricing → Maps → Geo).
We want typed contracts, enforced compatibility, mutual TLS, and correct load balancing on Kubernetes.

**Known trap:** gRPC multiplexes requests over long-lived HTTP/2 connections. A plain Kubernetes `ClusterIP`
Service balances *connections* (L4) at connect time, so a client pins to one pod and new pods receive no traffic
after scale-out.

## Decision drivers
1. Contract safety: breaking changes caught in CI.
2. Even load across pods after scale-out and deploys.
3. mTLS everywhere with minimal per-pod overhead.
4. Low operational complexity for a small platform team.

## Considered options for mTLS + balancing

| Option | Verdict |
|---|---|
| **Istio ambient (ztunnel L4 mTLS) + gRPC client-side `round_robin` over headless Services** | **Chosen** |
| Istio sidecar mode | Mature, L7 everywhere, but sidecar CPU/memory per pod and upgrade friction |
| Istio ambient with waypoint proxies for all L7 | Works, adds a hop per call; use only where L7 policy is needed |
| Linkerd | Excellent gRPC LB, but stable release distribution moved to vendor terms — licence review needed |
| Proxyless gRPC xDS | Elegant, but needs an xDS control plane and per-language support; no mTLS for non-gRPC traffic |
| No mesh, client LB + app-level TLS | Cert rotation and identity become our code |

## Decision

### Contracts
- All internal APIs in **Protobuf**, one `proto/` tree in the monorepo, packages `rh.<domain>.v1` (prefix to be set with the company name).
- **Buf**: `buf lint` (STANDARD), `buf breaking` (FILE level) against `main` on every PR, `buf generate` for Go stubs.
- Error model: gRPC status codes + `google.rpc.ErrorInfo`/`BadRequest` details; no business errors hidden in `OK`.
- Library: `google.golang.org/grpc`. (connect-go reconsidered only if browser clients ever call internal APIs.)

### Call discipline (enforced by a shared interceptor library)
- **Deadlines mandatory**; propagated from the edge; server rejects calls with no deadline in prod.
- Retries only for methods annotated idempotent, via gRPC service config, with retry budgets — never retry storms.
- OpenTelemetry interceptors for traces/metrics; `x-request-id` and idempotency keys propagated as metadata.
- Health checking via `grpc.health.v1`; graceful shutdown drains in-flight RPCs on SIGTERM.

### Mesh and load balancing
- **Istio ambient mode**: ztunnel gives transparent L4 **mTLS with SPIFFE identities** and L4 authorization policies, no sidecars.
- Services are exposed internally as **headless Services**; clients use `dns:///svc.ns.svc.cluster.local` with
  `round_robin`, so each client connects to all pods and balances per request.
- Servers set `MaxConnectionAge` (~5 min + jitter) so clients re-resolve DNS and pick up new pods.
- **Waypoint proxies** only for namespaces needing L7 policy (e.g. ops-facing services, per-method authz).

### Why internal traffic stays on HTTP/2 (not HTTP/3)
HTTP/3 is used where the network is hostile: phone ↔ edge (ADR-0001, ADR-0006). Inside the VPC it would cost
more than it gives:
- Its benefits (connection migration, recovery from packet loss, faster handshakes) target lossy, changing
  mobile networks. Pod-to-pod links in a VPC have near-zero loss, stable addresses and long-lived connections.
- QUIC runs in user space and usually costs more CPU per byte than kernel TCP + TLS.
- grpc-go has no supported HTTP/3 transport, and Istio ambient's ztunnel carries traffic over HTTP/2 on TCP.
- Kafka, Valkey and PostgreSQL use their own TCP protocols regardless.

Reopen if grpc-go and the mesh both support HTTP/3 *and* a measured internal benefit exists.

## Consequences
**Positive** — typed, versioned contracts; even balancing without sidecar tax; mTLS by default.
**Negative / risks** — client-side LB relies on DNS re-resolution (mitigated by `MaxConnectionAge`); ambient-mode
operational experience must be built; Istio upgrades are a platform-team responsibility.

## Validation
- Scale a service 3 → 12 pods under load: per-pod RPS within ±15% of mean after 6 min.
- Rolling deploy under load: zero failed RPCs beyond retry budget.
- Verify mTLS: plaintext pod-to-pod call blocked by policy.
