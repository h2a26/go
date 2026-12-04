# ADR-0010: Rust admission rule for hot paths

| | |
|---|---|
| Status | **Proposed** |
| Date | 2026-12-02 |
| Deciders | Principal Architect, Engineering leads |
| Related | ADR-0004 (h3-go cgo), ADR-0009 (batched matching), capacity model §4 |

## Context and problem statement

Go is the platform language. Rust was proposed "only if strictly needed for isolated CPU-bound hot paths".
Without a written rule, a second language tends to spread by preference rather than evidence, doubling build,
tooling, hiring and on-call cost. The capacity model shows no component is throughput-bound at the Year 3 design point.

## Decision drivers
1. One primary language for velocity, shared libraries and on-call.
2. Use the right tool where Go genuinely cannot meet an NFR at acceptable cost.
3. Keep any exception isolated and replaceable.

## Decision

Rust (or any second backend language) is admitted for a component **only if all** of the following hold:

1. **Evidence:** production or load-test profiling shows the hot path consumes **> 30% of the service's CPU** or
   misses an NFR latency target, **after** Go-level optimisation (allocation reduction, `pprof`-guided fixes,
   PGO, algorithmic improvements) has been tried and documented.
2. **Isolation:** it runs as a **separate service behind gRPC** (ADR-0005) — never linked into Go via cgo/FFI on a
   request path. (Existing C libraries via cgo, such as `h3-go`, are judged separately by benchmarks in ADR-0004.)
3. **Benefit:** a prototype shows ≥ 2× improvement in cost or latency on the real workload.
4. **Ownership:** at least two engineers can own and be on call for it.
5. **Its own ADR** recording the above, so the decision is reviewable and reversible.

### Likely future candidates (not approved)
- Batched-matching solver at very high density (ADR-0009 v2)
- Bulk map-matching / segment-speed computation for the traffic model (ADR-0002) — though Valhalla itself is C++
- Fraud feature computation over large windows

## Consequences
**Positive** — Go-only platform at launch; any exception is justified, isolated and documented.
**Negative** — some peak efficiency left on the table until evidence exists (accepted; hardware is cheaper than a second stack at our scale).

## Validation
Review annually or when any service's compute cost exceeds 15% of total infrastructure spend.
