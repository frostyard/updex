# 0024 — Give contributors their own guide

- **Status:** Accepted
- **Date:** 2026-12-24
- **Amends:** [ADR-0012](0012-acmm-conformance-via-canonical-aliases.md)

## Context

ADR-0012 makes `CONTRIBUTING.md` a symlink to `AGENTS.md`. A person who wants
to contribute lands in instructions written for AI tools.
[core ADR-0097](https://github.com/frostyard/core/blob/main/docs/adr/0097-give-contributors-their-own-guide.md)
lets a repository give contributors a guide of their own.

## Decision

[`CONTRIBUTING.md`](../../CONTRIBUTING.md) is a regular file written for
contributors. It is no longer an alias, and it is canonical content for
contributors: for the contributing-guide criterion, ADR-0012's rule that
canonical content never lives at the ACMM path no longer applies. In ADR-0012,
the `CONTRIBUTING.md` row,
the stub contingency for that criterion, and the statement that the old section
anchors resolve through the alias no longer apply. The rest of ADR-0012 stands.

The security and testing rules stay in [`AGENTS.md`](../../AGENTS.md#security).
Where ADR-0005, ADR-0009 and ADR-0013 name a section of `CONTRIBUTING.md`, read
the same section of `AGENTS.md`. Their links now point there, as link-only
maintenance under
[core ADR-0033](https://github.com/frostyard/core/blob/main/docs/adr/0033-link-maintenance-in-immutable-adrs.md); their text is
unchanged.

## Consequences

- The guide is maintained separately from `AGENTS.md` and must be kept current.
- The repository baseline test fails unless `CONTRIBUTING.md` is tracked as a
  regular file.
- A skill that still describes the alias does not override this decision.

## Alternatives considered

- **Keep the alias:** contributors still land in the agent instructions.
- **Give the guide Security and Testing sections so the old links resolve:**
  it would copy rules from `AGENTS.md`, and the copies would drift.

## References

- Shapes: [design/quality-loop.md](../design/quality-loop.md)
- Builds on: [ADR-0012](0012-acmm-conformance-via-canonical-aliases.md),
  [core ADR-0097](https://github.com/frostyard/core/blob/main/docs/adr/0097-give-contributors-their-own-guide.md)
