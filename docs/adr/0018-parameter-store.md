# ADR-0018: Parameter store — versioned sets in the owning service, four-eyes, activation events

| | |
|---|---|
| Status | **Accepted**; built in hardening round 1 (trip, dispatch, pricing, driver-supply, payments, maps, identity) |
| Date | 2026-12-05 |
| Deciders | Principal Architect |
| Related | conventions §7, OPS-BR-01, NFR §3 invariant 5 (replayable decisions), ADR-0003 (`platform.params.activated.v1`), threat model TM-41 |

## Context and problem statement
Every FSD has parameters (`TRP-P-*`, `PRC-P-*`, `DSP-P-*`, …). Conventions §7 says they live in the owning service's
database as versioned sets with a lifecycle and four-eyes, and every decision records the version it used. Today they
are Go constants (`domain.DefaultParams()`): a fare rule change needs a deploy, nobody approves it, and a decision's
"params version" is a hard-coded string.

## Decision drivers
1. Changing a parameter must not need a deploy, and must be reviewed by a second person where the FSD says so.
2. Every quote, offer, fare and decision records which version it used (replay and disputes).
3. No new shared database or service on the critical path: parameters stay with their owner (DB per service, ADR-0007).
4. A wrong or missing parameter store must never stop the booking path.

## Considered options
1. **A kit (`internal/params`) used by each owning service**: a `param_sets` table in the service's schema, a typed
   in-memory cache, a lifecycle with four-eyes, an outbox event on activation, and a shared gRPC admin API that
   ops-bff calls.
2. A central parameter service: one place to look, but a new dependency for every decision and a shared schema.
3. AWS AppConfig for business parameters: good for flags, but no four-eyes with our staff roles, no replay by version
   in our database, and not available locally.

## Decision
Option 1.
- **Sets.** A set is a name (`trip`, `pricing.fares`, …) and a scope (`""` or a city), holding the service's typed
  parameter struct as JSON. Versions count up per (name, scope). Lifecycle:
  `PENDING_APPROVAL → SCHEDULED → ACTIVE → SUPERSEDED`, or `REJECTED` (there is no stored draft: the console holds
  it until it is proposed). A set marked four-eyes needs an approver other than the proposer (OPS-BR-01); others
  may be approved by the proposer's own second action. A proposal is a JSON merge patch on the active version, and
  records that version as its base: approving or activating it after another version became active is refused, so
  a change is never silently undone.
- **Validation.** The owning service registers a validator per set; a proposal that fails it is refused, so an
  invalid set can never become active.
- **Activation.** Approval schedules the set (now, or at `activate_at`); an activator moves it to `ACTIVE` in one
  transaction that supersedes the previous version and writes `ParamsActivated` to the outbox
  (`platform.params.activated.v1`).
- **Cache.** Pods load the active version at start and reload on Postgres `NOTIFY` (sent in the activating
  transaction) and every 60 s; `ParamsActivated` is for other services and the lake, not for the owner's own pods,
  so a Kafka outage cannot leave them stale. If the store has no version, the service seeds version 1 from its code
  defaults at start. If the database is unreachable, the last loaded version stays in use. Maps has no outbox, so
  its activations are announced only by `NOTIFY`.
- **Immutability.** A trigger refuses edits to a version's body or proposer, deletes, truncation and any state
  change outside the lifecycle, so a recorded version always replays as it was.
- **Admin API.** `rh.params.v1.ParamsService` (List, Get, Propose, Approve, Reject), served by each owning service and
  callable only by ops-bff (ADR-0017) with the staff role `admin` for proposals and approvals; ops-bff audits each
  call before it is made (bffs TSD §5.5).
- **Recording.** Decisions store the active version string `<name>@<scope>/v<n>`. A service's struct may carry it as
  a field tagged `json:"-"`, filled in by `Stamp`: it is never part of a stored body, and a proposal that names it is
  refused as an unknown field. A decision reads the set once and records that version with its outcome.

## Consequences
**Positive** — no deploy for a parameter change; approvals are enforced in the owning service; replay by version.
**Negative / risks** — each service carries a little more code (the kit keeps it to a table, a cache and a server);
parameters are JSON of Go structs, so field renames need a migration of stored sets.

## Validation
- Propose → approve by another staff member → active, with the next decision recording the new version, in a test
  and through ops-bff.
- A proposal approved by its own proposer for a four-eyes set is refused.

## As built
Seven owners: trip, dispatch, pricing, driver-supply, payments, maps and identity (location has no database; its
values stay code). Where each decision records its version:

| Service | Column | Decision |
|---|---|---|
| pricing | `quotes.params_version` | the quote's fare rules, surge and fees; replayed at final fare |
| dispatch | `offers.params_version` | candidate search, scoring and countdowns |
| trip | `trips.params_version` | written at the booking: free cancelling, free waiting and the no-show time of the whole trip (TRP-BR-13) |
| payments | `charges.params_version`, `driver_debt_status.params_version` | the hold, the retry schedule, the debt limits |
| driver-supply | `online_sessions.params_version`, `driver_actions.params_version` | eligibility and liveness, the appeal window |
| identity | — (logs) | OTP limits and token lifetimes act on Valkey keys and tokens, not on rows; validation keeps revocation sound across changes (identity TSD §12) |
| maps | — | routing options; maps answers are not stored |
