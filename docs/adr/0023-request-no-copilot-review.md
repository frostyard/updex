# 0023 — Request no Copilot review

- **Status:** Accepted
- **Date:** 2026-12-17

## Context

The workflow `.github/workflows/claude-code-review.yml` (named `Automated
Copilot Code Review`) asked Copilot to review each non-draft pull request from
a branch of this repository.
[ADR-0012](0012-acmm-conformance-via-canonical-aliases.md) lists it with the
files that keep their paths, because the Hive ACMM evaluation looks for fixed
paths.

- The maintainer does not use Copilot code review.
- The check of the review, `copilot-pull-request-reviewer`, can still be
  running when a pull request becomes ready for a person. The PR triage
  workflow then removes the label `ready-for-human`, because CI is not green
  at the label
  ([core ADR-0077](https://github.com/frostyard/core/blob/main/docs/adr/0077-bind-ready-for-human-to-the-head-commit.md)).
  This occurred on
  [updex#581](https://github.com/frostyard/updex/pull/581).

## Decision

updex requests no Copilot review. `.github/workflows/claude-code-review.yml`
is deleted, and no other workflow requests one.
`TestNoWorkflowRequestsACopilotReview` in
`updex/copilot_review_contract_test.go` guards this in part: it fails when the
text of a workflow file, comments included, contains the literal name
`copilot-pull-request-reviewer` or `@copilot` in any letter case. It does not
find an indirect request, such as a login built from parts or a request made by
a called script or action; a review of a workflow change must look for those.

This amends ADR-0012 in 1 point: the `claude-code-review` workflow no longer
keeps its path. All other parts of ADR-0012 stay in force, including its alias
table and the paths of the `nightly-compliance` and `ai-fix-requested`
workflows.

## Consequences

- No Copilot check starts from this repository's workflows, so none can be
  open when a pull request gets `ready-for-human`.
- updex loses `.github/workflows/claude-code-review.yml` as ACMM evidence. An
  evaluation that looks for that path no longer finds it, and can report the
  criterion as not met or open its issue again. That result is accepted: do
  not add a workflow only to satisfy the path.
- A pull request gets no automatic advisory review from a workflow of this
  repository. The [PR review rubric](../specs/pr-review-rubric.md), the
  required checks and the maintainer's decision do not change.
- The workflow was the only one that used a `pull-requests: write` token to
  request a review; that use of the token is gone.
- A Copilot review that a person requests, or that a GitHub setting starts, is
  outside this decision: the repository's files do not control it.
- The `ai-fix-requested` workflow, which assigns an issue to Copilot, does not
  change.

## Alternatives considered

- **Keep the workflow and ignore its check in PR triage:** the triage rule is
  org-wide (core ADR-0077), and the review would still run for nobody.
- **Keep the file but disable its job, or make it do nothing:** it keeps the
  ACMM path, but it is evidence of a review that does not occur. ADR-0012
  permits new artifacts only when they do real work.
- **Request a review from a different tool in the same file:** that is a new
  decision about a new reviewer, and nothing asks for it now.

## References

- Amends: [ADR-0012](0012-acmm-conformance-via-canonical-aliases.md) (the rule
  "Higher-level criteria already satisfied by real, fleet-conventional files
  stay put": the `claude-code-review` workflow only)
- Shapes: [design/quality-loop.md](../design/quality-loop.md) (the Review
  station)
- Related: [core ADR-0077](https://github.com/frostyard/core/blob/main/docs/adr/0077-bind-ready-for-human-to-the-head-commit.md)
  (see [org-adrs.md](../org-adrs.md))
