# ADR-0019: CI/CD and supply chain

| | |
|---|---|
| Status | **Accepted** for CI (workflows built in hardening round 1, run on GitHub since 2026-12-05); CD **Proposed** until the AWS deployment phase |
| Date | 2026-12-05; revised 2026-12-19 (the 14-day minimum release age is removed) |
| Deciders | Principal Architect |
| Related | ADR-0016 (repositories, CI builds only affected services), ADR-0015, threat model TM-50..53, test strategy |

## Context and problem statement
Nothing checks a change before it lands: tests, vet, contract compatibility and vulnerability scans run only when
someone remembers. The repository is private on GitHub; Actions minutes beyond the free quota are paid, and the
end-to-end test needs Valhalla's 620 MB of tiles. CD has nowhere to deploy until the AWS phase.

## Decision drivers
1. Every change is checked the same way, locally and in CI (`make ci` runs what CI runs).
2. Dependencies stay current, so security fixes land as soon as they are released; updated by bot with review.
3. Spend stays inside the free quota while the repository is private; the expensive jobs run only when needed.
4. CD is designed now, so images and manifests built today are what AWS will run.

## Decision
**CI (GitHub Actions, built now)**
| Workflow | When | Jobs |
|---|---|---|
| `ci.yaml` | pull requests and pushes to `main` | `check`: gofmt, vet, golangci-lint, `buf lint`, `buf breaking` against `main`, generated code up to date; `test`: unit tests with race; `vuln`: `govulncheck`; `secrets`: gitleaks |
| `integration.yaml` | pull requests touching Go or migrations, pushes to `main` | Postgres (PostGIS), Kafka and Valkey as service containers; `make test-integration` |
| `e2e.yaml` | nightly and on demand | Builds or restores the Valhalla tiles (cached by extract date), starts the stack, `make e2e` |
| `images.yaml` | pushes to `main`, tags | Builds distroless, non-root arm64 images for changed services with an SBOM; push is off until a registry exists |

Renovate (`renovate.json`) groups updates weekly, with no minimum release age; Go module checksums come from the
default proxy and sum database. Actions are pinned by commit SHA, base images by digest, and the tools by
version in the Makefile (`make tools ci-tools`). Only GitHub's own actions are used (checkout, setup-go, cache);
linters, scanners and image builds run as pinned binaries, so no third-party action runs with the repository token.
Every workflow has `permissions: contents: read`.

**As built.** `.github/workflows/{ci,integration,e2e,images}.yaml`; `make ci` = `check` (gofmt, vet, golangci-lint
with `.golangci.yml`, `buf lint`, `buf breaking` against `origin/main`, `make generated`) + `test` + `vuln` +
`secrets` (gitleaks with `.gitleaks.toml`, which allows only the local-only keys in `deploy/local/.env.example` and
test fixtures). Images: `deploy/docker/service.Dockerfile`, one static binary on `distroless/static:nonroot`,
cross-compiled for arm64. The Go version is pinned by the `go` line in `go.mod` (no separate `toolchain` line):
`actions/setup-go` reads only that line, so CI, local builds and Renovate see one version, and `GOTOOLCHAIN=local`
in CI refuses to download another. It moves to the newest patch as soon as `govulncheck` reports a
standard-library fix (1.26.3 → 1.26.11 in round 1: 23 reachable stdlib vulnerabilities; 1.26.12 on 2026-12-19: five). The first run on
GitHub caught a `toolchain` line that setup-go ignored: CI ran 1.26.0 until the `go` line itself said 1.26.11.

**Revision (2026-12-19): no minimum release age.** Until now a release had to be 14 days old before we adopted it.
The rule had no exception for security fixes, so it kept `ci` red on five standard-library vulnerabilities that
go1.26.12 had already fixed. The owner removed it: any released version may be adopted. What still guards an update is
the sum database (the same bytes for everyone), pins by version, SHA or digest, `govulncheck`, the full test suite and
review of each update PR.

**Cost.** Since 2026-12-18 this repository is public, so standard runners are free and the quota below applies only to
`go-android`. The rest of this paragraph is as first decided, for a private repository. With path filters and the e2e job nightly, a normal week stays inside the private free quota. If it does
not, the options are making the repository public (free minutes, but the code and docs become public) or a
self-hosted runner; that choice is the owner's.

Measured on the first green runs (2026-12-05, Linux runners, each job billed in whole minutes, cold caches):
`ci` about 20 minutes (check 7, unit tests 6, govulncheck 4, gitleaks 3), `integration` 8, `images` about 2–3
per changed service (34 for all 14 on the first push). A change touching every service costs about 62 minutes; a
typical change about 30; a docs-only change nothing (`ci` ignores `docs/**` and `*.md`). Against the 2,000 free
minutes a month of a private repository, that is roughly 50 typical changes, less the nightly e2e, which has not
run on GitHub yet: its first run sets that number. Warm caches should shorten `check`, whose first run spent most
of its time compiling the pinned tools.

**CD (designed now, built with AWS)**
- Images pushed to ECR by `images.yaml` through GitHub OIDC (no access keys, TM-52), signed with cosign; admission
  verifies signatures (TM-51).
- Kubernetes manifests (Kustomize) per service in this repository; ArgoCD syncs `main` to staging and a promoted
  tag to production; the mesh policies from ADR-0017 are part of the manifests.
- Database migrations run as a pre-sync job per service (`<svc> migrate`), forward-only.

## Consequences
**Positive** — the same checks locally and in CI; fixes are adopted on release day; images are ready for AWS.
**Negative / risks** — a compromised release can reach us before anyone has noticed it (the minimum age used to
guard against that); the e2e test is nightly, so a change can break it for up to a day; branch protection needs a
paid plan on private repositories (rulesets on Free apply only to public ones).

## Validation
- `make ci` passes locally on a clean checkout; the workflows pass on the first push.
- Monthly Actions minutes stay below the quota; review if two months exceed 80%.
