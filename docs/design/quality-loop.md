# Quality loop

Living document. Rationale:
[ADR-0012](../adr/0012-acmm-conformance-via-canonical-aliases.md),
[ADR-0023](../adr/0023-request-no-copilot-review.md).
Contracts: [specs/pr-review-rubric.md](../specs/pr-review-rubric.md),
[specs/pr-acceptance-metric.md](../specs/pr-acceptance-metric.md).
`docs/quality.md` is a conformance alias for this file (ADR-0012); this page
is also the quality dashboard (formerly `docs/AI-QUALITY-ASSURANCE.md`).

[![Tests](https://github.com/frostyard/updex/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/frostyard/updex/actions/workflows/ci.yml?query=branch%3Amain)
[![codecov](https://codecov.io/gh/frostyard/updex/graph/badge.svg?branch=main)](https://codecov.io/gh/frostyard/updex) (best-effort, pending onboarding on codecov.io — the enforced coverage gate is the in-repo floor and ratchet below)

## Overview

How change quality is proposed, gated, observed, and learned from in this
repo. Changes produced with AI assistance follow the same loop as every
other contribution: they are never merged solely on the basis of generated
output, and the [AI security policy](../security/SECURITY-AI.md) bounds the
access, data handling, human oversight, and tool safety of that assistance.
One loop, five stations:

```
PR template ──► review rubric ──► CI gates ──► corrections ──► promotion
(checklist)     (spec)            (ci.yml,     (.memory/)      (AGENTS.md,
     ▲                             docs-gate)                    docs, skills)
     └────────────── acceptance metric (spec) observes the stream ─────────┘
```

## Design

- **Declare** — [.github/pull_request_template.md](../../.github/pull_request_template.md)
  makes every PR walk the build-gate, risk-tier
  ([docs/risk-tiers.md](../risk-tiers.md)), and docs-housekeeping
  checklists; `.github/workflows/pr-title.yml` enforces a Conventional
  Commits title.
- **Review** — the [PR review rubric](../specs/pr-review-rubric.md) is the
  contract a review applies; the
  [review runbook](../../.github/prompts/review.prompt.md) is its
  task-shaped form for agents. No workflow requests a Copilot review
  ([ADR-0023](../adr/0023-request-no-copilot-review.md));
  `updex/copilot_review_contract_test.go` guards this in part: it fails when
  the text of a workflow file, comments included, contains the literal name
  `copilot-pull-request-reviewer` or `@copilot` in any letter case. It does
  not find an indirect request, such as a login built from parts or a request
  made by a called script or action, so look for those when you review a
  workflow change.
  Only the PR triage caller runs on `pull_request_target`
  ([frostyard/core pull_request_target policy](https://github.com/frostyard/core/blob/main/docs/design/pull-request-target-policy.md));
  `updex/pull_request_target_contract_test.go` fails for any other
  workflow. Maintainers audit review findings and CI history
  before merge and remain accountable for the decision.
- **Gate** — [.github/workflows/ci.yml](../../.github/workflows/ci.yml)
  runs on every PR, every push to `main`, and every `merge_group` event so the
  required checks also report on merge-queue branches
  ([frostyard/core ADR-0042](https://github.com/frostyard/core/blob/main/docs/adr/0042-adopt-a-merge-queue-on-the-default-branch.md));
  each job is capped at 15 minutes (`timeout-minutes: 15`; the *Verify* job
  gets 30, `timeout-minutes: 30`, because it runs the whole `make ci` gate)
  so a hung step fails the gate within minutes instead of pending for
  GitHub's 360-minute default:
  - *Lint* (pinned golangci-lint — the release
    [`mise.toml`](../../mise.toml) pins, installed from
    [`mise.lock`](../../mise.lock) by `jdx/mise-action` in the Lint job,
    and asserted by `make ci` via `make lint-version-check`, configured by
    `.golangci.yml`), *Security Scan* (pinned
    `govulncheck`), *Unit Tests* with coverage — the job (and `make ci`)
    enforces `max(80.0, baseline - 0.5)` total statement coverage over the
    non-E2E packages via
    [scripts/check-coverage.sh](../../scripts/check-coverage.sh), using the
    committed [`.coverage-baseline`](../../.coverage-baseline) and a default
    0.5-percentage-point tolerance (`make coverage-check`, self-tested first
    by `make test-coverage-check` against fixture profiles); a regression
    below the effective floor fails the gate —
    *E2E Tests* ([tests/e2e/README.md](../../tests/e2e/README.md)), *Race
    Detection*, *Verify* (runs `make ci` itself, baseline row B12), and *Build*
    for linux amd64/arm64 — `make ci` reproduces that credential-free subset
    locally, starting with `make verify` (static checks plus the non-E2E
    tests, which then run again with coverage), including the E2E suite as its
    own non-coverage step, in the same fail-fast order.
  - *Docs integrity* (`docs-gate`): `node scripts/check-docs.mjs` checks
    docs-index coverage, relative-link integrity, and symlink resolution
    against [.coverage-thresholds.json](../../.coverage-thresholds.json) —
    all 1.0, `never_relax: true` (the loop may tighten, never loosen).
  - *Corrections*: `make corrections-check` runs
    [scripts/check-corrections.mjs](../../scripts/check-corrections.mjs) —
    this repository's unchanged copy of core's validator — to check the form
    of every record in [.memory/corrections/](../../.memory/README.md), then
    `make corrections-base` compares the records with the pull request's base
    commit: no record is removed, renamed or changed, except that an empty
    `promoted_to` may be filled once
    ([frostyard/core ADR-0081](https://github.com/frostyard/core/blob/main/docs/adr/0081-store-each-correction-in-a-file-of-its-own.md)).
    The *Verify* job gives the `make ci` step `BASE` and checks out the full
    history (`fetch-depth: 0`) so the comparison can read the base tree; a
    push or merge-group run has no base commit, so `BASE` is empty and the
    comparison is skipped. A `BASE` that does not resolve to a commit fails
    the gate instead of passing it.
  - *Release config* runs the same SHA-pinned GoReleaser Pro v2 action as the
    release and snapshot workflows with `args: check`, read-only contents
    permission, and no persisted checkout credentials. Same-repository non-Dependabot PR,
    push, and merge-queue runs fail if the Pro key is unavailable or the
    configuration is invalid. Fork and Dependabot PRs cannot receive repository secrets and
    therefore report explicitly that validation did not occur; a trusted
    merge-queue run must validate before merge.
  - Codecov is best-effort, not a gate today: the Unit Tests job uploads
    `coverage.out` with `continue-on-error: true` /
    `fail_ci_if_error: false`, and the upload currently fails because the
    repository is not onboarded on codecov.io, so no `codecov/*` status is
    attached to pull requests. `codecov.yml` records the *intended* statuses
    — project coverage no more than 1% below the base commit, patch coverage
    at least 70% of changed lines — which take effect only once the
    repository is onboarded; until then the in-repo absolute floor and
    baseline ratchet above are the only enforced coverage signal.
  - `Nightly compliance` (`.github/workflows/nightly-compliance.yml`, 03:27
    UTC and on dispatch) re-verifies downloaded module content, requires a
    clean `go mod tidy`, queries the current Go vulnerability database with
    a pinned scanner, runs the whole suite uncached under the race detector,
    runs `go vet`, and cross-builds the supported Linux architectures. It
    has read-only permissions, persists no credentials, and never modifies
    repository state; a failure is a signal for maintainer investigation.
- **Learn** — a test that catches the mistake is its record. Only a lesson
  worth keeping that no test can catch goes to
  [.memory/corrections/](../../.memory/README.md) (1 file for each record,
  five-field schema, never removed or renamed;
  [core ADR-0098](https://github.com/frostyard/core/blob/main/docs/adr/0098-let-tests-serve-as-correction-records.md)).
  Records are promoted into `AGENTS.md`, docs, or skills; promotion is the only
  sanctioned duplication. Session continuity lives in
  [.claude/session-summary.md](../../.claude/session-summary.md).
- **Enforce mechanically** — [.claude/settings.json](../../.claude/settings.json)
  denies the forbidden acts at the tool layer: merging PRs (`gh pr merge`),
  approving own work (`gh pr review --approve`), publishing releases
  (`gh release`), and pushing to `main`;
  [.github/policies/ai-governance.json](../../.github/policies/ai-governance.json)
  states the same controls as machine-readable policy
  ([frostyard/core ADR-0019](https://github.com/frostyard/core/blob/main/docs/adr/0019-governance-as-code-and-risk-tiers.md)).
- **Observe** — the [PR acceptance metric](../specs/pr-acceptance-metric.md)
  summarizes the stream; it informs, never gates. The
  [public metrics index](../metrics/README.md) maps every live signal
  (CI, nightly, Codecov, PR stream, AI-fix runs, releases) to its public
  source. `.github/auto-qa-tuning.json` turns a sustained regression of the
  metric into tighter guidance or a targeted local check, never a relaxed
  gate.

## Automation surfaces

- **AI fix requests** — adding the `ai-fix-requested` label to an open
  issue runs [`ai-fix-requested.yml`](../../.github/workflows/ai-fix-requested.yml),
  which assigns the issue to GitHub Copilot on the default branch; a
  maintainer can retry with the workflow's `issue_number` input. The
  workflow needs the fleet-wide canonical repository secret
  `COPILOT_ASSIGNMENT_TOKEN` per frostyard/core ADR-0020 (a Copilot-licensed
  maintainer's user token scoped to this repository: read metadata,
  read/write Actions, Contents, Issues, Pull requests). It never checks out
  issue-authored content and grants no permissions to its `GITHUB_TOKEN`;
  failed assignments stay visibly labeled and can be retried.
- **Auto-labeling** — the `label` job in `.github/workflows/risk-paths.yml`
  applies documentation, Go, GitHub Actions, and dependency labels per
  `.github/labeler.yml` without removing labels applied by people.

## Human oversight

AI assistance is disclosed when the contribution process requires it.
Maintainers remain responsible for reviewing behavior, security
implications, test evidence, and documentation, and may request revisions or
reject a change regardless of automated results. Suspected defects or
security concerns go through the repository's standard issue or private
security-reporting channels ([AGENTS.md — Security](../../AGENTS.md#security)),
never public logs when they contain sensitive information.

## Operational notes

Re-run every gate locally before pushing:

```
make fmt && make ci
node scripts/check-docs.mjs
go test -v ./cmd/updex ./tests/e2e/...   # for CLI / e2e changes
```

Failure modes: a broken alias or missing index line fails docs-gate (fix the
canonical target or the index, never the alias); a lint finding after
pinning `.golangci.yml` means the gate was already red — fix the finding,
never loosen the config; a coverage failure means the change crossed either
the absolute 80.0% minimum or the baseline tolerance bound — add tests, never
lower `COVERAGE_MIN` or widen `COVERAGE_TOLERANCE`. When a PR legitimately
raises coverage, regenerate `coverage.out` with the non-E2E atomic test
command used by `make ci`, read `go tool cover -func=coverage.out`, and bump
`.coverage-baseline` to that observed total in the same PR.

## References

- Rationale: [ADR-0012](../adr/0012-acmm-conformance-via-canonical-aliases.md),
  [ADR-0023](../adr/0023-request-no-copilot-review.md),
  [ADR-0024](../adr/0024-give-contributors-their-own-guide.md) (the contributor
  guide)
- Contracts: [specs/pr-review-rubric.md](../specs/pr-review-rubric.md),
  [specs/pr-acceptance-metric.md](../specs/pr-acceptance-metric.md)
- Signals: [public metrics index](../metrics/README.md)
- Policy: [risk tiers](../risk-tiers.md),
  [AI security policy](../security/SECURITY-AI.md),
  [`.github/policies/ai-governance.json`](../../.github/policies/ai-governance.json)
