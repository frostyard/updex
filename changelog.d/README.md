# Changelog fragments

`updex` has one advisory release-note stream: `stable`. A fragment records a
shipped behavior change, interface change or upgrade requirement for the
people who install and run `updex`. It does not replace `svu`, `make bump`, the
rolling `dev` release, packaging, provenance or APT publication.

## Grammar

One UTF-8 Markdown file per affected stream per pull request, directly in this
directory. Name it `<topic>-<8-hex>.md`: a lowercase topic of letters and
digits joined by hyphens, then a stable random 8-hex suffix chosen when the
work starts. Keep the filename through rebases. The suffix separates
same-topic pull requests. A duplicate suffix in one stream fails validation.

```markdown
### Changed
- `features update` now reports a skipped source once, without a failure.
- **Run `updex features update` again after upgrading if a source was skipped.**
```

Use at least one of `### Added`, `### Changed`, `### Deprecated`,
`### Removed`, `### Fixed` or `### Security`. Each group appears at most once
and has at least one single-line `- ` bullet. Other headings, empty bullets,
continuation lines and the placeholder tokens `TODO`, `TBD`, `FIXME` and
`XXX` are rejected. Blank lines are allowed. A required upgrade action is its
own bold imperative sentence ending with a period.

Write for the person who uses `updex`, without internal terms, as in "`updex components --quiet` (`-q`) prints only the component names, one per line, for use in shell scripts."

Fragment paths and content are public. Keep agent names and handles out of
both; use a role or a model id when attribution is needed. The owner and the
cross-reviewer check wording, accuracy, upgrade actions and public
attribution.

## Presence and exemptions

An in-scope change needs a fragment. For a change without user-visible impact,
only a repository owner or designated maintainer may apply `no-changelog`;
record one sentence of rationale in the pull request. The same rule covers
Dependabot and other automation. No author or bot is exempt by identity. A
user-visible bot change that cannot carry a fragment moves to a reviewed
replacement pull request.

The manifest in `.github/changelog.json` names the `stable` stream and the
paths whose changes need a note. Local runs without pull-request metadata
leave an otherwise missing fragment unclassified; a merge-queue run validates
the combined tree and release invariants without assuming a pull-request label
list. The checker validates any supplied fragment even when `no-changelog` is
present.

## Check and render

The tool uses the Node version pinned by `mise.toml`, the standard library and
Git subprocesses only. Both modes are read-only unless an output path is
given.

```bash
# Advisory pull-request check; missing/exempt/out-of-scope findings exit 0.
node scripts/changelog.mjs check \
  --manifest .github/changelog.json \
  --base "$BASE" --head "$HEAD" \
  --event pull_request \
  --labels-json '["no-changelog"]' \
  --strict

# Release preview; never tags, pushes or publishes.
node scripts/changelog.mjs render \
  --manifest .github/changelog.json \
  --stream stable \
  --base v2.4.1 --end HEAD \
  --version 2.5.0 --date 2026-12-01 \
  --output /tmp/updex-release-notes.md \
  --manifest-output /tmp/updex-release-notes.json
```

`check` counts missing, invalid, exempt, out-of-scope and unclassified changes
and prints file/line diagnostics. Its exit meanings are: 0 for a completed
advisory run, 1 for `--strict` with an invalid fragment, and 2 for
a usage or tool error; missing, exempt and out-of-scope findings never fail a
strict run. The hosted workflow runs `--advisory`, so a bad fragment is reported
but does not turn the job red; `make changelog-check` is the strict local
check. `render` validates the supplied fragments,
orders consumed paths by first inclusion on the first-parent main history and
then by path, and writes deterministic Markdown plus the consumed-path
manifest. An empty range renders an empty file; the release job then keeps the
generated notes. The caller, not this tool, creates tags, publishes releases or
removes fragments.

`make test-changelog` is the strict local fixture gate. `make changelog-check`
runs the strict local checker against `BASE`. `make ci` runs the checker in
advisory mode and also runs the strict fixture suite as an explicitly reported
non-blocking step, so neither a policy finding nor a fixture failure changes an
existing required result. `.github/workflows/changelog.yml` runs the read-only
advisory job on pull requests and merge groups; it is not a required status and
runs `scripts/test-changelog-ci.sh`, which prints a fixture failure, writes it
to the step summary and annotates it while keeping the job successful. Its
job-level guard
runs `opened`, `synchronize` and `reopened` normally, runs `labeled` and
`unlabeled` only for the exact `no-changelog` label, and validates a merge
group from its combined base and head. An unrelated label such as
`ready-for-human` settles as a skipped job with no runner, and the concurrency
group includes the event action so that label-only run cannot cancel a
meaningful check. If a runner-free skipped run still races label triage,
report it before changing rules or adding a required status.

## Release selection

`.github/workflows/release.yml` asks `scripts/release-notes.sh` for the notes
argument only on a stable `vX.Y.Z` tag with a previous reachable stable tag.
A populated, valid render emits the bare `--release-notes=<file>` token and the
workflow inserts one separating space only then; an empty or invalid
preview, an unavailable output directory or a missing tool leaves the
GoReleaser `release --clean` arguments unchanged, so the generated notes
remain the fallback and no partial argument is emitted. The selector takes the
previous exact `vMAJOR.MINOR.PATCH` tag reachable from the target's parent,
skipping prereleases and unrelated newer tags. The dated heading uses the
target annotated tag's date, or the target commit's committer date when the
tag is lightweight, normalized to UTC; rerunning the same target therefore
renders the same Markdown. The script never creates a tag, pushes, publishes
or reads credentials.
