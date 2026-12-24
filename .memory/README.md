# .memory/ — corrections inbox

The single sanctioned inbox for durable learned corrections (pattern from
[frostyard/core ADR-0018](https://github.com/frostyard/core/blob/main/docs/adr/0018-org-wide-agent-instruction-and-knowledge-surfaces.md);
adopted here by
[ADR-0012](../docs/adr/0012-acmm-conformance-via-canonical-aliases.md)).

Contract:

- Each correction is 1 file in `.memory/corrections/`, in the form that
  [frostyard/core ADR-0081](https://github.com/frostyard/core/blob/main/docs/adr/0081-store-each-correction-in-a-file-of-its-own.md)
  sets. 2 pull requests that each add a record add 2 different files, so they
  do not conflict.
- **Name:** `<date>-<slug>.json`; the date part equals the record's `date`,
  and the slug has at most 60 characters. A record from a pull request uses
  the slug `pr-<N>-<words>`, for example `2026-11-13-pr-412-cache-key.json`.
  A record with no pull request uses 2 to 5 words and 4 random hexadecimal
  characters, for example `2026-11-13-agent-scope-rule-3f9a.json`. The slug
  prefix `legacy-` is reserved: the `<date>-legacy-<NNNN>.json` files hold
  line `NNNN` of the old `.memory/corrections.jsonl`, which is retired here.
- **Content:** 1 JSON object with exactly 5 string fields, in this order, and
  in the canonical form `JSON.stringify(record, null, 2) + "\n"`:

  ```json
  {
    "date": "YYYY-MM-DD",
    "scope": "…",
    "correction": "…",
    "evidence": "…",
    "promoted_to": ""
  }
  ```

  `date` is a real date; `scope`, `correction` and `evidence` are not empty.
- **Permanent:** a record file is never removed or renamed. Its text never
  changes, except that an empty `promoted_to` is filled once.
- frostyard/core's `scripts/new-correction.mjs` writes a record file in the
  canonical form; a file written by hand is fine when it passes.
- **Checked locally:** this repository holds a byte-identical copy of core's
  validator at `scripts/check-corrections.mjs` (change it in core, then copy
  it). `make corrections-check` runs `node scripts/check-corrections.mjs` —
  the form of every record, with no comparison — and `make ci` runs it, then
  `make corrections-base`, which with a `BASE` commit runs the validator's
  append-only comparison (`node scripts/check-corrections.mjs --base <ref>`)
  against that base. A record that is removed, renamed or changed then fails
  the gate; only an empty `promoted_to` may be filled in once. A `BASE` that
  does not resolve to a commit fails, and a `BASE` that predates this gate
  skips the comparison with a notice; an empty `BASE` runs no comparison and
  says nothing.
- `promoted_to` names the `AGENTS.md` rule when the pull request that adds the
  record also adds that rule. Otherwise it starts empty; when a correction
  graduates into
  [AGENTS.md](../AGENTS.md), a doc under [docs/](../docs/README.md), or a
  skill, set it to that path. Promotion is the only sanctioned duplication —
  the `frostyard-repo-docs` maintenance pass drains this inbox.
- A blocking review fix adds a guard in the same PR: a test that fails
  without the fix (preferred), or an `AGENTS.md` rule when no test can catch
  it. The test is the record. A fix that only corrects wording in a document
  needs no guard
  ([frostyard/core ADR-0099](https://github.com/frostyard/core/blob/main/docs/adr/0099-accept-corrected-wording-without-a-guard.md)). Write a correction record only for a lesson worth keeping
  that a test cannot catch; if a blocker warrants one, add it in the fixing PR
  and name the PR and review in `evidence`
  ([frostyard/core ADR-0098](https://github.com/frostyard/core/blob/main/docs/adr/0098-let-tests-serve-as-correction-records.md)).
- Session continuity (what a later session needs to resume unfinished work)
  goes in [.claude/session-summary.md](../.claude/session-summary.md), not
  here.
- Never record credentials or non-public vulnerability details.
