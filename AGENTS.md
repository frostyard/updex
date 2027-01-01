# frostyard/updex

updex is a Go SDK and CLI for managing systemd-sysext images, replicating
`systemd-sysupdate` functionality for `url-file` transfers. Library users are
Go developers building automation or system-management tools; CLI users are
administrators of systemd-based Linux systems (Debian Trixie in particular)
that do not ship `systemd-sysupdate`. Start at [docs/README.md](docs/README.md);
read [docs/design/overview.md](docs/design/overview.md) and the specs under
`docs/specs/` for codebase context before performing tasks.

This file (`AGENTS.md`) is the CANONICAL agent instructions — `CLAUDE.md`,
`GEMINI.md`, `.cursorrules`, and `.github/copilot-instructions.md` are
symlinks to it, and `.claude/skills` symlinks to `.agents/skills/`
([ADR-0012](docs/adr/0012-acmm-conformance-via-canonical-aliases.md); pattern
from
[frostyard/core ADR-0002](https://github.com/frostyard/core/blob/main/docs/adr/0002-agent-portable-instruction-surface.md)
and
[ADR-0029](https://github.com/frostyard/core/blob/main/docs/adr/0029-acmm-conformance-via-canonical-aliases.md)).
Edit only the canonical paths; keep content tool-agnostic.
[CONTRIBUTING.md](CONTRIBUTING.md) stays a regular file here, whatever an older
synced skill says
([ADR-0024](docs/adr/0024-give-contributors-their-own-guide.md)).

## Skills (follow these for common tasks)

Step-by-step procedures live in [.agents/skills/](.agents/skills/); follow
them rather than improvising, whichever agent you are. The three skills
below cover common tasks. Every skill folder under `.agents/skills/` with
a `.synced-from-core` marker (including the three below) is synced from
frostyard/core — edit those skills in core, never locally, per
[core ADR-0026](https://github.com/frostyard/core/blob/main/docs/adr/0026-distribute-core-skills-via-sync-prs.md);
repo-specific guidance belongs in this file or `docs/`:

- **Structuring, building, testing, or releasing this repo the frostyard Go
  way** → [.agents/skills/frostyard-go-repo/SKILL.md](.agents/skills/frostyard-go-repo/SKILL.md)
- **Maintaining the `docs/` tree (four-category shape, index, migrations)**
  → [.agents/skills/frostyard-repo-docs/SKILL.md](.agents/skills/frostyard-repo-docs/SKILL.md)
- **Hive ACMM conformance (open `acmm` issues, fleet prerequisites)** →
  [.agents/skills/frostyard-acmm-conformance/SKILL.md](.agents/skills/frostyard-acmm-conformance/SKILL.md)
  — canonical aliases per ADR-0012, never duplicated content

## Getting started

### Prerequisites

- **Go 1.27.5** (`go.mod`'s `go 1.27.5` line is the only Go pin; CI's
  `actions/setup-go` and `mise` both read it, and `go.mod`
  has no `toolchain` line — baseline row B11, core ADR-0043)
- `make`
- Required for `make verify`, `make ci`, and `go test ./...`:
  [`erofs-utils`](https://git.kernel.org/pub/scm/linux/kernel/git/xiang/erofs-utils.git)
  >= 1.8.5 (`mkfs.erofs` and `dump.erofs`). The real compressed-image test
  fails with installation guidance when the tools are absent or too old:
  `apt-get install erofs-utils` (Debian/Ubuntu). Other unit tests use a fake
  `dump.erofs` runner.
- Optional: [`mise`](https://mise.jdx.dev/). Locally, `mise install` provisions
  Go from `go.mod` and the tools pinned in [`mise.toml`](mise.toml), verifying
  downloads against [`mise.lock`](mise.lock) (core ADR-0043). The other tools are
  [`golangci-lint`](https://golangci-lint.run/) for `make lint` — `make ci`
  requires the exact release `mise.toml` pins (`mise install` provisions it;
  `make lint-version-check` fails with that instruction when it is absent),
  [`svu`](https://github.com/caarlos0/svu) for release tagging — `mise.toml`
  pins `svu = "3.4.1"` and `mise.lock` verifies that release, so `mise install`
  provisions exactly 3.4.1 and `make svu-version-check` fails with that
  instruction when svu is missing or is not the pin (`make bump` runs it
  first) — Node 24 (pinned in `mise.toml`, the
  same major the `docs-gate` CI job uses) for the docs-integrity gate and
  the corrections gate

updex manages [systemd-sysext](https://www.freedesktop.org/software/systemd/man/latest/systemd-sysext.html)
images, so end-to-end use requires a systemd-based Linux system and root
privileges. Building and running the unit tests does not — the test suite uses
`t.TempDir()` and mock runners instead of touching the real system.

## Build & Development Commands

```bash
make fmt          # Format code (run after every change)
make build        # Build binary to build/updex
make test         # Run all tests
make units-check       # Build and verify the 5 systemd units without root
make test-units-check  # Self-test the systemd units checker with fixtures
make lint         # Run golangci-lint (.golangci.yml; fails if not installed)
make svu-version-check  # Fail unless svu is the mise.toml pin (make bump runs it first)
make bump-main-check   # Fail unless HEAD is main and equals origin/main (make bump runs it after svu-version-check and again before tagging)
make check        # fmt + lint + test (mutating: fmt rewrites files)
make verify       # Non-mutating, credential-free gate for read-only reviewers: tidy diff, vet, gofmt -l, exact-pin lint, non-E2E tests (run under umask 0077)
make ci           # Credential-free gate matching CI's fail-fast order: make verify first, then docs integrity, corrections, coverage, E2E, systemd units, race, cross-build and licence notices
make corrections-check     # Check the form of every record in .memory/corrections/ (no comparison)
make corrections-base BASE=<ref>  # Also compare the records with BASE: append-only, no record removed, renamed or changed
make test-cover   # Tests with HTML coverage report
make coverage-check        # Enforce the absolute floor and committed coverage ratchet
make test-coverage-check   # Self-test scripts/check-coverage.sh with fixture profiles
make tidy         # go mod tidy
make clean        # Remove build artifacts
node scripts/check-docs.mjs   # Docs-integrity gate (index, links, aliases)
make product-guide-check     # Self-test and check public guide facts locally
```

Run a single test: `go test -v -run TestName ./updex/`

Build workflow: make code changes → `make fmt` → `make build` → smoke-test
with `./build/updex --help`. Use `make check` for the quick development loop.
Run `make ci` before opening a pull request; a read-only reviewer — one that
must not rewrite files — runs `make verify` instead of `make check`. What each
runs, in order, is in
[overview — CI and Releases](docs/design/overview.md#ci-and-releases). `make ci`
requires `golangci-lint` (the exact `mise.toml` pin; bump it only there), Node.js,
Python 3 (licence collection) and `systemd-analyze` (install systemd).
`scripts/check-corrections.mjs` is a
byte-identical copy of frostyard/core's script: change it in core, then copy it,
never here. `make ci` enforces a total statement-coverage gate of
`max(80.0, baseline - 0.5)` (`make coverage-check`, `.coverage-baseline`). When
coverage rises, regenerate the non-E2E atomic profile and bump the baseline to
the observed `go tool cover -func=coverage.out` total in the same pull request.

End-to-end tests live in [tests/e2e/](tests/e2e/README.md) and CLI integration
tests in `cmd/updex/`. Run both with `go test -v ./cmd/updex ./tests/e2e/...`.

## Commits & Pull Requests

Commit messages **and pull request titles** use
[Conventional Commits](https://www.conventionalcommits.org/):
`type(scope): summary`, e.g. `test(cli): cover catalog mutation handlers`,
`fix(catalog): refuse symlinked definitions`, `docs(agents): …`. Allowed
types: `feat`, `fix`, `docs`, `refactor`, `test`, `chore`, `ci`, `build`,
`perf`, `style`, `revert` (optional `(scope)`) — the release tooling derives
version bumps from them. The
repository squash-merges and its squash title default is "commit or PR
title", so the PR title — or, for a single-commit PR, that commit's subject —
becomes the `main` commit that svu versions and the changelog groups by.
Dependabot titles its PRs `build(deps): …` (Go modules) and `ci(deps): …`
(GitHub Actions), never `feat`, so dependency bumps alone make `svu next`
propose a patch release, not a minor one; `.goreleaser.yaml` groups those
titles under "Dependency updates", and
`updex/dependabot_prefix_contract_test.go` pins both. Make
the first commit conventional too; do not carry an issue's `[quality] …` /
`[scanner] …` / `[sec-check] …` title into the commit or PR. `.github/workflows/pr-title.yml`
fails a PR whose title (or lone commit subject) is not conventional. See
[Pull requests](#pull-requests) below for the full process.

## Release Automation

The detail (every workflow, what each contract test pins, the packaged units
and `make bump`) is in
[docs/design/overview.md — CI and Releases](docs/design/overview.md#ci-and-releases).
Read it before you change a workflow, `.goreleaser.yaml`, a release script or
the `Makefile`; `updex/*_contract_test.go` pins most of it. Do not miss:

- `snapshot.yml` publishes the rolling `dev` nightly. Keep
  `cancel-in-progress: true`, keep the concurrency group's test the same as the
  snapshot job's `if`, and keep checkout pinned to
  `workflow_run.head_sha` (core ADR-0034, ADR-0096).
- `release.yml` runs only for tag pushes and requests APT publication with a
  `publish-deb` `repository_dispatch` to `frostyard/apt-publisher`: no ref
  guard and no `continue-on-error`. It publishes no APT packages itself and
  never dispatches to snosi (core ADR-0055, ADR-0056).
- Every workflow pins each external `uses:` to a full commit SHA with a
  `# <version>` comment (one label per SHA), declares top-level `permissions:`,
  and sets `persist-credentials: false` on checkout (core ADR-0021).
- A rename or move of a file listed in `.github/risk-paths.json` updates the
  list in the same pull request. Do not add another workflow that sets
  pull-request labels.
- The build collects licence notices per executable; never commit the
  generated `THIRD_PARTY_NOTICES.txt`. See the
  [packaging guide](docs/design/packaging-and-maintainers.md#licence-files).
- The unit text comes only from `updex.DaemonUnits()` and
  `updex.SuiteSwitchUnit()`, except the Varlink units in `packaging/`
  (ADR-0025). The only maintainer scripts are the deb's `postinst` and
  `prerm`, and the only unit the
  package turns on or tries to start is `updex-varlink.socket`;
  packaged units, completions and man page are mode 0644.

### Changelog fragments (advisory pilot)

A change in the declared scope needs a fragment in `changelog.d/`; no author or
bot is exempt by identity, fragment text carries no agent names or handles, and
only a repository owner or designated maintainer applies `no-changelog`. The
check is advisory, never a
required status. Grammar, commands and release selection:
[changelog.d/README.md](changelog.d/README.md).

## Releases and dependencies

Facts for hygiene work (`~/.pi/agent/skills/repo-hygiene/SKILL.md`); the
detail is in [Release Automation](#release-automation) above.

- Tag format: `vMAJOR.MINOR.PATCH` on the module `github.com/frostyard/updex/v2`
  (one series; find the latest with `gh release list`). `dev` is the rolling
  nightly tag that `snapshot.yml` recreates: never count it as a release.
- How a release starts: the tag push runs `.github/workflows/release.yml`
  (GoReleaser Pro). After the release it sends `publish-deb` to
  `frostyard/apt-publisher`, which publishes the `frostyard-updex` `.deb` files
  and then dispatches `build` to `frostyard/snosi`.
- Who tags: Brian, with `make bump`, from `main` with `HEAD` equal to
  `origin/main` (`make bump-main-check` enforces it, core ADR-0012). Agents
  never tag, push tags or release.
- Version rule: `svu next` (svu pinned in `mise.toml`, configured by
  `.svu.yml`) over the Conventional Commit subjects on `main`;
  `build(deps)`/`ci(deps)` bumps alone give a patch.
- Internal dependencies: `github.com/frostyard/clix` and
  `github.com/frostyard/std` in `go.mod`. CI calls `frostyard/apt-publisher`
  through `repository_dispatch` (no version pin).
- Who uses this repository: `frostyard/chairlift` imports
  `github.com/frostyard/updex/v2` in its `go.mod`; `frostyard/snosi` installs the
  `frostyard-updex` package from the frostyard APT repository into its base
  image.

## Architecture

updex is a Go SDK and CLI for managing systemd-sysext images. It replicates `systemd-sysupdate` functionality for `url-file` transfers.

**SDK-first design**: All logic lives in the `updex/` package as a public Go API. CLI commands in `cmd/` are thin Cobra wrappers that parse flags, call SDK functions, and format output. SDK code must never import CLI packages. The SDK can be imported by other Go applications for programmatic sysext management.

The package and file map, data flows and design rationale are in
[docs/design/overview.md](docs/design/overview.md#architecture); the Go API is
[docs/specs/sdk-api.md](docs/specs/sdk-api.md).

### Project structure

- `updex/` — public SDK (`Client`): feature, component, catalog and daemon operations
- `cmd/updex/` — Cobra handlers; entry point `cmd/updex-cli/main.go` → `cmd/updex/root.go`
- `config/` — `.transfer`/`.feature` parsing and component discovery
- `catalog/` — `*.catalog` repositories, listing cache, rendering
- `download/`, `manifest/`, `version/` — downloads and decompression; `SHA256SUMS` and GPG; patterns and version comparison
- `sysext/`, `systemd/` — `systemd-sysext` links and vacuum; timer and service units
- `imagecompat/` — minimum image version; no CLI imports, the image is untrusted input
- `internal/` — `dirmode` (every system directory updex creates as root uses
  `dirmode.MkdirAll`; the per-user catalog list cache does not), `fault` (error
  classes), `varlinkservice` (the extension Varlink interface),
  `varlinkpeer` (kernel peer identity and polkit), `systemimage` (snosi stager
  and rollback service), `retry`, `httpclient`, `testutil`
- `packaging/` — the Varlink units and the polkit policy
- `tests/e2e/`, `docs/`, `scripts/`

The layout in full:
[overview — Architecture](docs/design/overview.md#architecture).

### Tech stack and dependencies

Go 1.27.5, Cobra with [clix](https://github.com/frostyard/clix), INI
configuration. Prefer the standard library — only add a dependency when it is
genuinely necessary, and run `make tidy` afterwards. Compressed sysext images
need `dump.erofs` (erofs-utils >= 1.8.5) at run time. The dependency table:
[overview — Dependencies](docs/design/overview.md#dependencies).

### CLI commands

`features list|enable|disable|update|check|rollback`, `components`,
`daemon enable|disable|status`, `catalog list|search|add|remove`, and the
hidden commands `units` (release), `varlink-server` (extensions), and
`system-image-server` (snosi integration).
Behavior, flags, JSON and exit statuses are in the
[CLI reference](docs/specs/cli-reference.md).

### Adding a new operation

SDK first: a `Client` method in `updex/` that holds all the business logic,
takes `context.Context` then an options struct, returns a result struct and an
error, and has doc comments. Then a thin Cobra command in `cmd/updex/`
(`newClient()`, `clix.OutputJSON()` for JSON), registered in
`cmd/updex/root.go`; update the documentation and finish with
`make fmt && make build`. Example and the recipes for options, global flags,
compression formats and config parsing:
[overview — Adding a new operation](docs/design/overview.md#adding-a-new-operation).

### Feature install and retention (ADR-0016)

How it works:
[overview — Data Flow](docs/design/overview.md#data-flow) and
[sdk-api — Methods](docs/specs/sdk-api.md#methods). Read the part you touch.
Rules that a change must keep:

- **Link all or none.** A feature's transfers link together through
  `installTransfers` (`updex/install.go`): stage all, then link all, and vacuum
  only after the links succeeded.
- **One link path.** Every path that links a staged image goes through
  `installTransfers` (or reads the applicable rollback records itself, or it
  can undo a rollback). Every path that moves a link to a newer image gets the
  `UPDEX_MIN_IMAGE_VERSION` check there. `RollbackFeature` skips that check on
  purpose.
- **Activation (ADR-0017).** `config.GetTransfersForFeature` is only the
  association lookup and never decides what is downloaded, linked, removed or
  held. Every path that acts on a feature's transfers splits them with
  `splitFeatureTransfers`.
- **Operation lock.** Before you add or change a mutating operation, read
  `lockMutation` (`updex/lock.go`), its callers and
  [overview — Operation lock](docs/design/overview.md#operation-lock). A method
  that calls another mutating method must call its unexported, lock-free form
  (`CatalogAdd` → `enableFeature`, `CatalogRemove` → `disableFeature`).
- **Rollback holds.** Before you change a path that links, or that reads or
  writes a rollback record, read
  [overview — Rollback](docs/design/overview.md#rollback-adr-0016) and
  `updex/rollback.go`.
- **Vacuum.** Read [overview — Retention](docs/design/overview.md#retention-vacuum)
  before you change it. Never call the compatibility
  wrappers (`Vacuum`, `VacuumAt`, `PlanVacuumAfterInstallAt`) from SDK code:
  they know neither the link nor the merged state. Keep the empty-specifier `ProtectVersion=` guard in
  `planVacuum`, not in a caller.
- **Other suites (#512).** A guard recognizes every suite its removal can
  match. Vacuum uses loop backing files when merge metadata names an
  extension without identifying its image; this does not change the guard.
- **Refresh.** A new refresh call site goes through
  `refreshGate`/`refreshGateFor` (it checks the *running* image) and calls
  `runner.Refresh()`, never `systemd-sysext refresh` directly (ADR-0019).
  `DisableFeature{Now}` refuses before `Unmerge` when the check fails.
- **Compressed EROFS fails closed**: a `dump.erofs` problem never counts as
  `ErrUnsupportedImage` and never skips the check. The packages keep declaring
  `erofs-utils` >= 1.8.5.
- **Errors and the last-run record (ADR-0020,
  [spec](docs/specs/last-run-record.md)).** Mark a new error kind where it is
  made with `fault.Mark`: never by matching text, never on a wrapper that can
  hold another class. A path that writes or rewrites feature entries keeps the
  `last_ok` rule. The record never holds error text, and a failed write is only
  a warning.
- **Exit-0 skips.** A busy lock and unreachable sources (ADR-0018) exit 0 only
  for `features update` under systemd, and never with `--suite-switch`
  (ADR-0022).
- **Tests** of a `Client` inject a fake `ClientConfig.BootcRunner`, never the
  real `bootc`.

### Using the SDK programmatically

See [sdk-api — Library (SDK) Usage](docs/specs/sdk-api.md#library-sdk-usage).

### Component Discovery (`config/component.go`)

`sysupdate.<name>.d/` directories are systemd-sysupdate components; the default
read domain is the legacy `sysupdate.d/` plus every component. Detail:
[overview — Components](docs/design/overview.md#components-configcomponentgo).

- Feature operations resolve their read domain through
  `updex.Client.loadDomain(component)`, not by calling the `config` loaders
  (catalog, component-listing and host-wide activation reads are separate). A
  new component-scoped operation adds a field to its options struct, never
  package-level flag state.
- `LoadAllTransfers` drops non-sysext transfers; `LoadTransfers` and
  `LoadComponentTransfers` do not, so a caller that needs the filter applies it.
- How `-C`/`--definitions` combines with components:
  [overview — Components](docs/design/overview.md#components-configcomponentgo).

### Catalog Support (`catalog/`, `updex/catalog.go`, `cmd/updex/catalog.go`)

`updex catalog` adds sysexts from `<name>.catalog` repositories; there are no
built-in repos. Detail:
[overview — Catalogs](docs/design/overview.md#catalogs-catalog-updexcataloggo)
and [sdk-api](docs/specs/sdk-api.md#cataloglist--catalogadd--catalogremove).
The catalog is remote, untrusted input and these writes run as root:

- `%w`/`%a` specifiers stay **unexpanded** so the file survives Fedora release
  upgrades (expansion happens at load time in `config`). Which fields are
  rewritten and where the target points: `RenderTransferTo`
  (`catalog/catalog.go`) and `CatalogAdd` (`updex/catalog.go`).
- **Signature policy is local** (ADR-0014): only the owning repo's current
  `AllowUnsigned=yes` relaxes it, and a missing or unloadable catalog fails
  closed. Never add a fallback that retries unverified after a signature
  failure. `LoadRepoFrom` uses `os.Lstat`; never shrink `maxMarkerLen` below
  the header for a 255-byte repo name.
- **Ownership** (ADR-0003): never overwrite or remove a definition that is
  unmarked or marked by another repo. `CatalogRemove` checks that *before*
  it disables the feature, and from `<name>.feature.d` deletes only updex's
  `00-updex.conf`.
- Validate names with `catalog.ValidateSysextName` before they reach a path or
  URL. Definition snapshots and writes use `os.Lstat` and refuse anything that
  is not a regular file; every failure after the snapshots goes through the one
  `rollback()`.
- HTTPS is required unless `AllowInsecure=yes`. `GITHUB_TOKEN` goes only to
  `https://api.github.com`. Code that replaces `client.httpClient.Transport`
  after construction bypasses the source tracking (ADR-0018).

## Code Patterns

- **The SDK must never import CLI packages.** No Cobra, no pflag, no
  `cmd/...` imports in `updex/` or the supporting packages.
- **Mutating SDK methods take the operation lock** (see "Feature install and
  retention"), unless they are a dry run; read-only methods never do.
- **Structured returns.** SDK methods return typed structs, never
  preformatted strings; formatting belongs in `cmd/`.
- **Context first.** Every public SDK method takes `context.Context` as its
  first parameter, then an options struct, and returns result structs + error.
- **Options structs.** New knobs go on the relevant `*Options` struct rather
  than as extra positional parameters or package-level state. Feature-scoped
  operations carry a `Component string` field resolved through
  `Client.loadDomain`. Avoid side effects where possible; use callbacks for
  progress reporting.
- Error messages: lowercase, no trailing punctuation, wrap with `fmt.Errorf("context: %w", err)`; never leak credentials or credential-bearing URLs into error messages
- CLI output: `clix.OutputJSON()` when `clix.JSONOutput` is set (`--json`), text tables otherwise; download progress bars are disabled for JSON/silent modes and write to stderr in interactive mode so stdout remains a data-only stream
- Formatting is plain `gofmt` (`make fmt`); CI fails on unformatted files.
  Follow Go naming conventions, use descriptive names (single letters only
  in very short scopes), and add doc comments on exported identifiers.
- Configuration uses INI format with systemd-style priority paths: `/etc/sysupdate.d/`, `/run/sysupdate.d/`, `/usr/local/lib/sysupdate.d/`, `/usr/lib/sysupdate.d/` (plus the same four roots per discovered component, see above)
- Transfer targets default to staging in `/var/lib/extensions.d`; `CurrentSymlink` is optional legacy state and must not be required for `/var/lib/extensions` sysext links

## Go Version

Go 1.27. Use modern idioms: `any`, `slices`/`maps`/`cmp` packages, `t.Context()`, `slices.SortFunc`, `strings.SplitSeq`, `omitzero` for slice/map/struct JSON tags, `wg.Go()`.

## Testing

- Table-driven tests with descriptive names; cover error paths, not just the
  happy path. Keep tests idempotent so they can run in parallel.
- Use `t.TempDir()` for filesystem operations and `t.Context()` for contexts.
- Mock system commands through the `sysext.SysextRunner` and
  `systemd.SystemctlRunner` interfaces; inject the former through
  `ClientConfig.SysextRunner` and the latter through a temporary
  `ClientConfig.SystemdManager`, rather than mutating global state.
- Use `internal/testutil.NewTestServer()` for HTTP sources and manifests.
- Use `ClientConfig.Paths` (`RuntimePaths`) to give a client its own temp
  trees rather than mutating package globals — independently configured
  clients can run in parallel without save/mutate/restore discipline (see
  [ADR-0015](docs/adr/0015-detect-merged-sysexts-from-hierarchy-metadata.md);
  any test that runs `DisableFeature` or `CatalogRemove` must also set
  `SysextHierarchies` to a temp path so it never reads the host's merged
  state under `/usr` and `/opt`; overriding package vars such as
  `config.SearchRoots` with `t.Cleanup` restore, per
  [ADR-0009](docs/adr/0009-overridable-system-path-vars.md), is the
  superseded compatibility path).
- Every mutating SDK operation takes the lock at `RuntimePaths.LockPath`, which
  defaults to `/run/updex/lock` (not writable by the test user), so a test must
  never rely on that default. Package `updex` tests get temporary defaults from
  `TestMain` (`updex/main_test.go` sets the unexported `lockPathDefault`,
  `rollbackDirDefault`, `lastRunPathDefault`, `definitionRootsDefault`, `osReleasePathsDefault`,
  `catalogConfigRootsDefault`, `catalogTargetPathDefault`,
  `sysextLinkDirDefault`, `runExtensionsDirDefault`, and empty temporary
  `sysext.MergedHierarchies`), so no test touches `/run/updex`,
  `/var/lib/updex`, `/etc`, `/run`, `/usr/lib`, `/var/lib/extensions`,
  `/var/lib/extensions.d`, or `/run/extensions`; tests run one after another
  in one process, so one default lock file suffices.
  `resolveRuntimePaths` applies those defaults only while the matching
  compatibility variable (`config.SearchRoots`, `config.OSReleasePaths`,
  `catalog.ConfigRoots`, `catalog.TargetPath`, `sysext.SysextDir`) still holds
  its production value, so a test that replaces one itself keeps that value;
  `sysext.RunExtensionsDir` is a constant, so the test default always replaces
  it. A test that runs clients concurrently,
  or that tests the lock, gives each client its own
  `RuntimePaths{LockPath: filepath.Join(t.TempDir(), "lock")}`. Hold the lock in
  a test through `client.lockMutation(false)` and release it with the returned
  function. `TestDefaultClientPathsAreTemporary` guards the defaults: it fails
  when a client constructed without `Paths` resolves any path that is not
  inside `os.TempDir()`.
- Vacuum and retention tests use temp staging, link and hierarchy directories
  (`sysext.VacuumPaths`, or `RuntimePaths.SysextLinkDir`/`SysextHierarchies`),
  so no test reads the host's `/var/lib/extensions`, `/usr/.systemd-sysext` or
  `/opt/.systemd-sysext`.
- Every `cmd/updex` handler test runs with the `runtimePaths` CLI seam
  (`cmd/updex/client.go`), which `newClient()` passes as
  `ClientConfig.Paths`. `TestMain` in `cmd/updex/main_test.go` sets every field
  of it in one `os.MkdirTemp` tree — temporary definition roots, os-release
  paths, catalog config roots and target, sysext link dir, hierarchies, and
  runtime search dir — so no CLI test reads the host's
  `/usr/.systemd-sysext`, `/opt/.systemd-sysext`, `/run/extensions`, `/etc`,
  `/run`, `/usr`, `/var/lib/extensions`, or `/var/lib/extensions.d`. A test
  that needs other paths calls `setRuntimePaths(t, updex.RuntimePaths{...})`,
  which restores the previous value with `t.Cleanup` and keeps the temporary
  `TestMain` value for every field the test leaves zero. In production the
  seam stays the zero `updex.RuntimePaths`, so behaviour is unchanged;
  `TestHandlerTestsDoNotReadHostMergedState` and
  `TestHandlerTestsDoNotReadHostPaths` guard it. `TestMain` also sets a
  temporary `LockPath`, `RollbackDir` and `LastRunPath`, so no handler test
  touches `/run/updex` or `/var/lib/updex`; a test that inspects rollback records sets
  its own `RollbackDir`; a handler test that builds its own
  `updex.NewClient` must pass `Paths: runtimePaths`. Tests of the
  `INVOCATION_ID` behaviour use `t.Setenv("INVOCATION_ID", ...)` and hold the
  lock with a plain `flock` on `runtimePaths.LockPath`. No test may read the
  host's definitions or images, and a test that points a compatibility variable
  at a temp tree must also point the `runtimePaths` seam at it.
- A test that asserts a file or directory mode runs under both umask 0o022
  and 0o077 (`testutil.Umask`, and never in a parallel test: the umask is
  process-wide). Code whose mode is a contract sets it explicitly instead of
  relying on the init mode — `dirmode.MkdirAll` in `internal/dirmode` for a
  directory tree, `Chmod` for a file — because a documented 0755 or 0644 must
  not depend on the process umask (updex#524). `make verify` runs the unit tests under umask 0077,
  with `-count=1` because the Go test cache does not key on the umask.
- A test that pins the mode of a directory `dirmode.MkdirAll` creates makes
  its parent with `testutil.TrustedTempDir`, not a bare `t.TempDir()`, or sets
  its own umask before the first `t.TempDir()`: `t.TempDir()` follows the
  caller's umask, so under umask 0002 it is group-writable, and
  `dirmode.MkdirAll` by design does not chmod what it creates in such a parent.
  CI runs only under 0022 and 0077, so a test that misses this passes in CI and
  fails on a machine with user private groups (updex T55).
- Run `make fmt` before running tests; for verbose output use `go test -v ./...`.

## Security

Changes that touch downloads, configuration parsing, or filesystem writes get
extra scrutiny:

- Always verify SHA256 hashes before installing, keep decompressed image output
  bounded, and keep GPG verification of `SHA256SUMS` working (it is on by
  default, per systemd-sysupdate).
- Validate names and paths (see `catalog.ValidateSysextName`) so nothing
  traversal-shaped reaches `filepath.Join` or a URL; respect and validate the
  file permissions a transfer configures.
- Use `os.Lstat` and reject non-regular files before writing to a managed
  definition path — `os.Stat` reports a dangling symlink as absent, which
  would let a root-privileged write escape its directory. Reuse the shared
  guard in `updex/fsguard.go` (`managedFileExists`; `os.Lstat` a directory
  path the same way before `MkdirAll`) and write through
  `writeManagedFile` (temp-file-plus-rename), as `writeFeatureDropIn`
  does.
- Make multi-file writes recoverable: snapshot before writing and roll back on
  any failure, as `updex.Client.CatalogAdd` does (both rules are recorded in
  [ADR-0005](docs/adr/0005-transactional-writes-lstat-checks.md)).
- Never expose sensitive information (paths, credential-bearing URLs) in
  error messages; never commit secrets or credentials.

AI-assisted contributions must also follow the
[AI security policy](docs/security/SECURITY-AI.md), including its least
privilege, data-handling, prompt-injection, and human-review requirements,
and the machine-readable controls in
[`.github/policies/ai-governance.json`](.github/policies/ai-governance.json).

If you believe you have found a security vulnerability, read
[`SECURITY.md`](SECURITY.md). Do not open a public issue: use GitHub private
vulnerability reporting at
[frostyard/updex security](https://github.com/frostyard/updex/security) (the
"Report a vulnerability" button) first. If you cannot use GitHub, email the
maintainer at [bketelsen@gmail.com](mailto:bketelsen@gmail.com) as a fallback.

## Troubleshooting

- **GPG verification failures:** First check that the systemd import keyring is
  configured for the transfer's signing key. To intentionally use an unsigned
  source, set `Verify=no` in that source's `.transfer` file. The CLI's
  `--verify` flag is force-enable only: effective verification is the logical
  OR of the flag and the transfer setting, and omitting `Verify=` defaults the
  transfer setting to `yes`. Consequently, `--verify=false` cannot disable
  verification for a transfer that enables it. See the
  [transfer configuration reference](docs/specs/config-reference.md#transfer-section) for the
  operator-facing reference.
- **Build issues:** `make build` failing → check `go version` is 1.27.5+;
  dependency download failures → `make tidy`; a missing `golangci-lint`
  fails `make lint`, `make verify`, and `make ci`; `make lint`/`make ci` also
  fail with `expected golangci-lint <pinned>, found <installed>` when the
  installed release differs from the pin in `mise.toml` — run `mise install`
  to provision the pinned release; `make bump` failing with
  `svu <pinned> is required for make bump (not installed; run: mise install)` or
  `expected svu <pinned>, found <installed> (run: mise install)` → run
  `mise install` (`found unknown` means an svu build that prints no
  `GitVersion:` line). `make bump` also fails with
  `make bump must run on main (core ADR-0012); found <branch>` (name the branch
  `main` again), with `found detached HEAD` (run `git checkout main`), or with
  `HEAD (<sha>) is not origin/main (<sha>); pull or push first …` (pull, or push
  the commit, so the tag lands on the released commit);
  `make bump cannot fetch origin main` means the remote or network is
  unavailable.
- **Runtime issues:** "configuration not found" → ensure `.transfer` files
  exist under the standard search paths; "permission denied" → most mutating
  operations require root; download failures → check network connectivity
  and source URL reachability.

## Documentation

**update documentation** After any change to source code, update relevant documentation in AGENTS.md, README.md and the `docs/` tree. A task is not complete without reviewing and updating relevant documentation. When behavior changes, update:

- `docs/specs/cli-reference.md` — user-facing commands, flags, output and
  install steps; the root `README.md` is a short front page that follows the
  core README spec (kind `tool`, at most 1000 words), so new detail goes to
  the CLI reference, not to the README
- When text moves out of the README, every true fact keeps a home (the CLI
  reference, the configuration reference, the packaging guide or
  `SECURITY.md`), and a README summary must not be stronger or weaker than the
  reference it links.
- `docs/design/overview.md`, `docs/specs/sdk-api.md`,
  `docs/specs/config-reference.md` — the agent-oriented architecture,
  SDK, and configuration references
- `AGENTS.md` (this file; all instruction aliases resolve here) — when
  conventions or the build workflow change
- `docs/` — topic guides such as `docs/patterns.md` and the public
  `docs/metrics/` index (index every new doc in `docs/README.md`)

**docs/ tree** All repository documentation lives in the single `docs/` tree, in frostyard/core's four-category shape per [frostyard/core ADR-0025](https://github.com/frostyard/core/blob/main/docs/adr/0025-consolidate-repository-docs-into-docs.md) (formerly the separate `yeti/` AI-docs directory): `docs/adr/` (why — repo-local decisions), `docs/design/` (how it fits together), `docs/specs/` (exact contracts), `docs/plans/` (order of work), indexed in [docs/README.md](docs/README.md). [docs/design/overview.md](docs/design/overview.md) is the entry point — read it and the specs under `docs/specs/` for codebase context before performing tasks. New repo-local decisions get an ADR in `docs/adr/` (start from its `TEMPLATE.md`); org-wide decisions belong in frostyard/core — see [docs/org-adrs.md](docs/org-adrs.md). Write these docs to be maximally useful to an AI agent understanding the codebase — detailed architecture, patterns, and decision rationale rather than user-facing guides.

**docs-integrity gate** `node scripts/check-docs.mjs` (the `docs-gate` CI
job) fails on any unindexed doc in the four categories, any dead relative
link in any real-blob Markdown file in the repository (alias symlinks and
`TEMPLATE.md` excluded) — Superseded ADRs included, per
[core ADR-0033](https://github.com/frostyard/core/blob/main/docs/adr/0033-link-maintenance-in-immutable-adrs.md),
which permits link-only repairs to immutable ADRs — or any
broken/repo-escaping symlink; thresholds in `.coverage-thresholds.json` are
all 1.0 with `never_relax: true`.

**Public guide** Update [the Updex website guide](website/index.md) alongside
changes to public behavior that affect its instructions. Its description is
the site's tools-card summary. The [product-page contract](https://github.com/frostyard/frostyard-org/blob/main/docs/specs/product-pages.md)
and [checks handbook](https://github.com/frostyard/frostyard-org/blob/main/docs/product-page-checks.md)
cover authoring and local previews. Use the full site SHA in the
`Docs integrity` job to reproduce its static preview.

Treat shipping Go files, module dependencies, `.goreleaser.yaml`, and the
package generation hooks `scripts/completions.sh`, `scripts/manpages.sh`,
and `scripts/units.sh` as potential public behavior changes. If the guide needs
no change, add `.github/docs-impact/<change>.md` with the heading `# Docs impact`, a blank
line, and a short reason why the existing instructions still apply. Reviewers
verify that the rationale covers the changed behavior. The check reads the
PR's test merge commit and each first-parent contribution in the squash
merge group, so the reason travels with the change into the queue.

**corrections gate** `node scripts/check-corrections.mjs` (run by `make
corrections-check`) checks the form of every record in
[.memory/corrections/](.memory/README.md), and `make corrections-base BASE=<ref>`
(`node scripts/check-corrections.mjs --base <ref>`) compares the records with a
base commit: no record is removed, renamed or changed, except that an empty
`promoted_to` may be filled in once. `make ci` runs both
([core ADR-0081](https://github.com/frostyard/core/blob/main/docs/adr/0081-store-each-correction-in-a-file-of-its-own.md));
the `Verify` workflow job gives it `BASE` (the pull request's base commit) and
checks out the full history. `BASE` is empty on a push or a merge-group run, so
the comparison is skipped there. `scripts/check-corrections.mjs` is a
byte-identical copy of frostyard/core's script: change it in core, then copy
it, never here.

**conformance aliases** Conformance alias symlinks are listed in
[ADR-0012](docs/adr/0012-acmm-conformance-via-canonical-aliases.md), as amended
by [ADR-0024](docs/adr/0024-give-contributors-their-own-guide.md) — edit
their canonical targets, never the aliases. `docs/review-rubric.md`,
`docs/metrics.md`, and `docs/quality.md` resolve to
[docs/specs/pr-review-rubric.md](docs/specs/pr-review-rubric.md),
[docs/specs/pr-acceptance-metric.md](docs/specs/pr-acceptance-metric.md), and
[docs/design/quality-loop.md](docs/design/quality-loop.md).

**session handoffs** Use `.claude/session-summary.md` for concise context needed to continue unfinished work in a later session. Fold durable architecture decisions and non-obvious lessons into the right `docs/` page. A test that catches a mistake is its record; only a lesson worth keeping that no test can catch goes to the `.memory/` inbox (the single learnings inbox, 1 record file each under `.memory/corrections/`, drained into `docs/`; [core ADR-0098](https://github.com/frostyard/core/blob/main/docs/adr/0098-let-tests-serve-as-correction-records.md)).

## Pull requests

1. Fork the repository and create a branch off `main`; the org
   squash-merges, so never stack on another PR's branch.
2. Keep changes focused; unrelated fixes belong in a separate PR.
3. Use Conventional Commits for commit messages **and the pull request
   title** (see [Commits & Pull Requests](#commits--pull-requests)).
4. Run `make fmt` and `make ci` (which now includes the docs-integrity gate
   and the corrections gate) and make sure they pass.
5. Update the documentation and add tests for your change.
6. Classify the change using the [risk tier guide](docs/risk-tiers.md) and
   include the tier rationale in the pull request
   ([`.github/pull_request_template.md`](.github/pull_request_template.md)
   walks through it).
   A PR with `risk:high` (a path at level L1 or L2) is Tier 4. Each path in
   `.github/risk-paths.json` also adds a `level:L1` to `level:L4` label. The
   author removes the label only when the risky change leaves the PR, with the
   reason in the PR body. The PR body names
   each matched path and why the change is safe.
7. Open the PR with a description of what changed and why, and link any
   related issue.

Before requesting review, check the change against the
[pull request review rubric](docs/specs/pr-review-rubric.md). Reviewers apply
its rows to every pull request and label findings blocking / non-blocking /
question / nit, explaining the impact of each finding and suggesting a
concrete resolution; the task-shaped form is
[`.github/prompts/review.prompt.md`](.github/prompts/review.prompt.md).
Automated feedback is advisory: never approve changes, weaken required
checks, or claim verification passed without evidence from the pull request,
and never merge, approve, or release your own work (`.claude/settings.json`
denies these at the tool layer).

Pull requests are automatically labeled for documentation, Go, GitHub Actions,
and dependency changes by the `label` job in
[`.github/workflows/risk-paths.yml`](.github/workflows/risk-paths.yml), according
to [`.github/labeler.yml`](.github/labeler.yml). The label job adds matching
labels without removing labels applied by contributors or reviewers.

CI runs on every pull request (`.github/workflows/ci.yml`) and must pass:
lint, security scan (`govulncheck`), unit tests with coverage, end-to-end tests,
race-detector tests, the `Verify` job (the whole `make ci` gate), docs
integrity, the corrections gate, and linux/amd64 and linux/arm64 builds. Each of
those jobs keeps its own id and `name:` so every required check name stays as
branch rules expect it (baseline row B12, core ADR-0071). The Codecov upload is
best-effort, and the statuses in `codecov.yml` are not required checks. The
whole loop — declare, review, gate, learn, observe — is described in
[docs/design/quality-loop.md](docs/design/quality-loop.md).
`updex/repository_baseline_contract_test.go` pins testable rows of the
repository baseline (core ADR-0071): at least 1 repository test per pinned row,
each naming its row (core's `docs/specs/repository-baseline.md`), so a missing
`AGENTS.md`, a dropped `ci:` prerequisite or a removed `SECURITY.md` fails the
unit tests. `updex/makefile_lint_version_contract_test.go` pins row B11.

## Org-wide decisions

Org-level conventions this repo follows are recorded as ADRs in
frostyard/core — see [docs/org-adrs.md](docs/org-adrs.md) for the list that
binds this repo. Change the ADR (in core) before changing behavior it covers.

## License

By contributing, you agree that your contributions are licensed under the
[MIT License](LICENSE) that covers this project.
