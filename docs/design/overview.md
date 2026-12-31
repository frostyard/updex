# updex Design Overview

## Purpose

updex is a Go SDK and CLI for managing [systemd-sysext](https://www.freedesktop.org/software/systemd/man/latest/systemd-sysext.html) images. It replicates `systemd-sysupdate` functionality for `url-file` transfers, providing feature-based management of system extensions with version tracking, SHA256 verification, optional GPG signing, and automatic cleanup.

The project follows an **SDK-first design**: core feature, catalog, component,
and daemon workflows live behind public `updex.Client` methods. The CLI is a
thin wrapper that authorizes privileged operations, parses flags, calls the
SDK, and formats structured results.

Public repository observability is indexed at `docs/metrics/README.md` (a real tree, per ADR-0012). That page links live CI, nightly compliance, Codecov, pull-request, and release evidence and excludes secrets, private prompts, vulnerability embargoes, and managed-host telemetry; the monthly acceptance metric consumed by `.github/auto-qa-tuning.json` is defined in `docs/specs/pr-acceptance-metric.md` (`docs/metrics.md` resolves to it), and the whole declare→review→gate→learn→observe loop is `docs/design/quality-loop.md`. `updex/public_metrics_contract_test.go` prevents the ACMM paths, the substantive signal contract, and the tuning reference from drifting apart.

## Architecture

```
cmd/updex-cli/main.go          Entry point (frostyard/clix bootstrap)
cmd/updex/root.go               Cobra root command, global flags
cmd/updex/features.go           features list|enable|disable|update [FEATURE...]|check [FEATURE...]
cmd/updex/features_run.go       Run functions for feature subcommands
cmd/updex/components.go         components (list discovered systemd-sysupdate components)
cmd/updex/catalog.go            catalog list|search|add|remove ([REPO/]NAME parsing,
                                --repo/--force flags, output formatting)
cmd/updex/daemon.go             daemon enable|disable|status SDK wrappers
cmd/updex/units.go              hidden `units --output-dir` release command (writes
                                the packaged timer and service; scripts/units.sh)
cmd/updex/varlink.go            hidden `varlink-server` command (one Varlink
                                connection from systemd; ADR-0025)
cmd/updex/system_image.go       hidden `system-image-server` command (one
                                accepted connection for the snosi stager; ADR-0027)
cmd/updex/client.go             CLI → SDK client factory

updex/                          Public SDK (Client + methods)
  updex.go                      Client struct, NewClient()
  features.go                   Features(), EnableFeature(), DisableFeature(),
                                UpdateFeatures(), CheckFeatures(),
                                writeFeatureDropIn() helper, lookupFeature() helper
  domain.go                     loadDomain() — resolves the feature/transfer
                                domain for every SDK method (Definitions
                                override vs. one component vs. the default
                                union); Components(), ComponentInfo, FeaturesOptions
  install.go                    installTransfers() — a feature's install pipeline:
                                stageTransfer() per transfer (select, download,
                                verify), then linkStaged() links all or none
                                (snapshot + restore), then the vacuum
                                Reuses parsed patterns from getAvailableVersions
  activation.go                 splitFeatureTransfers() — the feature's associated
                                transfers split into active and inactive by the
                                sysupdate.d(5) rule (ADR-0017)
  rollback.go                   RollbackFeature(), the rollback record
                                (/var/lib/updex/rollback/<feature>, RuntimePaths.RollbackDir)
  lastrun.go                    the last-run record every non-dry-run
                                UpdateFeatures writes and DaemonStatus reads
                                (LastRunRecord, LastRunFeature, LastRunTransfer,
                                classifyError(), busy and
                                merge rules; last_ok and its carry rule,
                                LastOKWarnAge for the stale-feature report;
                                /var/lib/updex/last-run.json,
                                RuntimePaths.LastRunPath, DefaultLastRunPath;
                                ADR-0020, specs/last-run-record.md)
  lock.go                       ErrBusy, acquireLock() — the exclusive,
                                non-blocking flock every mutating operation holds
                                (RuntimePaths.LockPath, default /run/updex/lock)
  list.go                       getAvailableVersions() — returns versions,
                                manifest, and parsed patterns for caller reuse
  options.go                    Option structs for all operations (each
                                feature-related struct carries Component string)
  results.go                    Result structs for all operations
  daemon.go                     DaemonUnits() (the one source of the timer and
                                service text), EnableDaemon(), DisableDaemon(),
                                DaemonStatus() systemd lifecycle orchestration
  daemon_legacy.go              frozen ADR-0007 unit texts that disable recognizes
  catalog.go                    CatalogList(), CatalogAdd(), CatalogRemove() —
                                orchestrate catalog/ primitives plus
                                EnableFeature/DisableFeature reuse

catalog/                        Sysext catalog primitives (no built-in repos):
                                *.catalog INI repo config (ConfigRoots,
                                LoadRepos, ErrNoCatalogs), List() via GitHub
                                contents API, FetchConf(), RenderTransfer()
                                (Features= injection + CurrentSymlink drop,
                                byte-preserving), RenderFeature()
config/                         .transfer and .feature INI file parsing,
                                search paths, drop-ins, and specifiers
config/component.go             systemd-sysupdate component discovery
                                (SearchRoots, ComponentSearchPaths,
                                DiscoverComponents, ComponentOfPath,
                                EtcComponentDir) — see "Components" below
download/                       HTTP download with SHA256 + decompression
manifest/                       SHA256SUMS manifest fetch/parse + GPG verify
imagecompat/                    Minimum image version (ADR-0016): reads
                                extension-release.* from a staged image without
                                mounting it, the next-boot and running image
                                version; no CLI imports, the image is untrusted
version/                        Pattern matching (@v placeholder) + version compare
sysext/                         systemd-sysext runner, extension symlinks,
                                installed/active version discovery, vacuum planning
                                (VacuumWith / PlanVacuumWith: keeps linked, merged,
                                ProtectVersion, newest InstancesMax; refuses a
                                ProtectVersion= with an empty specifier);
                                `DefaultRunner.Refresh` applies merged sysusers.d
                                and tmpfiles.d in the sequence chosen by systemd
                                version (ADR-0019)
systemd/                        systemd timer/service generation + systemctl management
internal/dirmode/               dirmode.MkdirAll: creates a directory tree with
                                an explicit mode that does not depend on the
                                process umask (mkdirat/openat/fchmod through
                                directory descriptors, chmod only in a trusted
                                parent); every directory updex creates as root
                                uses it (module-internal, updex#524)
internal/retry/                 bounded retry policy shared by download/ and manifest/
                                (module-internal, ADR-0008)
internal/httpclient/            shared default *http.Client constructor (timeout +
                                HTTPS-to-HTTP downgrade refusal) used by updex.NewClient,
                                manifest.Fetch, and download.Download (module-internal)
internal/fault/                 error classes (network, http_status, signature,
                                checksum, disk_space, link, config, other): Mark()
                                wraps an error and keeps Error() byte for byte,
                                ClassOf() reads the outermost mark; set where
                                download/, manifest/, sysext/ and updex/ make the
                                error, read by the last-run record (module-internal,
                                ADR-0020)
internal/varlinkservice/        the extension Varlink interface (ADR-0025)
internal/varlinkpeer/           shared Varlink peer identity and polkit checks
internal/systemimage/          the snosi stager Varlink service (ADR-0027)
internal/testutil/              HTTP test server helpers (module-internal)

tests/e2e/                      Black-box tests of the built binary
docs/                           adr/ design/ specs/ plans/ (+ metrics/ real tree)
packaging/                      Varlink units and polkit policy that the packages
                                install as they are
scripts/                        Release hooks and gate scripts (check-docs.mjs, ...)
```

### Package dependency flow

```
CLI (cmd/features*) ─┐
CLI (cmd/catalog.go) ├→ SDK (updex/) → config, catalog, manifest, download,
CLI (cmd/daemon.go) ─┘                version, sysext, systemd, imagecompat
```

## Key Patterns

### SDK conventions

- All public SDK methods take `context.Context` as first parameter for cancellation
- Operations use dedicated option structs (e.g., `EnableFeatureOptions`, `UpdateFeaturesOptions`) to allow future expansion without breaking changes
- Return dedicated result structs with status fields + error
- `ClientConfig.HTTPClient` is reused for manifest fetches and downloads; if nil, `NewClient` creates one with a 10-minute timeout, the standard 10-redirect limit, and an HTTPS-to-HTTP downgrade refusal
- `ClientConfig.Progress` receives informational/warning/debug messages; `ClientConfig.OnDownloadProgress` is a separate download-byte callback
- `ClientConfig.SystemdManager` injects the unit-file paths (`UnitPath`,
  `RunUnitPath`, `PackagedUnitPath`) and `SystemctlRunner` used by daemon SDK
  methods; nil selects the production manager (`/etc/systemd/system`,
  `/run/systemd/system`, `/usr/lib/systemd/system`). `NewTestManager` leaves
  `RunUnitPath` and `PackagedUnitPath` empty so a test never sees the host's
  runtime or packaged units
- `UpdateFeatures` and `CheckFeatures` cache fetched manifests by `Transfer.Source.Path` only. Future changes that mix verification policy or auth by transfer for the same source URL need to revisit that cache key.
- `getAvailableVersions` preserves `manifest.ErrInvalidManifest` from a
  response that has data but no valid checksum entries; it does not return an
  empty version list or cache the response. `CheckFeatures` puts the failure in
  `CheckResult.Error`; `UpdateFeatures` wraps it in the returned error and does
  not treat it as an unreachable source.
- The feature SDK methods (`Features`, `UpdateFeatures`, `CheckFeatures`, `RollbackFeature`, enable/disable with `Now`) use `config.GetTransfersForFeature` only to find the transfers *associated* with a feature (it is in `Features` or in `RequisiteFeatures`), and then split them with `splitFeatureTransfers` (`updex/activation.go`) by the sysupdate.d(5) activation rule, `config.CheckTransferActivation` ([ADR-0017](../adr/0017-apply-the-feature-activation-rule-in-every-feature-path.md), #455): a transfer is *active* when `Features` is empty or one listed feature is enabled (OR) and every `RequisiteFeatures` entry is enabled (AND). The enabled set is the loaded domain's (`config.EnabledFeatureSet`) with the feature being processed forced to the state the command gives it: enabled for update, check, enable, rollback and the status read; disabled for disable. Only active transfers are downloaded, linked, vacuumed, rolled back and counted for rollback holds; the others are reported as `InactiveTransfer` (`inactive` in the JSON of update, check and enable). `DisableFeature{Now}` is the mirror: with the feature forced disabled, the transfers that stay active (another enabled feature in their `Features`) are *kept* (`KeptTransfer`) and only the others are removed; with nothing left to remove it runs no unmerge, no refresh and no refresh-gate preflight.
- Error messages: lowercase, no trailing punctuation, wrapped with `fmt.Errorf("context: %w", err)`

### Testing patterns

- Mock interfaces for system commands: `sysext.SysextRunner`, `systemd.SystemctlRunner`
- `ClientConfig.SysextRunner` field for injecting mocks into the SDK client — `NewClient` stores the runner directly on the `Client` struct (does not mutate global state). An injected runner must implement `sysext.PathSysextRunner` (`SysextRunner` plus `LinkToSysextAt`) to be usable for a real install: the client links only through that method with its captured `SysextLinkDir`, and refuses a `SysextRunner`-only runner with `updex.ErrLegacySysextRunner` before mutating anything rather than falling back to the package-global `sysext.SysextDir`. `sysext.MockRunner` implements it and records the directory it was given in `LinkToSysextAtDir`; `updex/install_link_test.go` pins the refusal.
- `ClientConfig.SystemdManager` for injecting a `systemd.NewTestManager`
  rooted at `t.TempDir()` with a mock `SystemctlRunner`; daemon SDK tests use
  this instead of touching real units or invoking `systemctl`
- `ClientConfig.Paths` (`RuntimePaths`) for supplying temp filesystem trees to a client at construction — the preferred approach for path isolation since ADR-0011; use `t.TempDir()` paths for `DefinitionRoots`, `SysextLinkDir`, `RunExtensionsDir`, `SysextHierarchies`, `CatalogConfigRoots`, etc. Independently configured clients can run in parallel without save/mutate/restore discipline.
- Package-level compatibility variables (`config.SearchRoots`, `catalog.ConfigRoots`, `catalog.CacheDir`, `sysext.SysextDir`) remain settable for tests that have not yet migrated; mutation before client construction still works because `NewClient` reads each global once at that point.
- Transfer parsing receives the client's captured os-release paths as well as
  definition roots, so `%w`/related specifier expansion cannot cross client
  boundaries.
- `internal/testutil.NewTestServer()` creates `httptest.Server` with configurable manifests and file content
- `t.TempDir()` for filesystem operations, `t.Context()` for context
- `tests/e2e/` builds and runs the real CLI subprocess for argument, exit-code, output, custom-config, and read-only HTTP checks in its dedicated PR job. `cmd/updex/integration_test.go` runs the full Cobra/clix command in-process so package search roots can point at temporary default component and catalog trees; these tests run in both the PR Unit Tests and Race Detection jobs. Keep mutating subprocess paths behind parser failures so CI does not require root.
- `sysext/link_test.go` pins the `/var/lib/extensions` link lifecycle through `LinkToSysextAt` (explicit dir, no global mutation): newest-by-version selection, replacing symlinks/dangling links/regular files, staging-dir symlinks ignored, `Target.Path` fallback, metadata rejection (component, patterns, `@v`), empty/missing/non-matching staging sets, a conflicting destination directory preserved on error, sysext-dir creation failure (parent is a regular file), and removal failure (read-only dir, skipped as root). Every failing case asserts no new symlink is left behind. It also pins that `DefaultRunner` implements `PathSysextRunner` and links into the explicit dir, not `SysextDir`, and (`TestLinkedVersionAt`) what the link read side reports: absent, a regular file, a dangling link, a foreign image name, relative and absolute targets, a compressed target name, and an unusable target pattern.
- `updex/status_test.go` pins the status read with `ClientConfig.Paths` temp trees (`statusCases`: link ahead of running, linked and not merged, in sync, dangling link, no link, `unknown`, metadata of another image) through both `Features` and `CheckFeatures`, the unreadable-merged-state paths, the JSON key shape, and the refresh warning for `UpdateFeatures`, `EnableFeature` and `DisableFeature` (other pending link listed and the mock refresh still called; nothing pending lists nothing; `NoRefresh` lists nothing; dry run says "would"; component scope still sees other components). `cmd/updex/features_status_test.go` runs the handlers over `setRuntimePaths` temp hierarchies (text columns, the pending footer, JSON). `tests/e2e/` cannot redirect the real binary's link directory or hierarchies, so its `TestE2E_FeaturesStatusJSONShape` pins only the reachable shape (keys present, empty values, no pending marker).
- CLI handler seams: `cmd/updex` exposes four package-level test seams so mutating handlers can run rootless in-process — `getEUID` (swap for `func() int { return 0 }` to pass `requireRoot`), `sysextRunner` (nil in production so `newClient` gets the SDK default; set to a `*sysext.MockRunner` to observe `Refresh`/`Unmerge`), `systemdManager` (nil in production; set to a temporary `systemd.NewTestManager` for daemon wrappers), and `runtimePaths` (zero in production so the SDK resolves its usual paths; `newClient` passes it as `ClientConfig.Paths`). `TestMain` in `cmd/updex/main_test.go` points `runtimePaths` at temporary `SysextHierarchies` and an absent `RunExtensionsDir` in one `os.MkdirTemp` tree, so no CLI test reads the host's `/usr/.systemd-sysext`, `/opt/.systemd-sysext`, or `/run/extensions` — the follow-up to the ADR-0015 merged-state detection that could otherwise make a `features disable --now` or `catalog remove` test depend on a real merged image (for example `docker`); a test that needs other paths calls `setRuntimePaths`, and `TestHandlerTestsDoNotReadHostMergedState` guards the seam. `cmd/updex/features_mutation_test.go` uses the first two with temporary `config.SearchRoots` (drop-ins land under `roots[0]`), a temporary `sysext.SysextDir`, and a fake HTTP source to cover `runFeaturesEnable`/`runFeaturesDisable` end-to-end: `--now`, `--force`, `--no-refresh`, `--component`, dry-run, and text/JSON result shapes, including a real JSON+silent download whose stdout must decode as exactly one result object. `cmd/updex/catalog_mutation_test.go` does the same for `runCatalogAdd`/`runCatalogRemove`, additionally pointing `catalog.ConfigRoots`, `catalog.CacheDir`, and `catalog.TargetPath` at temp dirs and serving `<name>/<name>.conf`, `SHA256SUMS`, and the image from one `httptest.Server` (configure two `.catalog` files against it to exercise `[REPO/]NAME` / `--repo` disambiguation); remove cases seed the post-add state through the SDK's `CatalogAdd`.

### CLI output

- Text tables by default, JSON with `--json` flag — both `--json` and `--dry-run` are provided by the `github.com/frostyard/clix` package, not defined in this repo
- `cmd/updex/client.go` wires `newReporter()`: in silent mode a `reporter.NoopReporter`, in JSON mode a `reporter.JSONReporter` that writes to `clix.Stderr` (or `os.Stderr`), and otherwise `clix.NewReporter()` (whose text reporter writes to stderr). In JSON mode stdout therefore carries only the command's result, as one JSON document, and the progress and warning events are JSON Lines on stderr; a command that fails before it has a result (a preflight such as `requireRoot`, or an SDK error some handlers return before `OutputJSON`) can leave stdout empty and exits non-zero. `newProgressBar` is installed only outside JSON and silent modes and only when `stderrIsTerminal()` (a package seam over `isTerminal(os.Stderr)`, which uses `golang.org/x/term` `IsTerminal`; a character device such as `/dev/null` is not a terminal) reports a terminal; under systemd or any redirect the bar's carriage-return redraws would reach the journal as raw text. Interactive bars and their completion newline write to stderr, preserving stdout for command results.
- Operations requiring filesystem changes call `requireRoot()` before entering the SDK. This currently includes dry-run variants of `features enable`, `features disable`, `features update`, `catalog add`, `catalog remove`, `daemon enable`, and `daemon disable`, so for these dry-run is mutation-free but not rootless from the CLI. `features rollback` is the exception: it calls `requireRoot()` only without `--dry-run`.

### Dry-run behavior

- `UpdateFeaturesOptions.DryRun` is threaded through `UpdateFeatures` into `installTransfers`; `stageTransfer` is the choke point before downloads and legacy staging-symlink cleanup, and a dry run never reaches the link step, refresh, or vacuum deletion. A dry run takes no operation lock (see "Operation lock")
- Update dry-runs still perform read-only work: load configs, fetch manifests, resolve versions, inspect installed files, and plan the vacuum (when it does is in `updateFeatures`, `updex/features.go`) with `sysext.PlanVacuumWithReport` (with the would-install version as the active version, the client's hierarchies for the merged version, and no `LinkDir`, because the link moves to the new version) to populate `UpdateResult.RemovedVersions`
- In update dry-run results, `Downloaded=true` means "would download", `Installed=false` means no install occurred, and `DryRun=true` disambiguates the status for JSON consumers
- In non-dry-run update results, `Downloaded=true` means a new file was fetched and installed. `Installed=true` is also set for already-current components, so use `Downloaded` to distinguish "changed" from "already up to date". `Linked=true` (`linked,omitempty`) says that this run moved the systemd-sysext link to `Version`, on the download path and on the relink path, and is false in a dry run. A component that was already staged but whose systemd-sysext link had to be repointed keeps `Downloaded=false` and `Linked=true`; the text table shows `linked` in its `STATUS` column instead of `up to date`, and the progress reporter prints `Linked staged version <version> for <component>`.
- After the batched refresh decision, `UpdateFeatures` adds reboot advice to newly linked results only if the refresh did not succeed. The CLI's JSON path serializes that result directly.
- Enable/disable dry-runs are lighter previews: enabling with `--now` lists associated transfer components without manifest/version resolution, while disabling with `--now` performs active-version checks but records component-level "would remove" entries rather than enumerating every file

### Public API (Issue #13)

All core packages (`config`, `version`, `download`, `manifest`, `sysext`, `systemd`) are exported as public API at `github.com/frostyard/updex/v2/<package>`. This was an intentional decision: the types in these packages (e.g., `Transfer`, `Feature`, `Pattern`, `Manifest`) were designed with exported fields and are suitable for external consumption. Five packages stay module-internal: `internal/dirmode`, the umask-independent directory creation that every root-created directory uses (updex#524); `internal/fault`, the error classes that the last-run record reports ([ADR-0020](../adr/0020-write-a-machine-readable-last-run-record.md)); `internal/retry`, the bounded retry policy shared by `download` and `manifest` ([ADR-0008](../adr/0008-bounded-retry-no-resume.md)); `internal/httpclient`, the shared default `*http.Client` constructor (timeout plus HTTPS-to-HTTP downgrade refusal) that `updex.NewClient`, `manifest.Fetch`, and `download.Download` each fall back to when their caller supplies no client; and `internal/testutil`, the HTTP test server helpers.

### Version and pattern conventions

- Every match pattern must contain `@v`; other `@` placeholders match UUIDs, flags, file metadata, and hashes but are not substituted when building target filenames
- `.transfer` `MatchPattern` fields may contain multiple space-separated alternatives; the first is preserved in `MatchPattern`, while all alternatives are available via `Patterns()`
- `%` specifiers are expanded at parse time for `Source.MatchPattern`, `Target.MatchPattern`, and `Transfer.ProtectVersion` with a cached context per `LoadTransfers` call. `Source.Path`, `Target.Path`, and `CurrentSymlink` are not currently specifier-expanded.
- `version.Compare` uses `hashicorp/go-version` for normal semver-like versions, but routes Debian/dpkg-looking versions containing `:`, `~`, or `+` through a dpkg-compatible comparator so epochs and tildes sort correctly. `+` is routed because semver ignores everything after it as build metadata, which collapses dpkg-derived versions like `1+7.2-debian13-<timestamp>` (epoch encoded as `+` in filename-safe sysext image names) to equal precedence

### Adding a new operation

1. **Implement in the SDK** (`updex/<operation>.go`): a method on `Client`
   (e.g. `func (c *Client) MyOperation(ctx context.Context, opts MyOptions) (MyResult, error)`)
   taking `context.Context` first and a dedicated options struct second,
   returning a dedicated result struct plus an error; all business logic
   here; Go doc comments on exported identifiers.
2. **Create the CLI wrapper** (`cmd/updex/<operation>.go`): a thin Cobra
   command that parses flags into the options struct, constructs the client
   with `newClient()`, calls the SDK method, formats JSON with
   `clix.OutputJSON()` and text with the existing command's output
   conventions, and handles errors and exit codes.
3. **Register** the command with the root command in `cmd/updex/root.go`.
4. Update the documentation (see [AGENTS.md — Documentation](../../AGENTS.md#documentation)).

```go
func runFeaturesList(cmd *cobra.Command, args []string) error {
    client := newClient()
    features, err := client.Features(cmd.Context(), updex.FeaturesOptions{
        Component: featureComponent,
    })
    if err != nil {
        return err
    }

    if clix.JSONOutput {
        _, err = clix.OutputJSON(features)
        return err
    }

    for _, feature := range features {
        fmt.Println(feature.Name)
    }
    return nil
}
```

Other common tasks follow the same shape: a **new option** is a field on the
relevant options struct in `updex/options.go` plus a flag in the CLI command
file; a **new global flag** is a `ClientConfig` field in `updex/updex.go` (or
an operation option), a CLI variable in `cmd/updex/root.go` registered in
`registerAppFlags()` and passed through `cmd/updex/client.go`; a **new
compression format** is a decompressor in `download/decompress.go` plus
detection in `download/download.go`; **transfer config parsing** changes go
in the `config/` structs and parse functions. Always finish with
`make fmt && make build`.

## Configuration

### Search paths (priority order)

1. `/etc/sysupdate.d/` (highest priority)
2. `/run/sysupdate.d/`
3. `/usr/local/lib/sysupdate.d/`
4. `/usr/lib/sysupdate.d/`

Only the first occurrence of a given filename is used. The `-C` flag overrides all search paths with a custom directory.

### Components (`config/component.go`)

A systemd-sysupdate "component" (sysupdate.d(5) "Components") is a named
grouping of `.transfer`/`.feature` files under `sysupdate.<name>.d/`,
searched across the same four roots (`config.SearchRoots` — a package var
whose value is captured immutably by each client at `NewClient` via
`ClientConfig.Paths.DefinitionRoots`; see
[ADR-0011](../adr/0011-capture-merged-sysext-state-per-client.md)) with the same
priority order as the legacy default `sysupdate.d/` directory. This exists
because native OS images now put A/B partition and UKI transfers in the
default directory (see "Non-sysext transfers" below), and package-versioned
sysext transfers must not share that single systemd-sysupdate version-lock
scope — moving a sysext's files to its own `sysupdate.<name>.d/` gives it an
independent versioning scope. `<name>` must match `[a-zA-Z0-9_-]+`;
dotted/empty names are ignored (not valid components).

Key `config` functions:

- `DiscoverComponents()` — scans `SearchRoots` for `sysupdate.<name>.d/`
  directories, returns them sorted by name (does **not** include the legacy
  default component; `SearchPaths` on each result lists only the
  directories that actually exist, in priority order).
- `ComponentSearchPaths(name)` — the four search-path directories for a
  component (`""` = legacy default). `LoadComponentFeatures(name)` /
  `LoadComponentTransfers(name)` load exactly one component this way.
- `LoadAllFeatures(customPath)` / `LoadAllTransfers(customPath)` — the
  **default read domain**: union of the legacy default directory and every
  discovered component. A name collision (feature or transfer name defined
  by more than one source) resolves to the most specific source — a named
  component beats the legacy default directory, and among colliding
  components the alphabetically last one wins — and is returned as a
  warning string (not an error) for the caller to log. `customPath != ""`
  bypasses discovery entirely and behaves like plain
  `LoadFeatures`/`LoadTransfers(customPath)` (mirrors the `-C`/`--definitions`
  override semantics: one explicit flat directory, no component concept).
- `IsSysextTransfer(t)` / `FilterSysextTransfers(transfers)` — see
  "Non-sysext transfers" below. `LoadAllTransfers` always applies this
  filter; the plain `LoadTransfers`/`LoadComponentTransfers` loaders do not.
- `ComponentOfPath(path)` — recovers the component name from a loaded
  `Feature.FilePath`'s parent directory (`false` for the legacy default or a
  `-C` override directory). `EtcComponentDir(name)` is the inverse: the
  `/etc` override directory to write to for a given component.

`updex.Client.loadDomain(component string)` in `updex/domain.go` is the
single place the feature operations resolve their read domain from (the
catalog, component-listing and host-wide activation reads call the `config`
loaders directly) (decision
recorded in [ADR-0001](../adr/0001-read-domain-resolution-via-loaddomain.md)),
in this order:
`ClientConfig.Definitions` set → that one directory verbatim (`component`
must be empty, else an error — the two are mutually exclusive); `component`
non-empty → `LoadComponentFeatures`/`LoadComponentTransfers(component)`;
otherwise → `LoadAllFeatures("")`/`LoadAllTransfers("")`, with any collision
warnings routed through `c.warn` (the client's reporter). Every
`*FeatureOptions`/`FeaturesOptions` struct carries `Component string` for
this — extend an options struct for new component-scoped operations, never
add package-level flag state to the SDK (see uber-go/CLAUDE.md conventions).

`updex.Client.writeFeatureDropIn` uses `config.ComponentOfPath(f.FilePath)`
to pick the drop-in directory: a feature discovered under a component writes
to `EtcComponentDir(name)` (`/etc/sysupdate.<name>.d/<feature>.feature.d/`);
everything else (legacy default or `-C` override) keeps the original
`/etc/sysupdate.d/<feature>.feature.d/` path. Because `LoadComponentFeatures`
reads drop-ins from the same component-scoped search paths on read, writes
and reads always agree on scope without any extra bookkeeping.

`updex.Client.Components(ctx)` (SDK) / `updex components` (CLI) list
discovered components — name, highest-priority existing source directory,
and that component's own feature count (not counting union collisions) —
via `config.DiscoverComponents` + `LoadComponentFeatures` per component. It
does not include the legacy default component; use `Features` with the
default (empty) `Component` to see the full union, including anything still
defined there. Because it is discovery over the search roots, it refuses a
`ClientConfig.Definitions` override (`-C`/`--definitions`), which is 1 flat
directory with no components. `components --quiet` is CLI-only formatting: the
handler passes a no-op reporter to `newClientWithReporter`
(`cmd/updex/client.go`) for that one client and leaves `clix.Silent` alone.

### Non-sysext transfers

The legacy default `sysupdate.d/` directory on native (bootc A/B) images
also carries the OS's own transfers, which are not sysext-shaped and which
`config.FilterSysextTransfers` (used by `LoadAllTransfers`) silently drops
rather than erroring on (decision recorded in
[ADR-0002](../adr/0002-skip-non-sysext-transfers.md)):

- **A/B root partitions**: `[Target] Type=partition` (`MatchPartitionType=root`
  / `root-verity`), `Path=auto`.
- **UKI**: `[Target] Type=regular-file`, `Path=/EFI/Linux`,
  `PathRelativeTo=boot` — the `PathRelativeTo` key (parsed into
  `TargetSection.PathRelativeTo`) is the discriminator that separates this
  from a genuine sysext regular-file target, since both have
  `Type=regular-file`.

`IsSysextTransfer(t)` requires `Source.Type == "url-file"`, `Target.Type`
empty-or-`"regular-file"`, and `Target.PathRelativeTo == ""`. Empty
`Target.Type` is treated as `regular-file` (not filtered) to match every
existing sysext `.transfer` fixture in this repo, which never sets `Type=`
explicitly in `[Target]`.

### File types

See [Configuration Reference](../specs/config-reference.md) for detailed format documentation.

- **`.feature`** files define features (name, description, enabled state)
- **`.transfer`** files define how components are downloaded and installed
- **`.feature.d/`** drop-in directories override feature settings (applied alphabetically)
- Masked feature files are symlinks to `/dev/null`. `LoadFeatures` still returns a masked feature entry, with `Enabled=false` and `Masked=true`, so list output can show it as masked while mutating SDK calls reject it.
- Masked transfer files are symlinks to `/dev/null`; they are omitted from the loaded domain while still suppressing lower-priority definitions with the same filename.

### Key transfer settings

| Setting | Section | Default | Description |
|---------|---------|---------|-------------|
| `InstancesMax` | `[Transfer]` | `2` | Max versions to keep on disk |
| `ProtectVersion` | `[Transfer]` | — | Version that is never removed |
| `MinVersion` | `[Transfer]` | — | Minimum version to consider |
| `Verify` | `[Transfer]` | `true` | Require GPG signature verification; set false to opt out |
| `Features` | `[Transfer]` | — | OR list: any enabled feature activates this transfer |
| `RequisiteFeatures` | `[Transfer]` | — | AND list: all must be enabled |
| `CurrentSymlink` | `[Target]` | — | Optional legacy staging symlink; when present, update removes it |

### GPG verification

Enabled by default to match systemd-sysupdate. Set `Verify=no` explicitly to opt out; the client's global `Verify` setting (the CLI's `--verify` flag) forces verification even for transfers that opt out. Transfers generated by `catalog add` honor `Verify=no` only while their owning repo's local `.catalog` sets `AllowUnsigned=yes`; `Client.verifyPolicy` (`updex/list.go`) recomputes this on every `getAvailableVersions` call (see "Signature policy is local" under Catalogs). When enabled, fetches `SHA256SUMS.gpg` (detached signature) and verifies against keyrings at:
1. `/etc/systemd/import-pubring.gpg`
2. `/usr/lib/systemd/import-pubring.gpg`

Uses `github.com/ProtonMail/go-crypto/openpgp` for signature verification. Supports both binary and armored keyring formats.

The main `SHA256SUMS` fetch and the detached `.gpg` signature fetch share the same bounded retry policy (ADR-0008): each GET and body read retries transient network failures and HTTP 5xx/429 under the retry settings resolved by `manifest.Fetch`, while keyring loading and signature checking run once after the fetch and are never retried. Manifest response bodies are read through a 4 MiB-plus-one-byte limit and detached signatures through a 1 MiB-plus-one-byte limit; crossing either boundary fails before parsing, keyring loading, or signature verification.

A 404 on `SHA256SUMS.gpg` wraps `manifest.ErrSignatureNotFound`;
`getAvailableVersions` then prefixes the error with the policy rule that
required the signature (forced, catalog not opted in, not configured, or
unloadable, or the transfer's own `Verify=yes`, which says the publisher must
provide `SHA256SUMS.gpg`). For an opted-in catalog transfer the message says the
*generated transfer* requires it and suggests re-running `catalog add`,
because a v2.0.1- or v2.0.2-rendered file lacks `Verify=` even when the catalog declares
`Verify=no`. Nothing ever retries without
verification after a signature failure.

When a transfer's effective setting is `Verify=false`, checksum authenticity depends
on the transport that supplied both the transfer definition and
`SHA256SUMS`. Catalog URL validation and the default client's redirect
downgrade guard prevent that transport from silently changing from HTTPS to
cleartext.

### Systemd specifiers

Transfer file values support systemd-style `%` specifiers. See [Configuration Reference](../specs/config-reference.md#systemd-specifiers) for the full list. A specifier that expands to an empty string in a `MatchPattern` (for example `%w` without `VERSION_ID`) is recorded as `config.Transfer.SpecifierError` (class `config`): the load succeeds, every version lookup and the transfer status report it, and teardown and the vacuum go on (#511). The same in `ProtectVersion=` is `config.Transfer.ProtectVersionError`: the load succeeds, but the vacuum of that transfer deletes nothing and fails with `…; nothing was removed` (see "Retention (vacuum)").

## Catalogs (`catalog/`, `updex/catalog.go`)

`updex catalog list|search|add|remove` consumes sysext catalogs like
fedora-sysexts (https://fedora-sysexts.github.io/, served at
extensions.fcos.fr): per sysext, a stable GitHub release tagged `<name>`
publishes `<name>.conf` (a genuine sysupdate transfer file with
`MatchPattern=<name>-@v-%w-%a.raw`) and an aggregate `SHA256SUMS` covering
all versions/Fedora releases/arches; `<SiteURL>/<name>/<file>` redirects to
the right release asset for the `.conf`, `SHA256SUMS`, and `.raw` alike.

Design decisions (verified with the user, 2026-08):

- **No built-in repos.** These catalogs only apply to ucore/Fedora-atomic
  systems, so repos come exclusively from `<name>.catalog` INI files across
  `catalog.ConfigRoots` (`/etc/updex/catalogs.d` > `/run/...` >
  `/usr/local/lib/...` > `/usr/lib/...`; earlier root wins per filename;
  package var, test-overridable). Keys: `SiteURL` (required), `ListURL`
  (optional GitHub contents API endpoint for list/search only;
  `GITHUB_TOKEN` env honored as bearer token only for the trusted
  `https://api.github.com` origin and stripped on cross-origin redirects),
  `Component` (optional, default `catalog-<repo>`), `AllowInsecure`
  (optional, default `no`), and `AllowUnsigned` (optional, default `no`;
  see "Signature policy is local" below). `SiteURL` and `ListURL` must be absolute HTTPS
  URLs unless the definition explicitly sets `AllowInsecure=yes`. That
  escape hatch does not widen #319's token policy: an `http://` `ListURL`
  never receives `GITHUB_TOKEN`, even when explicitly allowed. Missing config
  → `catalog.ErrNoCatalogs`, surfaced by the SDK with setup guidance.
- **Signature policy is local** (#439,
  [ADR-0014](../adr/0014-local-catalog-signature-policy.md)). #394 stripped
  every catalog-supplied `Verify=` so remote metadata could not disable GPG
  verification, which broke catalogs that publish only `SHA256SUMS` (Fedora
  and community fedora-sysexts set `Verify=false` and ship no `.gpg`). The
  repo's local `AllowUnsigned=yes` now grants the catalog's `Verify=`
  permission to decide: `RenderTransferTo` re-emits it as a canonical
  `Verify=yes|no` (value parsed by ini.v1 `MustBool(true)`, the same rule
  `config` applies on load, so no disguised spelling can make render and load
  disagree), and without the opt-in emits nothing. Rendered content is not
  trusted on its own: `Client.verifyPolicy` maps a marker-bearing transfer to
  its owning repo and requires a signature unless that repo is currently
  configured with `AllowUnsigned=yes`, so revoking the opt-in takes effect
  on the next run, a hand-added `Verify=no` is ignored, and a deleted or
  unparseable owning `.catalog` fails closed. Only the owning repo's file
  is loaded (`catalog.LoadRepoFrom`, same first-root-wins precedence), so an
  unrelated broken `.catalog` cannot revoke another repo's opt-in. The
  transfer header is read once (`catalog.GeneratedFileHeader`); a read error
  or an unattributable marker requires a signature. The opt-in also applies
  only while the transfer's `Source.Path` is still `<SiteURL>/<name>` for
  the repo's current `SiteURL`, so a v2.0.0 render of an `AllowInsecure`
  `http://` catalog is not fetched unsigned over cleartext after the catalog
  moves to HTTPS. `LoadRepoFrom` finds files with `os.Lstat`, so a dangling
  higher-priority symlink fails to load instead of yielding to a lower
  root, as in `LoadReposFrom`. `AllowUnsigned=yes` is refused alongside
  `AllowInsecure=yes`. `ClientConfig.Verify` overrides
  everything. Transfers rendered by v2.0.1 or v2.0.2 carry no `Verify=` and
  need a re-add after opting in; v2.0.0 renders kept `Verify=false` and work
  again once the repo opts in.
- **Catalog transport is an integrity boundary.** A catalog whose repo sets
  `AllowUnsigned=yes` may declare `Verify=false`; in that case the HTTPS transport protecting
  the `.conf`, `SHA256SUMS`, and image is the only remote integrity boundary.
  The SDK-created HTTP client therefore rejects redirects from HTTPS to HTTP
  for every catalog, manifest, and image request while retaining the standard
  10-redirect limit. HTTP-to-HTTP and HTTPS-to-HTTPS redirects remain allowed.
  Caller-supplied `ClientConfig.HTTPClient` values are not modified. The
  `AllowInsecure=yes` configuration escape hatch is for explicitly trusted
  development and test endpoints and deliberately opts out of the URL-level
  cleartext prohibition; the default redirect client still refuses a
  downgrade that begins on HTTPS. Existing `http://` catalog files must add
  the opt-in or migrate to HTTPS.
- **`RenderTransfer` is a security-constrained line transform**
  ([ADR-0006](../adr/0006-byte-preserving-render-transfer.md)), not an INI
  round-trip: it prepends the `GeneratedMarker` ownership header, injects
  `Features=<name>` right after `[Transfer]`, requires `Source.Type=url-file`
  and the configured `<SiteURL>/<name>/` source, and requires basename-only
  source and target patterns. It rewrites the target to a regular `0644` file
  under trusted `catalog.TargetPath` (default `/var/lib/extensions.d`), dropping catalog-provided `Path`,
  `PathRelativeTo`, `Mode`, and `CurrentSymlink` values so remote metadata
  cannot redirect a root-owned write. The complete `[Source]` and `[Target]`
  bodies are reconstructed after validation so alternate valid INI syntax
  cannot bypass field stripping; other sections stay verbatim.
  `%w`/`%a` specifiers deliberately stay **unexpanded** in the written
  `.transfer` — expansion happens at config load time — so the file keeps
  tracking the running Fedora release across OS upgrades. `ini.Load` validates
  both sections and their security-sensitive fields before transformation.
- **Ownership via repo-scoped `GeneratedMarker`**
  ([ADR-0003](../adr/0003-catalog-ownership-marker.md); PR #137 review, both
  rounds — first that name-in-component was too weak a signal, then that a
  bare marker prefix does not separate repos): every generated file starts
  with `# Generated by updex catalog (repo: <name>); ...`, and
  `catalog.GeneratedRepo`/`GeneratedFileRepo` parse the repo back out.
  `CatalogAdd` refuses to overwrite a file that is unmarked *or* marked by
  a different repo; `CatalogRemove` only claims a sysext whose
  `<etc component dir>/<name>.feature` marker names that repo, and skips a
  `.transfer` it does not own. Together this makes both a
  `Component=docker` override over a hand-managed component and two
  catalogs sharing one `Component` safe.
- **Name validation**: `catalog.ValidateSysextName`
  (`^[a-zA-Z0-9_][a-zA-Z0-9._+-]*$`) runs at the top of
  `CatalogAdd`/`CatalogRemove` and inside `FetchConf`; `CachedList`
  re-validates `Repo.Name` against `repoNamePattern` because it is public
  API reachable with a hand-built `Repo` that never went through
  `LoadRepos`. Traversal-shaped values therefore never reach
  `filepath.Join` (definition paths or cache filenames) or URLs.
- **Transactional add**
  ([ADR-0005](../adr/0005-transactional-writes-lstat-checks.md)):
  `CatalogAdd` snapshots the `.transfer`, `.feature`, its `00-updex.conf`
  drop-in, every staged entry matching the transfer target patterns, and the
  effective sysext link before install. Matching regular images are streamed
  to same-directory temporary backups rather than retained as `[]byte`, so
  heap use is bounded while temporary disk use scales with retained image
  size. The snapshots are removed after success or rollback. A matching staged
  entry or link destination that is neither a regular file nor a symlink is
  refused before enable/download can replace it. Every failure past the first
  definition write runs the same `rollback()` closure — including `MkdirAll`,
  either definition write, download, link mutation, vacuum, and the final
  refresh. Definition writes use
  `writeManagedFile`, and captured rollback contents use its
  mode-preserving variant: each creates a same-directory temporary regular
  file, syncs and closes it, then renames it over the managed path. A fresh
  add's definitions, staged image, and link are removed; a re-add restores
  previous definition bytes and permissions, staged images, and link target;
  restoration errors are joined with the original operation error. Then the
  drop-in dir and (fresh adds only) the component dir are
  `os.Remove`d, which no-ops when non-empty. Per-file atomic replacement
  prevents truncation and symlink-following races, while the snapshots
  prevent an enabled-but-broken state or mismatched old/new pair.
  `fileSnapshot` tracks `existed` (stat succeeded) separately from
  `captured` (contents read): a path that exists but cannot be read — a
  directory in the way, an unreadable file — is left strictly alone by
  `restore`, with a warning, because removing it would destroy state the
  snapshot cannot rebuild (Copilot review). Likewise `managedFileExists`
  returns stat failures other than not-exist as errors instead of reading
  them as "absent", so a stat error can never skip the ownership guard in
  `CatalogAdd`/`CatalogRemove` or silently under-report removed files.
- **Definitions are regular files, never symlinks**
  ([ADR-0005](../adr/0005-transactional-writes-lstat-checks.md); fourth
  review round):
  `managedFileExists` and `snapshotFile` use `os.Lstat`, and anything
  present that is not a regular file is an error. `os.Stat` reports a
  *dangling* symlink as absent, which skipped the ownership check and let
  an open-in-place write follow the link and create its target outside the
  component directory — a root-privileged write. The atomic writer also
  replaces the managed directory entry rather than following a symlink
  planted after the check. `CatalogRemove`
  validates both the `.feature` and `.transfer` paths this way before
  `DisableFeature{Now}`, so a symlink cannot produce a half-completed
  teardown either.
- **Ownership checked before destruction**: `CatalogRemove` validates the
  `.transfer`'s marker/repo *before* calling `DisableFeature{Now}` and
  errors out on a mismatch, pointing at `updex features disable`. That
  teardown removes images and links described by whatever transfer claims
  the feature, so a post-hoc check would have already destroyed state
  belonging to a definition it then refuses to delete (third review
  round; reachable when an admin hand-replaces a generated `.transfer`
  and keeps the generated `.feature`).
- **Drop-in preservation**
  ([ADR-0004](../adr/0004-single-updex-drop-in.md)): removal deletes only
  `updexDropInName`
  (`00-updex.conf`, the single file updex writes, shared with
  `writeFeatureDropIn`) out of `<name>.feature.d`; administrator files
  like `50-local.conf` survive and keep the directory alive.
- **Provenance respects `-C`**: `updex.featureOrigin` takes a
  `definitionsOverride` flag, because a `--definitions` directory may sit
  under a search root (`-C /etc/my-defs`) where containment alone would
  report `local:etc` or even `image`. Such files were not discovered
  through the search paths at all, so they are `unknown`. The catalog
  marker still wins over the flag — it is recorded in the file rather
  than inferred from its location (fourth review round).
- **Listing status is repo-scoped**: `CatalogList` marks
  `Installed`/`Enabled` only when `GeneratedFileRepo(f.FilePath)` names
  the listing repo (`f.FilePath` is the highest-priority file, i.e. the
  `/etc` one catalog add writes). Two repos sharing a `Component` no
  longer report each other's installs, and a hand-written or
  `/usr/lib`-shipped same-named feature is not reported as catalog-added.
- **After `add`, nothing knows about catalogs.** The generated `.feature`
  is `Enabled=false`; `CatalogAdd` then calls
  `EnableFeature{Now, Component: repo.Component}` so enabling goes through
  the standard drop-in and the download reuses `installTransfers`. `CatalogAdd` and `CatalogRemove` take the operation lock themselves and call the unexported `enableFeature`/`disableFeature`, so the lock is never taken twice. All
  `features` operations and the daemon manage the sysext via the normal
  union domain. `CatalogRemove` is the only catalog-aware teardown:
  `DisableFeature{Now, Force}` (unmerge + image/link removal, `--force`
  when merged) then deletes `<name>.transfer`/`<name>.feature`/
  `<name>.feature.d` from `config.EtcComponentDir(repo.Component)` and the
  directory itself if empty.
- **Repo disambiguation**: bare names are probed against every repo
  (`FetchConf` 404 → `catalog.ErrNotFound` distinguishes "not here" from
  transport errors); multiple hits error listing `repo/name` candidates.
  CLI accepts `REPO/NAME` or the persistent `--repo` flag
  (`splitCatalogArg`, errors when both are given and conflict).
- Catalog operations reject a `Definitions` override (component-scoped,
  same conflict as `--component` + `-C`).
- **Listing cache** (`catalog/cache.go`): `CatalogList` calls
  `catalog.CachedListIn` with the per-client cache directory the `Client`
  captured at construction (`c.paths.catalogCacheDir`), a per-repo
  TTL+ETag cache stored as `<catalogCacheDir>/list-<repo>.json`.
  `NewClient` resolves that directory once from
  `RuntimePaths.CatalogCacheDir`: an explicit path wins, the
  `DisableCatalogCache` sentinel disables caching (empty dir), and an
  unset field falls back to the package-global `catalog.CacheDir` read at
  that moment (default `os.UserCacheDir()/updex`; empty disables caching).
  Because the value is captured, mutating `catalog.CacheDir` afterwards
  does not redirect an existing client — a caller wanting a different
  directory passes `RuntimePaths.CatalogCacheDir` or builds a new client
  (the updex test helper redirects the global *before* constructing its
  client). `catalog.CachedList` is only the process-global convenience
  wrapper that forwards `catalog.CacheDir`; SDK internals do not use it.
  Entry:
  `{list_url, etag, fetched_at, names}`; `list_url` mismatch invalidates.
  Flow: age < TTL (default 60 min, `DefaultListCacheTTL`) → serve cache,
  zero network; expired → conditional GET with `If-None-Match` (GitHub's
  304 costs no rate limit → bump `fetched_at`); live fetch failure with an
  existing entry → serve stale with `CacheResult.Stale` (SDK warns), except
  `context.Canceled`/`DeadlineExceeded`, which propagate rather than
  reporting success for an aborted call;
  `NoCache` (CLI `--no-cache` on list/search; named to avoid colliding
  with the global `--no-refresh` sysext flag) always fetches live and
  rewrites the cache. Reads/writes are best-effort — corrupt entries are
  misses, write failures never fail the list operation but are reported via
  `CacheResult.WriteErr` (SDK warns). Only the ListURL enumeration is cached;
  `FetchConf` and Installed/Enabled state are always live.
- `config.EtcComponentDir` now derives from `SearchRoots[0]` (still `/etc`
  in production) so catalog/drop-in write paths are exercisable in tests
  that override `SearchRoots`.

## Data Flow

### Feature update (end-to-end)

1. Load all `.feature` and `.transfer` files: by default the union of the legacy default directory and every discovered component (`Client.loadDomain`, see "Components" above), or a single scope when `--component`/`-C` narrows it. Non-sysext transfers (A/B partition, UKI) are filtered out of the default union before this point.
2. Filter transfers to those matching enabled features
3. For each transfer:
   - Fetch `SHA256SUMS` manifest from source URL (+ GPG verify if configured); transient network failures during request or body read and HTTP 5xx/429 are retried up to 3 attempts with exponential backoff, while TLS/cert errors, unsupported protocols, 4xx other than 429, and checksum mismatches fail immediately (retry policy recorded in [ADR-0008](../adr/0008-bounded-retry-no-resume.md)). Manifests are cached by source URL across transfers so that multiple transfers sharing the same source make only one HTTP request
   - The manifest cache key is only the source URL path, but each cached `manifest.Manifest` carries `Verified`, and a transfer that requires verification (`ClientConfig.Verify` or `Verify=true`) never consumes an unverified cached manifest: it refetches with verification and the verified manifest replaces the cache entry (a verified manifest may serve unverified transfers, never the reverse). Mixed per-transfer `Verify` settings on one shared source therefore cost at most one extra fetch and can never downgrade verification.
   - Parse source patterns and extract available versions using pattern matching (`@v` placeholder); parsed patterns are returned to callers so `stageTransfer` reuses them without re-parsing. The candidate list is returned lexically sorted so that, with the stable `version.Sort`, selection stays deterministic even if two versions compare equal
   - Select newest version via `version.Sort` (semver where possible, Debian/dpkg ordering for versions with `:`, `~`, or `+`, string fallback otherwise)
   - Skip if already installed (check target directory)
   - Download file, retrying the same transient request/body-read failures and HTTP 5xx/429 from scratch without range/resume requests. Each attempt uses a new temp file and invokes `OnDownloadProgress` again, so progress writers must be attempt-local. The raw payload read from the server is capped at 16 GiB by default (`download.DefaultMaxDownloadSize`, twice `DefaultMaxDecompressedSize`, overridable per call with `WithMaxDownloadSize`): an over-limit `Content-Length` is rejected before any bytes are streamed, and the read itself is bounded with `io.LimitReader` in case `Content-Length` is absent or understated. Crossing the cap either way returns `download.ErrDownloadTooLarge`. SHA256 is verified against the compressed bytes before decompression.
   - Decompress if needed (xz, gz, zstd — detected from filename), with decompressed output capped at 8 GiB by default (`download.DefaultMaxDecompressedSize`, overridable per call with `WithMaxDecompressedSize`). Crossing the cap returns `download.ErrDecompressedTooLarge`, removes both compressed and decompressed temporary files, and leaves the target path untouched. The installed filename is derived from the target patterns via `buildTargetFilename`: the first pattern that produces a name without a compression suffix wins, and if every target pattern is a compressed variant the suffix is stripped, so the on-disk name always matches the decompressed content regardless of which source pattern matched
   - fsync the file before the rename on every path (the verified temp file, and the decompressed output when the download was compressed), so a crash after install cannot leave a zero-length or partial image behind the sysext link
   - Atomically rename to final path; on cross-device rename failure, copy to a temp file on the destination filesystem, sync it, chmod it, then rename
   - Remove any legacy `CurrentSymlink` in the target directory when the transfer defines one. The ordering in `stageTransfer` is load-bearing: (1) fetch available versions and select the newest candidate, (2) call `sysext.GetInstalledVersions` while any legacy `CurrentSymlink` still exists, (3) remove the legacy staging symlink, (4) only then return early if the selected version was already both installed and current. `GetInstalledVersions` can still use a legacy `CurrentSymlink` to distinguish "newest version is staged but not current" from "already current"; deleting that symlink first makes the newest staged file look current and can skip the required `/var/lib/extensions/<component>.<ext>` relink. Because cleanup runs before any already-current return, stale staging symlinks are removed even when no download is required. The already-current return also repairs the sysext link (`sysext.LinkIsCurrentAt`): when `<SysextLinkDir>/<component>.<ext>` is missing, dangling, not a symlink, or resolves to another image, the link step (`linkStaged`) relinks through the runner and still reports no download; a correct link is left untouched, and a `GetInstalledVersions` failure on this path is returned as `failed to inspect installed versions: …` rather than falling through into a download. A relink is reported to the caller separately from the download flag (the unexported `Relinked` field on the install outcome feeds the exported `UpdateResult.Linked`): `UpdateFeatures` keeps `Downloaded=false`, sets `Installed=true` and `Linked=true`, and prints `Linked staged version <version> for <component>` instead of `Version <version> already installed and current`. This makes a relink visible — as on 2026-10-23, when `systemd-sysupdate` advanced its own staging symlink to a newer image while the updex link still pointed at the older one.
   - Link step, after every transfer of the feature staged successfully (see "Feature transfers link together" below): create or replace `/var/lib/extensions/<component>.<ext>` pointing to the newest staged image path; the link name is derived from the transfer filename component and the target pattern extension with compression suffixes stripped. This is a hard error because `systemd-sysext refresh` cannot see the staged image without it. `LinkToSysextAt` replaces the link atomically — a temp symlink (`<link>.tmp-<pid>-<nanos>`) beside it renamed over the old one — so `systemd-sysext` never observes a moment with no link; a failed replacement removes the temp and leaves the old link as it was, and a directory at the link path is preserved (rename refuses it)
   - Vacuum old versions of each transfer, only after the feature's links succeeded (see "Retention" below). Non-dry-run `UpdateResult.RemovedVersions` is not populated because the install path calls `sysext.VacuumWithReport` and reports only the other-suite images it removed (one progress line each); dry-run uses `PlanVacuumWithReport`
4. Call `systemd-sysext refresh` to reload all extensions (unless `--no-refresh`). The install pipeline never refreshes; a single refresh runs at the end of `UpdateFeatures` and `EnableFeature{Now}`. `sysext.DefaultRunner.Refresh` runs the sequence of [ADR-0019](../adr/0019-apply-merged-sysusers-and-tmpfiles-on-a-live-refresh.md), chosen by the version from `systemd-sysext --version`: on systemd 260 and newer (or an unreadable version) `systemd-sysext refresh --no-reload`, `systemd-sysusers`, `systemd-tmpfiles --create --graceful`, then `systemd-sysext refresh --always-refresh=yes` (the forced remount makes the reload happen when the image set did not change); on 255 to 259 the same with a plain last refresh; older than 255 one plain refresh, then sysusers and tmpfiles, so the accounts exist after the merge. `systemd-tmpfiles` gets `--graceful` from 254 and `--create` alone before that. The merged images' accounts and paths exist before the manager reload starts a unit that names them. A failed refresh is never swallowed: `UpdateFeatures` returns `sysext refresh failed: …` (joined with the per-component aggregate error if any) while keeping the results populated, `EnableFeature{Now}` returns the same error with `FeatureActionResult.RefreshError`/`Error` set and `Success=false`, and its next action advises a reboot (when the error does not wrap `sysext.ErrActivationIncomplete` it says the merge state is not known; when it does, it says the images are merged but activation did not finish): a plain `systemd-sysext refresh` runs no `systemd-sysusers` ([ADR-0019](../adr/0019-apply-merged-sysusers-and-tmpfiles-on-a-live-refresh.md), #479), so it could merge the new sysext without its accounts. `DisableFeature` keeps the `systemd-sysext refresh` (or reboot) advice, because the remaining extensions were active before and their accounts exist. With `--dry-run`, the same manifest/version resolution runs, but `stageTransfer` returns before download; `UpdateFeatures` reports would-download/would-install results and read-only vacuum removals, then skips the final refresh.

### Feature transfers link together

ADR-0016: a feature's transfers must never end a run split between the new
and the old revision. `installTransfers` (`updex/install.go`) runs per feature
in two steps:

1. **Stage.** `stageTransfer` selects the newest version, and downloads and
   verifies it into the staging directory for every transfer of the feature.
   It never changes a link. Staging continues after a failure, so each
   transfer reports its own state.
2. **Link.** Only when every transfer staged, `linkStaged` snapshots each
   old link (`Lstat` + `Readlink`; an absent link is recorded as absent; a
   regular file at the link path is backed up as a hard link beside it,
   `.<name>.raw.updex-backup-<pid>-<nanos>`, so its data can be put back; a
   directory, FIFO or device there is refused, as is a regular file that
   cannot be backed up, before any link moves), then links the transfers
   through the client's runner one by one. When a link fails, it restores the
   links this call already moved with the same atomic temp-symlink-plus-rename
   that `sysext.LinkToSysextAt` uses (an absent link is removed again; a
   backed-up regular file is renamed back over the link; tests reach the
   backup and the rename through the `backupLink` and `restoreRename` seams), reports the failure
   joined with every restore failure (`errors.Join`), and keeps any backup a
   failed restore could not put back. Backups are removed once the feature
   linked.

When a stage fails, no link is touched, the images already downloaded stay on
disk (the next run finds them staged and current, and only relinks), and the
vacuum does not run. The failing transfer reports its own error (for example
`download failed: …`); every other transfer reports
`not linked: another transfer of feature <name> failed`, with `Version` and
`Downloaded` set from what was staged and `Installed=false`. After a failed
link step, all transfers report the failing transfer's error or the same
`not linked` text. `UpdateFeatures` returns `one or more components failed to
update` joined with every failed transfer's error, and other features
continue. A transfer whose link moved but whose restore failed reports
`failed to restore sysext link for <component>: …; the link may point at the
new version` instead of `not linked`. `EnableFeature{Now}` uses the same
helper and returns the first own error as `failed to download <component>: …`.

### Minimum image version (ADR-0016)

A sysext delta is valid only against a base that has what the delta omits, and
a host can run an old image for weeks. `installTransfers` therefore checks each
image whose link would move, between the stage step and the link step
(`gateMinImage`, `updex/imagegate.go`):

```
stage ──▶ for each transfer that would link: read the staged image
            (sysext.LinkTargetAt → imagecompat.ReadExtensionRelease)
          ├─ key absent ─────────────────────────────▶ link
          ├─ no EROFS filesystem found (ErrUnsupportedImage) ──▶ link   (fail open)
          ├─ other read error / LinkTargetAt fails / bootc fails ──▶ error,
          │                                 link nothing (fail closed)
          └─ key set ─ next-boot IMAGE_VERSION (once per operation)
                       ├─ new enough ────────────────▶ link
                       └─ too old / missing / not digits ▶ link nothing of the
                          feature, keep links and images, no vacuum,
                          report `needs image >= X` (not an error)
```

The check sits on the shared path, so it covers a fresh download and the
relink path alike: an image that was blocked stays staged, the next run finds
it already current and the link missing, and the check runs again, so it links
once the host image is new enough (a reboot into a newer deployment, or a new
staged one). `UpdateFeatures` and `EnableFeature{Now}` both go through it.
`RollbackFeature` does not: it links an older image on purpose, and an older
revision needs at most the base the host already runs.

Without `--verbose` the gate reports one line for each image whose key it
compared, so an operator can tell from the journal why an update did not link:
`<component>: minimum image <value>, next-boot image <version> (<source>)`,
for example `ut-a: minimum image 20200101000000, next-boot image
20261023085044 (booted-os-release)`. The line is printed whether the image
passes or not; a refusal adds the `needs image >= <value>` result.

**Fail open or closed, and why.**

- *Too old, or the version is missing or not numeric:* a normal outcome, not
  an error. The timer must not mark `updex-update.service` failed because a
  revision waits for a newer base; the feature stays on its old links.
- *`ErrUnsupportedImage` (no EROFS filesystem at all: a squashfs sysext,
  random bytes, an invalid GPT): fail open.* Only snosi sets the key and snosi
  ships EROFS. Failing closed would stop every sysext from another catalog
  (squashfs, say) from updating, for a key it cannot carry. Each candidate
  region is classed by the EROFS superblock magic (`0xE0F5E1E2` at offset
  1024) before go-erofs is asked, so "no EROFS found" is the only thing this
  error means.
- *An EROFS filesystem found, and anything else wrong with that candidate:*
  fail closed (an error, nothing linked). Once a candidate has the magic,
  every later problem is an error that does not match `ErrUnsupportedImage`:
  a failed EROFS open, a missing `usr/lib/extension-release.d`
  (`ErrNoExtensionRelease`), a release file that cannot be opened, inspected
  or read or a recovered parser panic (`ErrUnreadableRelease`), a compressed
  image whose `dump.erofs` fallback is missing, older than erofs-utils 1.8.5,
  or fails (`ErrErofsToolUnavailable`, `ErrUnreadableRelease`), a file over
  64 KiB (`ErrReleaseFileTooLarge`). Such an image is snosi-shaped and cannot
  be judged; a silent fallback to the booted os-release could be older than
  the staged image and link a revision that breaks the next boot.
- *A `sysext.LinkTargetAt` failure (no image the link step could link, for
  example a target pattern with a compression suffix):* fail closed. The gate
  must not depend on the link step failing later.
- *bootc installed but failing:* fail closed, and only for features whose
  image has the key. bootc runs once per operation, and never when no image
  has the key.
- *bootc not installed:* fall back to the booted `os-release` (not an
  image-based host).
- *Next boot is a queued rollback (`bootc status --json` reports
  `status.rollbackQueued: true`):* the rollback deployment's image version is
  the next-boot version (`SourceRollback`), ahead of the staged deployment. A
  queued rollback without a version is an error: the next boot is known to be
  the rollback, its version is not.
- *Staged deployment is download-only (`status.staged.downloadOnly: true`):*
  bootc will not finalize it at shutdown. Ignore it even if it has a version;
  use the booted `os-release` unless a rollback is queued. When bootc reports
  `downloadOnly: false` or omits the field, the stage can boot next as usual.
- *Next boot is a staged deployment without a version:* fail closed
  (`imagecompat.ErrStagedWithoutVersion`, frostyard/updex#464). The booted
  version can be newer than the staged one (a `bootc switch` to an older or
  another image), so a fallback could link a revision the next boot cannot
  run. bootc 1.16 fills `image.version` from the OCI **manifest annotation**
  `org.opencontainers.image.version`, not from the config label of the same
  name. **The gate therefore needs that annotation on the OS image**: on an
  image without it, every run that needs the check fails for the features
  with the key while an update is staged (the 2026-10-24 host test found
  this on every published snow image; snosi#1125 adds the annotation). After
  the reboot into the staged image the staged entry is gone, the booted
  `os-release` answers, and the feature links.

**Residual risks.** Two are accepted:

- When the staged deployment fails to finalize at shutdown, the host boots the
  old image, but the link is one the staged image allowed. The check cannot
  see that.
- While a feature is blocked, no vacuum runs for it, so each newer blocked
  revision stays staged (about 1 GB for incus) until the host image catches
  up.

`features check` and `features list` run the same gate read-only
(`stagedImageGate`) for a staged image that is newer than the linked one and
not held by a rollback, and show `needs image >= X`. They never download, so
they say nothing about an image that is only published.

### Refresh gate: the running image (ADR-0016)

The link gate above answers "may the next boot run this image". A
`systemd-sysext refresh` asks a different question: it merges into the base
the host runs **now**. On a bootc host `/etc/os-release` and
`/usr/lib/os-release` describe the booted deployment, so
`imagecompat.BootedImageVersion` reads the running image version from them,
without `bootc` and once per operation (`runningImage`, like `nextBootImage`).
A staged deployment that is newer than the booted one can therefore allow a
link the running base cannot run:

```
booted IMAGE_VERSION=20261001000000, staged deployment=20261101000000
sysext UPDEX_MIN_IMAGE_VERSION=20261022021319
link gate (next boot 20261101000000): new enough ──▶ link 2.0.0
refresh gate (running 20261001000000): too old ──▶ keep the link, skip the refresh
```

`refreshGate` (`updex/imagegate.go`) runs before every refresh updex starts:
`UpdateFeatures` without `NoRefresh`, `EnableFeature{Now}`,
`RollbackFeature{Now}`, and `DisableFeature{Now}`. It checks every sysext the
refresh would merge: the operation's own links (`ownPendingLinks`) and the
other pending activations of the host (`pendingActivationLinks`, whose
transfers are kept so the image can be found; deactivations merge nothing and
are skipped). A candidate is every transfer with a usable link
(`LinkedVersion != ""`) whose merged version is not known to equal it
(`RunningVersion != LinkedVersion`, including `unknown` and `""`, the
fail-closed rule). The display flag `TransferStatus.PendingReboot` and the
refresh warning stay narrower: an unknown merged version is neither reported
as pending nor listed in `PendingActivations`. A transfer whose merged or
linked state cannot be read is unsafe too, with the reason `cannot read the
state of <component>`. Each linked image
(`sysext.StagedImageAt` → `imagecompat.ReadExtensionRelease`) is judged by the
same fail-open/fail-closed rules as the link gate, compared with the running
version: key absent or `ErrUnsupportedImage` is safe; another read error is
unsafe; a key the running image does not meet, or a missing or non-numeric
running version, is unsafe. The refresh gate also reports one line without
`--verbose`, with the same shape as the link gate:
`<component>: minimum image <value>, running image <version>`. The link gate
is unchanged, so a link the next
boot can run is still linked; only the immediate refresh waits.

What an unsafe result does differs by command, because only some of them can
leave the host consistent without a refresh:

- `UpdateFeatures` and `EnableFeature{Now}` keep their links and skip the
  refresh: `RefreshSkipped` (`refresh_skipped`) says `<component> needs image
  >= <value> (running image <running>)`, a warning goes to the journal, and
  the next action is a reboot. It is not an error, so the timer's replacement
  (`features update --no-refresh`, which never checks) and an interactive run
  behave the same way.
- `RollbackFeature{Now}` keeps the record and the links and skips the
  refresh, also with `RefreshSkipped`, and says the rollback takes effect at
  the next boot.
- `DisableFeature{Now}` cannot skip its refresh: it unmerges first, so a
  skipped refresh would leave every sysext unmerged. The check runs before
  the `Unmerge`, and an unsafe result refuses the whole command — no drop-in,
  no unmerge, no file removal, no refresh — and asks for a run without
  `--now` and a reboot.
- A dry run reports the same text for the first two and the same refusal for
  a disable, and refreshes nothing.

**Sandbox.** The service runs with `SandboxDirectives` (`ProtectSystem=full`,
`RestrictNamespaces=yes`, `SystemCallFilter=@system-service @mount`). Reading
the image needs only `open` and `pread`; `bootc status --json` runs inside the
same sandbox. bootc needs `@mount` there: for `status` it remounts `/sysroot`
read-write with `mount -o remount,rw` (bootc `open_dir_remount_rw`), and
`@system-service` alone makes seccomp kill that `mount` with `SIGSYS`, so the
gate failed closed on every timer run (frostyard/updex#463, host test of
2026-10-24 on snow with bootc 1.16.8 and the composefs backend). The remount
stays in the service's own mount namespace: `ProtectSystem=` gives the
service one, systemd does not propagate mounts from it back to the host, and
bootc (`ensure_self_unshared_mount_namespace`) sees that it is already in a
namespace other than PID 1's and does not `unshare` (which
`RestrictNamespaces=yes` refuses). It is the same remount that bootc makes in
its own namespace when an administrator runs `bootc status`. Why `@mount`
costs little: updex runs as root, can reach the systemd manager over
`AF_UNIX`, and links images that `systemd-sysext` merges into `/usr`, so the
sandbox contains bugs, not an attacker with code execution in updex. It does
widen the syscalls the whole service may make, not only bootc. updex itself
never calls `mount` and never mounts a sysext image; only the `bootc status`
subprocess remounts `/sysroot`, in the service's namespace. "Does not mount"
in the `imagecompat` section below means updex, not that subprocess. The host test found that no single `@mount`
syscall, and no subset of 7 of them, is enough, so the unit allows the group.
`TestSandboxRunsBootcStatus` (`systemd/sandbox_bootc_test.go`) runs
`bootc status --json` under every `SandboxDirectives` line with
`systemd-run --wait --pipe`; it runs only as root on a host with `bootc` and
`systemd-run`, and skips elsewhere (CI included). An operator repeats it with
`sudo go test -run TestSandboxRunsBootcStatus ./systemd/`. A bootc that the
sandbox blocks shows as the component's `Error` (fail closed).

### Retention (vacuum)

ADR-0016. SDK code builds `sysext.VacuumPaths` with `Client.vacuumPaths()`,
from the client's captured `sysextLinkDir` and `sysextHierarchies`, and never
calls the compatibility wrappers. After a feature's links succeeded, `sysext.VacuumWithReport` (which also
reports the other-suite images) keeps, for
each transfer: the version that the sysext link `<SysextLinkDir>/<link name>`
names (`LinkedVersionAt`); the version merged now, read from the hierarchy
metadata (`readVacuumMergedState`, ADR-0015, over the client's
`sysextHierarchies`); `ProtectVersion=`;
`VacuumPaths.ProtectVersions` (Phase 4 passes the rejected rollback version
here); the legacy `CurrentSymlink` target; and the newest `InstancesMax`
(default 2) versions. Protected versions are kept in addition to the newest
`InstancesMax` (one among the newest counts as one of them), so a host that has linked a new revision but still runs an older one
keeps up to 3 images per transfer. A dangling link protects nothing. The
protected set is read before anything is deleted; a failure to read the link
or the merged state fails the vacuum with every image still on disk, and
`installTransfers` warns (`vacuum failed for <component>: …`) instead of
guessing. A transfer whose `ProtectVersion=` has an empty specifier
(`config.Transfer.ProtectVersionError`, for example `%w` without
`VERSION_ID`) is not vacuumed at all: `planVacuum`, which every vacuum and
plan entry point (also the compatibility wrappers) passes, returns an error
that wraps it and `sysext.ErrProtectVersionEmptySpecifier` (class `config`,
text `…; nothing was removed`) before it reads the staging directory. The
literal part of the value (`1%w` is `1`) is not trusted, because the version
it was meant to protect is unknown. The update is unchanged: the error goes
through the same `vacuum failed for <component>: …` warning, and `Features`
warns that the vacuum of that transfer does not run. `RemoveAllVersionsAt`
(`features disable --now`) removes every version on purpose and never reads
`ProtectVersion=`, so it is not affected. The package-level `Vacuum`, `VacuumAt`, `VacuumWithDetails`,
`PlanVacuumAfterInstall` and `PlanVacuumAfterInstallAt` remain compatibility
wrappers that do not know the link or the hierarchies.

**Other suites (#512).** A target pattern with `%w` (os-release `VERSION_ID`)
selects the running suite's images; a host that switched suite (`bootc switch`,
trixie `13` to forky `14`) has the other suite's images in the same staging
directory. `config` keeps an any-suite variant of each such pattern
(`TargetSection.AnySuitePatterns`, `%w` replaced by `version.SuiteWildcard`, a
NUL byte that no file name and no config text can hold; parsed only by
`version.ParseAnySuitePattern`, whose suite group excludes `_` and whose `@v`
excludes `_`). An image that an any-suite pattern matches and no current
pattern matches is an other-suite image (`otherSuiteImage`, regular files
only). The vacuum keeps the running suite's rule unchanged and, for each other
suite value, keeps the newest version and removes the older ones: a switch back
relinks without a download, and the disk use stays bounded. It never removes
the other-suite image the link points to (by base name), one the merged-state
`origin`/`extensions` names, or a legacy `CurrentSymlink` target; it reads them
before deleting anything. When a hierarchy names the component without its
image path, an unrelated entry cannot resolve it. The vacuum checks loop
backing files across suites, with the pre-update link as a fallback if no
paths are readable. `VacuumReport.OtherSuiteMergedUnknown` describes the
metadata, not whether all the other-suite images stayed.
`VacuumWithReport`/`PlanVacuumWithReport` return the other-suite lists;
`installTransfers` prints each removal and
the dry run fills `UpdateResult.RemovedOtherSuiteImages`.
`RemoveAllVersionsAt` (`features disable --now`) also removes every other-suite
image, so a disabled feature leaves no image of any suite. Its guard checks
every suite that removal matches: after `GetActiveVersionWith`,
`sysext.ActiveOtherSuiteWith` looks for an active other-suite image through
the same signals (`CurrentSymlink`, `origin` path, a versioned name in the
`extensions` list, `/run/extensions`), and one it finds needs `--force`
(`<component> (image <file> of another suite)`). A transfer without
`%w` has no other-suite images.

### Rollback (ADR-0016)

`updex features rollback <name> [--to VERSION] [--now] [--clear]` is
`Client.RollbackFeature` (`updex/rollback.go`). It plans first and changes
nothing when any transfer of the feature blocks it. "The transfers of the
feature" are its *active* transfers with the feature forced enabled
([ADR-0017](../adr/0017-apply-the-feature-activation-rule-in-every-feature-path.md)):
a transfer that waits for another feature is not rolled back and gets no new
entry in the record (an existing rejection of it is kept, see **Record**), and a
feature with no active transfer fails with `feature '<name>' has no active
transfers to roll back`:

- **Target.** Per transfer, the newest staged version older than the linked one
  (`sysext.StagedVersionsAt`, `LinkedVersionAt`, `version.Compare`), or `--to`
  for all. With several transfers each one goes to its own newest older version
  (a feature's transfers share a revision in practice, but the rule must not
  invent a common version when they differ). A missing link, a missing staged
  version, a target equal to or newer than the linked version: the error lists
  every blocking transfer.
- **Record.** `<RollbackDir>/<feature>`, JSON, `format` 1: `{"format":1,
  "feature":…,"created":…,"rejected":{"<component>":"<version>"}}`. One rejected
  version per transfer: the version rolled back from, or a higher one an earlier
  record already holds, so a second rollback never lowers the hold. JSON with an
  explicit `format` lets a later updex change the shape while an older one fails
  closed on it. Written with a temp file plus rename after `Lstat` checks of the
  directory and file; the feature name goes through `catalog.ValidateSysextName`
  first. The record names only the rolled-back feature; its hold covers every
  feature that shares a transfer with it: those features are held, and only the
  rolled-back feature advances the shared transfers (see "Update path"). A
  rollback adds or raises entries for the active transfers only, but it keeps an
  existing entry of an inactive associated transfer (`preservedRejections`,
  without a link change; a dry run says so in one reporter line per entry), so
  enabling a requisite feature later cannot link a rejected version. An entry for
  a component that is no associated transfer is dropped.
- **Order.** Record first, then the links (`linkAllOrNone` with
  `sysext.LinkVersionAt`), then the optional refresh. A crash between the record
  and the links leaves a hold on the current link, which is harmless; the other
  order would leave a rolled-back link that the next update undoes. A link
  failure restores the links (Phase 1 snapshot/restore) and the previous record.
- **Update path.** A transfer can belong to several features (`Features=` OR,
  `RequisiteFeatures=` AND), so `installTransfers` reads not only the record of
  the feature it processes but every record that applies to the transfers it
  acts on (`collectRollbackHolds`): the record of each feature that names one of
  them, enabled or not, each read once per call. "The transfers it acts on" are
  the feature's *active* transfers ([ADR-0017](../adr/0017-apply-the-feature-activation-rule-in-every-feature-path.md)):
  a transfer that waits for another feature is never passed to
  `installTransfers`, so a record that applies only to it does not hold the
  feature. `Features`, `CheckFeatures` and `RollbackFeature` use the same set,
  so `list`, `check` and `update` agree, and a rollback records only the active
  transfers (an existing rejection of an inactive associated transfer stays in
  the record, see "Rollback"). For a component that several records
  reject, the highest rejected version wins (`version.Compare`). An unreadable
  applicable record fails closed for that feature only (nothing downloaded or
  linked, an error on every transfer, naming the feature whose record failed).
  **Only the feature that wrote a record advances the transfers its record
  names.** When a record of another feature G applies, the whole feature is
  held: no download, no link, `UpdateResult.Held`, and `NextActionMessage`
  `held by rollback of grp: it advances only when grp updates (or run 'updex
  features rollback --clear grp')`. G's transfers link all or none and its
  record is deleted only after that link, so the hold keeps the rolled-back
  feature whole in every processing order and after any download or link
  failure in G; a sharing feature never links an image G staged in a failed
  run. The hold lasts while the record exists, also when G is disabled or
  masked. When a record is deleted is in `deleteFinishedRollbackRecords` and
  `clearRollback` (`updex/rollback.go`). If two features that
  share a transfer both have a record, each holds the other until one record is
  cleared.
  For G's own record, a record still holds when any component it rejects has no
  available version newer than the rejected one (`rollbackHoldReason`). That
  covers every component the record names, also one outside the feature's
  transfers: its transfer is looked up in the loaded domain and its versions
  are read through the call's manifest cache. A component without a transfer in
  the domain, or whose versions cannot be read, holds too (fail closed); a
  version lookup that fails is an error for the feature, like an unreadable
  record. When the record still holds, the whole feature is held: no download,
  no link, so the stage step's "already staged, relink" branch can never point
  the link back at the newest staged image, which is the rejected one. Held is
  a result state (`UpdateResult.Held`, `RejectedVersion`, and
  `NextActionMessage`), not an error; a transfer held only because another
  component of the record has not advanced says so (`held by rollback of grp:
  beta has no version newer than 2.0.0`). A newer revision is staged and linked
  together as usual only when the feature's own record does not hold; the
  vacuum then runs with the rejected version in `VacuumPaths.ProtectVersions`,
  and afterwards the record is deleted when every version it rejects is behind
  a link now (`sysext.LinkedVersionAt`; a component of the record outside this
  feature's transfers is looked up in the loaded domain, and a record whose
  component has no transfer or no readable link stays).
  `deleteFinishedRollbackRecords` deletes only the processed feature's record,
  so a record is deleted only by an update of the feature that owns it.
  `EnableFeature{Now}` shares this path.
- **Status.** `TransferStatus.RollbackRejected` and `CheckResult.RollbackRejected`
  (JSON `rollback_rejected`), from the same `collectRollbackHolds`, for every
  feature that shares the transfer; `UpdateAvailable` is false while the newest
  version is not newer than the rejected one. `RollbackHeldBy` (JSON
  `rollback_held_by`) names why the record holds the transfer although it could
  advance, from the same decision the update path makes: the record component
  with no newer version for the feature's own record
  (`rollbackHoldReason`), or `<owner>: it advances only when <owner> updates
  (or run 'updex features rollback --clear <owner>')` for a record of another
  feature (`rollbackHolds.ownersOtherThan`). `UpdateAvailable` is false while
  it is set. `Features` reads manifests only when the feature's own record
  applies, because its hold needs the newest versions; a record of another
  feature is decided without them, and both status calls stay read-only. The
  CLI marks the transfer `held (rejected X)` or `held (by rollback of …)` in
  `features check` and with a `HELD BY ROLLBACK:` footer in `features list`.
- **`--now`** refreshes through the runner after listing the other pending
  activations; without it the rollback applies at the next boot. A failed
  refresh keeps the record and the links and advises a reboot, not a plain
  `systemd-sysext refresh`, which runs no `systemd-sysusers` (#479). `--clear`
  deletes the record and changes no link; a missing record is success.
- **CLI.** Root is required except with `--dry-run`. The command takes the
  operation lock like every mutating command.

### Operation lock

Which operations take the operation lock, and when, is in the callers of
`Client.lockMutation` (`updex/lock.go`). It is an exclusive, non-blocking
`flock` on `RuntimePaths.LockPath` (default `/run/updex/lock`,
`updex.DefaultLockPath`), taken by `acquireLock`. When the lock is taken, the
operation returns an error
wrapping `updex.ErrBusy` (`another updex operation is running`); updex never
waits. `acquireLock` creates the parent directory (0755) and the file (0600),
both set explicitly so they do not depend on the process umask
(`dirmode.MkdirAll` in `internal/dirmode`: `mkdirat`/`openat`/`fchmod` through
directory descriptors; the chmod runs only in a parent owned by the effective
user or root that group and others cannot write, or that has the sticky bit). It
`Lstat`s both first, refuses a symlink or non-regular file, and opens with
`O_NOFOLLOW` (ADR-0005). The kernel drops the lock when the process exits, so
there is no stale lock, and `/run` is cleared at boot. The CLI turns
`ErrBusy` into exit status 0 with one stderr line only for `features update`
when `INVOCATION_ID` is non-empty (systemd sets it for every service; the
packaged timer runs exactly `updex features update --no-refresh`, so it cannot
take a flag); in an interactive shell it is an error and the exit status is
non-zero. The lock covers `systemd-sysext refresh` as well. The sandboxed
service (`ProtectSystem=full`) can write `/run`.

### Unreachable sources and the last-run record: where the code is

The rules are in [ADR-0018](../adr/0018-skip-an-update-run-when-every-source-is-unreachable.md),
[sdk-api.md](../specs/sdk-api.md#unreachable-sources-and-errsourcesunreachable)
and [the record spec](../specs/last-run-record.md). `isUnreachable` is in
`updex/unreachable.go`, next to the per-run `sourceTracker` and its transport
(`sourceTrackerTransport`). The CLI's two skips ask `runningUnderSystemd()`
(non-empty `INVOCATION_ID`), and `skipUnreachable`
(`cmd/updex/features_run.go`) also checks `!featureUpdateSuiteSwitch`. In
`updateFeatures` the record is written by a `defer` registered after `defer
release()`, so the lock holder writes before it releases; `UpdateFeatures`
writes only for a run without the lock, and `lastRun.written` keeps it to one
write. A failed transfer's version is `transferInstall.attempted`;
`installOutcome` and `UpdateResult.Version` do not change. `previousLastOK`
carries `last_ok`. The collateral `not linked` error is `errNotLinked`.

Elsewhere: the refresh gate lists the host's other activations with
`pendingActivationLinks` plus `activationLinks`; a record of another feature
holds through `holdFeatureOwnedBy`, and `rollbackHoldReason` looks up a
component outside the feature in `installFeatureOptions.Domain`.

### Directory modes

System directories used across accounts must remain traversable under a
restrictive umask. A root run under umask `0077` or `0027` used to leave
`0700` or `0750` directories that other users could not read when running
`features list`, `features check`, or `components` (updex#524, PR #525).

| Directory creation site | Permissions expectation |
| --- | --- |
| `updex/lock.go` (`acquireLock`), `updex/rollback.go` (`writeRollbackRecordBytes`), `updex/lastrun.go` (`storeLastRun`) | Create missing lock, rollback and last-run directories with `0755` permission bits in trusted parents. The lock file itself remains `0600`. |
| `updex/catalog.go` (`CatalogAdd`, `fileSnapshot.restore`, `filesystemEntrySnapshot.restore` for both regular files and symlinks) | Create the component directory (`/etc/sysupdate.<component>.d`) and recreate missing parents during rollback with `0755` permission bits in trusted parents. Restoring a file's mode is separate from creating its parent. |
| `updex/features.go` (`writeFeatureDropIn`), `download/download.go` (`Download`), `sysext/manager.go` (`linkImageAt`) | Create missing feature drop-in, download staging (`/var/lib/extensions.d`), and sysext link (`/var/lib/extensions`) directories with `0755` permission bits in trusted parents. |
| `catalog/cache.go` (`saveListCache`) | The catalog list cache is per-user, not a shared system directory. `os.MkdirAll` requests `0755` subject to umask (`0700` under `0077`). No cross-user access is required; cached listings contain public data, so this is not a confidentiality guarantee. |
| `cmd/updex/units.go` (`writeUnits`) | The output directory is build staging, not `/usr/lib/systemd/system`. `os.MkdirAll` requests `0755` subject to umask (`0700` under `0077`). The generator and packager use the same account. The generated and packaged **files** have explicit mode `0644`; the staging directory is not shipped. |
| `scripts/units.sh`, `scripts/completions.sh`, `scripts/manpages.sh` | The release hooks create same-user build staging with `mkdir` subject to umask (`0700` under `0077`). Packaging consumes the files, not these directories. |
| `scripts/units-check.sh` | The verifier uses a private `mktemp -d` tree (`0700` under `0077`) and `mkdir -p` subject to umask inside it. Nothing in that temporary root is installed. |

The system directory callers use `dirmode.MkdirAll` in `internal/dirmode`.
It uses `mkdirat`/`openat`/`fchmod` through directory descriptors and only
chmods a new directory in a trusted parent (see "Operation lock"). In an
untrusted parent the new directory keeps the umask-applied mode. Existing
directories keep their modes, and new directories keep inherited setgid bits.
The raw `os.MkdirAll` callers also leave existing directories alone.

### Reading a sysext's extension-release without mounting (`imagecompat/`)

ADR-0016 ("Minimum image version") needs one value from inside a downloaded
image: `UPDEX_MIN_IMAGE_VERSION` in `usr/lib/extension-release.d/extension-release.<name>`.
The obvious tools are wrong for it: the image is untrusted input, and
`systemd-dissect`, `mount` or a loop device would hand it to the kernel's
filesystem code as root before updex decides whether to link it. The
auto-update service also has `RestrictNamespaces=yes` (see
`systemd.SandboxDirectives`; its `@mount` exists only for bootc, see
"Sandbox" above). `imagecompat.ReadExtensionRelease` therefore reads the file
in pure Go, with plain `ReadAt` on the staged file:

1. `Lstat` and `O_NOFOLLOW` open; refuse anything that is not a regular file.
2. Look for a GPT header at LBA 1 for 512-byte sectors, then for 4096-byte
   sectors (`EFI PART`). A GPT is validated before it is trusted: header size,
   header CRC32, entry count (at most 256) and size (128 to 1024, multiple of
   8), the entry array inside the file, the array CRC32. Every used partition
   inside the file becomes a candidate (at most 16 are opened); no GUID filter,
   because snosi uses the root partition types but another builder may not.
   Without a GPT, the whole file is the candidate (a bare EROFS image).
3. Read each candidate that has the magic. An uncompressed filesystem is
   opened with `github.com/erofs/go-erofs` through an `io.SectionReader` (so
   the filesystem cannot read outside its partition); the first candidate
   that has `usr/lib/extension-release.d` wins. go-erofs refuses a compressed
   filesystem (`unsupported compressed filesystem`), so a compressed
   candidate is read with the erofs-utils `dump.erofs` program instead, which
   prints a file out of an image without mounting it.
4. Pick the file: the only regular `extension-release.*`, else the one named
   `extension-release.<name>`; read it with a 64 KiB cap and parse it with
   `ParseOSRelease`. Both readers apply these rules.

**Compression, decided from the superblock, not from an error message.** The
candidate is compressed when the EROFS superblock's `feature_incompat` (a
little-endian uint32 at byte 80) has `EROFS_FEATURE_INCOMPAT_LZ4_0PADDING`
(0x1) or `EROFS_FEATURE_INCOMPAT_COMPR_CFGS` (0x2), or when
`available_compr_algs` (a little-endian uint16 at byte 84, a union with
`lz4_max_distance`) is not zero. mkfs.erofs writes `feature_incompat=0x1,
available_compr_algs=0xffff` for lz4/lz4hc and `0x3, 0x8` for zstd, and
nothing for an uncompressed image. Reading the fields is deterministic and
does not depend on go-erofs' wording. An uncompressed image always takes the
pure-Go path: all frostyard sysexts are uncompressed, so the fallback only
runs for an image that would otherwise fail.

**The `dump.erofs` fallback.** `imagecompat.ErofsDumpRunner` is the seam.
`DefaultErofsDumpRunner` runs the real program found in `PATH`;
`updex.ClientConfig.ErofsDumpRunner` carries one runner per client, and the
link gate, the refresh gate and the status reads (`features list`,
`features check`) all pass it to `imagecompat.ReadExtensionRelease`. The
command is `dump.erofs --offset=<partition offset> --cat
--path=/usr/lib/extension-release.d/extension-release.<name> <image>`; the
name comes from `dump.erofs --offset=<n> --ls
--path=/usr/lib/extension-release.d <image>` first, so a directory or a
symbolic link named like the release file is never printed as the file.

The subprocess is bounded and cancellable:

- `exec.CommandContext` with the caller's context kills it, and
  `WaitDelay` (2 s) keeps a killed tool that still holds the pipe from hanging
  the caller; one command is also capped at two minutes, because the timer
  runs with no deadline of its own. No shell is used.
- The environment is minimal: `PATH` and `LC_ALL=C`, so the messages and the
  version line have one form whatever the caller's locale.
- Output limits: 64 KiB for `--cat` (the same as `MaxReleaseFileSize`,
  beyond which the read is `ErrReleaseFileTooLarge`), 256 KiB for `--ls`
  (`MaxErofsDumpListSize`), 4 KiB for `-V`. Over a bound fails closed.
- erofs-utils prints some failures on stderr and still exits 0 (a missing
  inode is `<E> erofs: read inode failed @ <path>`), so a stderr line that
  starts with `<E>` is an error; `<W>` lines are ignored.
- `dump.erofs -V` runs before the first use and must report at least
  `ErofsUtilsMinVersion` (1.8.5, which added `--cat`; `--offset` and `--ls`
  came with 1.8). An older or unparseable version fails closed with
  `dump.erofs <version> is too old; erofs-utils >= 1.8.5 is required to read
  compressed EROFS images`.
- Every name that `--ls` lists is validated before it reaches a path:
  printable ASCII, no `/`, at most 255 bytes; `../x` or `a/b` fails closed.
- `dump.erofs` opens the image path itself, so after the read the path must
  still name the file the caller opened (`os.SameFile`); a swap fails closed.

An image that is not GPT-with-EROFS or bare EROFS (for example squashfs)
returns `ErrUnsupportedImage`; the caller decides. A compressed EROFS image
is not an unsupported image: it is read through the fallback, and a host
without a new enough `dump.erofs` fails closed with `ErrErofsToolUnavailable`
rather than skipping the check. The image's SHA256 was verified earlier, but
both readers treat it as untrusted: a parser panic in go-erofs is turned into
an error and every fallback output is bounded and validated, so one bad image
cannot end the run for the other features.

`NextBootImageVersion` does not mount either: it runs `bootc status --json`
([bootc's `Host` schema](https://github.com/bootc-dev/bootc/blob/v1.16.8/docs/src/host-v1.schema.json))
and takes, in order: `.status.rollback.image.version` when
`status.rollbackQueued` is true; else `.status.staged.image.version` when
`status.staged` is not null and `status.staged.downloadOnly` is not true;
else the booted `IMAGE_VERSION` from `os-release`. A queued rollback or a
staged deployment due to boot next without an image version is an error
(`ErrStagedWithoutVersion` for the staged one), never a fallback. A missing
bootc falls back; a bootc or JSON parse failure does not (fail closed).
`CheckMinImageVersion` compares digit strings as numbers without conversion.

### Feature check (end-to-end)

`CheckFeatures` never writes; it resolves the newest available version exactly as the update path does, then compares it with the version the host actually runs.

- `CurrentVersion` comes from `sysext.LinkedVersionAt` when the systemd-sysext link `<SysextLinkDir>/<component>.<ext>` resolves: that link is what systemd-sysext merges, so it is authoritative. This matters because a second updater on the same host (for example `systemd-sysupdate`) can stage a newer image in `/var/lib/extensions.d` and move its own legacy `CurrentSymlink` to it without touching the link updex made; comparing against staging then reported `Up to date` while the host kept running the older image.
- When no usable link exists — absent, not a symlink, dangling, or naming an image the transfer's target patterns do not match — `CurrentVersion` keeps the staging-based value `sysext.GetInstalledVersions` reports (legacy `CurrentSymlink` target, else newest staged file). `GetInstalledVersions` itself stays staging-based: `stageTransfer` depends on that to recognise a staged image and skip its re-download.
- `UpdateAvailable` is `version.Compare(newest, CurrentVersion) > 0` over that value, so an older linked image against a newer available one reports an update, which the next `features update` resolves by relinking without a download.
- A link-inspection failure (a failed `Lstat`/`Readlink`, or an unusable target pattern) is reported as that component's `CheckResult.Error` (`failed to inspect sysext link: …`) with `NewestVersion` kept, the same partial-results shape as a manifest failure.

### Status: running and linked (ADR-0016)

Two different things can be called "the version of a sysext", and they differ for a while after every update:

- **running** — what systemd-sysext merged at its last merge or refresh. Only the `.systemd-sysext` metadata under the hierarchies (`/usr`, `/opt`; the client's `sysextHierarchies`) says so ([ADR-0015](../adr/0015-detect-merged-sysexts-from-hierarchy-metadata.md)). `sysext.MergedVersionIn` reads just that, so a legacy `CurrentSymlink` or an image in `/run/extensions` (both count as "active" in `GetActiveVersionWith`, which exists to guard destructive operations) does not count as merged. `unknown` is a valid value.
- **linked** — what `<SysextLinkDir>/<component>.<ext>` names (`sysext.LinkedVersionAt`). The next boot, or the next `systemd-sysext refresh`, merges it.

`updex/status.go` holds `TransferStatus` (both values per transfer), the pending rule, and the refresh-warning helpers. `Features` attaches a `TransferStatus` to every `FeatureInfo` (enabled or not); `CheckFeatures` copies the values into `CheckResult` (`running_version`, `linked_version`, `pending_reboot`) and keeps `current_version` as before (link, else staging). Unreadable state is local to one transfer: a warning in `Features`, that row's `Error` in `CheckFeatures`.

*Pending reboot* means linked is non-empty and differs from running. It is not asserted when running is `unknown` (no comparison is possible) or when the state could not be read. The CLI shows it as a `PENDING REBOOT:` footer under the `RUNNING`/`LINKED` columns of `features check` and `features list`.

The same helper drives the **refresh warning**: a refresh activates every pending link, not only the operation's own, so `UpdateFeatures` (without `--no-refresh`), `EnableFeature --now` and `DisableFeature --now` list the *other* pending transfers (those outside the operation's own transfers, matched by link name; both activations, a link that names a version not running, and deactivations, a merged sysext with no link, which the refresh unmerges) through the reporter before refreshing, and put them in `PendingActivations` on the result. With `--dry-run` the same list says what would be activated. The domain is the whole host even for a `--component` run, or a run under a `Definitions` override. `DisableFeature` reads it before `Unmerge`, which clears the merged state. See `docs/specs/sdk-api.md` ("Refresh warning") for the exact rules. The timer path (`--no-refresh`) never lists anything because it never refreshes.

### Enable/disable feature

`00-updex.conf` is the single drop-in updex owns; administrator drop-ins
always override and always survive (decision recorded in
[ADR-0004](../adr/0004-single-updex-drop-in.md)).

- **Enable**: Creates drop-in at `/etc/sysupdate.d/<name>.feature.d/00-updex.conf` (or `/etc/sysupdate.<component>.d/<name>.feature.d/00-updex.conf` for a component-scoped feature — see "Components" above) setting `Enabled=true`. With `--now`, also downloads extensions immediately. The write (`writeFeatureDropIn`, shared with disable) follows [ADR-0005](../adr/0005-transactional-writes-lstat-checks.md): the `<name>.feature.d/` directory is `os.Lstat`-checked and created only when absent — a symlink or a file at that path is refused (`drop-in directory … exists and is not a directory; remove it manually`) rather than descended into; the drop-in path is checked with `managedFileExists` (`updex/fsguard.go`), so a symlink there (dangling or live) is refused (`… is not a regular file …`) rather than written through; and the file is written as a fresh 0644 regular file via temp-file-plus-rename in the drop-in directory (`writeManagedFile`), so the write itself never follows a link that appears between check and write and a failure leaves no truncated file or temp debris. `CatalogAdd`'s follow-up `EnableFeature{Now}` surfaces the same errors and rolls back.
- **Disable**: Creates drop-in setting `Enabled=false` at the same scoped path, through the same guarded write. Without `--now`, `removeOwnLinks` runs only in the default domain ([ADR-0028](../adr/0028-remove-a-features-own-links-on-disable.md)). With `--now`, calls `Unmerge()`, removes symlinks from `/var/lib/extensions/`, and deletes all versioned files. Before removal, `DisableFeature` treats an image as active when `sysext.GetActiveVersionWith` finds it through any of three signals, in order (decision recorded in [ADR-0015](../adr/0015-detect-merged-sysexts-from-hierarchy-metadata.md)): (1) a legacy transfer `CurrentSymlink`; (2) the merged-state metadata systemd-sysext records in each captured `RuntimePaths.SysextHierarchies` entry (production default `/usr`, `/opt`) under `.systemd-sysext/`: the `origin` JSON for systemd 258 and newer (its `extensions.<name>.path` base name yields the version), and when `origin` is absent, malformed, or does not name the image, the older `extensions` name list is also checked (which yields `unknown` because it records no version); and (3) an entry in the client's captured `RuntimePaths.RunExtensionsDir` (production default `/run/extensions`, a systemd-sysext image *search* directory whose image is merged on the next refresh — it is not a merged-state record). The `/var/lib/extensions` link is not an active signal: it makes an image available for a future merge but does not prove the image is currently merged. `--force` is required when any active signal matches. Because the removal deletes the images of every suite (#512), `sysext.ActiveOtherSuiteWith` then checks the same signals with the any-suite patterns, and an active image of another suite needs `--force` too (`<component> (image <file> of another suite)`; a read error is `merge state unknown`). The guard fails closed: when the active-state check returns an error (for example an unreadable hierarchy), the component is listed as `merge state unknown` and `--force` is required, with the error still reported as a warning. Forced removal reports that a reboot is required. The closing `systemd-sysext refresh` (re-merging the remaining extensions) is the one step that runs after `Unmerge()` has already detached everything: if it fails, `DisableFeature` returns `sysext refresh failed: …` with `RefreshError`/`Error` set, `Success=false`, `Unmerged=true` and `RemovedFiles` still recorded, and a `NextActionMessage` stating that the remaining extensions may be unmerged and a manual `systemd-sysext refresh` (or reboot) is required — the CLI prints that and exits non-zero instead of the reboot hint. Only that failure says the extensions may be unmerged: when the error wraps `sysext.ErrActivationIncomplete` (the remaining extensions merged, only `systemd-sysusers` failed), the message says they are merged, that the activation did not finish, and that a reboot finishes it.

### Auto-update daemon

The daemon links new revisions but never activates them: a run is
`updex features update --no-refresh`, and a new revision takes effect at the
next boot. The decision is [ADR-0016](../adr/0016-automatic-sysext-updates-apply-at-next-boot.md),
which supersedes [ADR-0007](../adr/0007-daemon-stages-never-activates.md).

- **One source for the unit text.** `updex.DaemonUnits()` returns the
  `systemd.TimerConfig` and `systemd.ServiceConfig`. `daemon enable` and the
  release build both render them with `systemd.GenerateTimer`/`GenerateService`,
  so the packaged files and the files `daemon enable` writes cannot drift
  (`updex/units_hook_contract_test.go` compares them byte for byte).
- **Packaged units.** The `frostyard-updex` package installs
  `/usr/lib/systemd/system/updex-update.timer` and `.service`, disabled (no
  maintainer script enables them). The hidden `updex-cli units --output-dir DIR` command writes
  them, `scripts/units.sh` runs it as a GoReleaser `before.hooks` entry (next to
  `completions.sh` and `manpages.sh`; output in the gitignored `units/`), and
  `nfpms.contents` installs them with mode 0644. Both `make ci` and the CI
  `units` job run `make test-units-check` and `make units-check`, which requires
  `systemd-analyze` and verifies the generated units inside a temporary root
  containing `/usr/bin/updex`, without privileges. Non-zero status and output
  containing `updex-` fail (including unknown-key warnings). The nightly checks the
  `.deb` listing (`scripts/check-deb-units.sh`, `snapshot.yml`).
- **The units.** Service: the sandboxed `oneshot` (`SandboxDirectives`),
  `ExecStart=/usr/bin/updex features update --no-refresh`,
  `Wants=`/`After=network-online.target` and `ConditionACPower=true` (a host on
  battery skips the run; a host without a battery always runs), and
  `TimeoutStartSec=2h` (a backstop: systemd stops a stuck run, which releases
  `/run/updex/lock`; per-request timeouts and ADR-0008's bounded retries end a
  normal run long before). An offline host can still reach
  `network-online.target`. A run that no source answered is a skip
  ([ADR-0018](../adr/0018-skip-an-update-run-when-every-source-is-unreachable.md)):
  `UpdateFeatures` wraps `updex.ErrSourcesUnreachable` only when every failed
  transfer failed with a network error and no HTTP request of the run got a
  response (a dial error only for a network cause, never a local `EMFILE` or
  `EACCES`), and the CLI, under systemd only, prints the normal output and
  warnings, adds one skip line and exits 0, so the unit does not stay `failed`. A partial failure,
  a source that answered with an error status, a verification failure, a
  failed refresh and a cancelled run still exit non-zero, and so does
  `features update --suite-switch` (text and `--json`): its exit 0 would stop
  the bounded retry of `updex-suite-switch.service`
  ([ADR-0022](../adr/0022-retry-a-failed-suite-switch-run-at-boot.md)). Timer:
  `OnCalendar=*-*-* 00/6:00:00`, `RandomizedDelaySec=3600s`, `Persistent=true`,
  `[Install] WantedBy=timers.target`. `systemd.ServiceConfig` gained `Wants`,
  `After` and `Conditions` (`[]string`; `Conditions` are whole directive lines),
  `TimeoutStartSec` (a string written after `ExecStart`),
  and both configs a `Comment` (first line `# <Comment>`); a config that sets none
  of them generates the same text as before.
- **Suite switch at boot** ([ADR-0021](../adr/0021-link-the-running-suites-images-at-boot-after-a-suite-switch.md)).
  After a suite switch (`bootc switch`, trixie 13 to forky 14), a transfer whose
  target pattern has `%w` still links the old suite's image on the first boot,
  and systemd-sysext refuses it. `updex.SuiteSwitchUnit()` is
  `updex-suite-switch.service`, packaged and generated beside the timer units:
  a `oneshot` that runs `updex features update --suite-switch` once per boot,
  `Wants=`/`After=network-online.target`, `Before=updex-update.service`,
  `DefaultDependencies=no` (so `multi-user.target` does not wait for it),
  `[Install] WantedBy=multi-user.target`, and only
  `systemd.RefreshSandboxDirectives`: it refreshes, and a private mount
  namespace would hide the merged images from the host. The run
  (`UpdateFeaturesOptions.SuiteSwitchOnly`) reads, without the lock, which
  enabled features have a link that `sysext.LinkedOtherSuiteAt` names as
  another suite's image (the target matches `Target.AnySuitePatterns` and not
  the current pattern). None: nothing happens and nothing is written. Some:
  the run takes the lock and selects again before any download (an empty
  selection then writes nothing either), then a named update of exactly those
  features, through every gate, then the refresh. A domain load failure goes
  to the locked path and is recorded (class `config`). The refresh runs only
  when nothing else is pending and the host's pending state is known
  (`suiteSwitchWaiting` over `pendingActivationLinksHost`, which also returns
  the error of the host-wide definitions read that `pendingActivationLinks`
  only warns about): another pending activation (an update the timer linked
  earlier on this boot, ADR-0016), a pending deactivation (merged, not
  linked), a state that cannot be read, or host definitions that do not load
  make the run keep its links and report `RefreshSkipped` instead. `systemd.ServiceConfig` gained `Before`, `UnitDirectives`,
  `Directives` and `WantedBy`, and `systemd.Manager` gained `InstallService`
  for a unit that no timer activates.
- **Bounded retry of the suite-switch run** ([ADR-0022](../adr/0022-retry-a-failed-suite-switch-run-at-boot.md)).
  A failed run (no image of the new suite yet, no usable network, a busy
  lock, a timeout) restarts. The CLI's skips under systemd (exit 0) for a
  busy lock (ADR-0016) and for unreachable sources (ADR-0018) do not apply to
  `--suite-switch`, so those runs fail and restart too: `Restart=on-failure` and `RestartSec=5min` in
  `[Service]` (in `Directives`, before `RefreshSandboxDirectives`), and
  `StartLimitIntervalSec=12h` with `StartLimitBurst=4` in `[Unit]` (in
  `UnitDirectives`): 1 start and at most 3 retries in the window, then the
  unit is failed with `start-limit-hit` until the next boot or
  `systemctl reset-failed`. The generator did not change, and the timer units
  are byte for byte the same. Boot does not wait: `DefaultDependencies=no`
  stays, the unit is ordered before no boot target, only `WantedBy=` installs
  it, and nothing `Requires=` it; between tries the unit is
  `activating (auto-restart)` with no queued job. `Before=updex-update.service`
  orders only jobs that are queued together, so a retry and a timer run can
  overlap; the lock decides (the timer skips a busy lock under systemd, the
  suite-switch run fails and counts 1 more start, so busy retries end at the
  limit within about 15 minutes). A timer run that links the running suite's
  image between tries makes the next try a no-op (exit 0, no refresh); the
  feature then merges at the next boot. The limit is a fixed window from the
  first start, so it bounds hung runs only when the window is longer than
  `StartLimitBurst` × (`TimeoutStartSec` + `RestartSec`) = 4 × 2h05m = 8h20m:
  with 12h the 5th start falls inside the window and is refused (with 6h a new
  window would begin and the retries would never end).
  `TestSuiteSwitchUnitRetryIsBounded` and the units contract test check that
  inequality.
- `updex daemon enable`: when the manager's `PackagedUnitPath` has
  `updex-update.timer`, it runs `systemctl enable` then `start` (the same as
  `enable --now`) and writes nothing; unit files already in `/etc/systemd/system`
  are reported as overriding the packaged ones. Otherwise (an updex binary
  installed without the package) it refuses when `/etc` unit files already exist,
  else writes both units there with the first-line marker
  `# Generated by updex daemon enable; updex daemon disable removes this file.`,
  reloads systemd, enables and starts the timer. Enabling a masked timer fails
  with systemctl's error. It also enables (never starts)
  `updex-suite-switch.service`: the packaged one when it exists and is not
  masked, else the one it writes with the marker.
- `updex daemon disable`: stops and disables the timer, removes only the
  `/etc/systemd/system` unit files that updex wrote, then reloads systemd. A file
  is updex's when its first line is the marker, or when its whole content equals
  one of the frozen ADR-0007 texts that earlier releases wrote without a marker
  (`updex/daemon_legacy.go`: the daily timer, and the sandboxed and unsandboxed
  service). The match is exact on purpose: an edited or differently shaped file is
  kept and named in `DaemonActionResult.KeptFiles` and the message, since deleting
  a file that updex cannot prove it wrote could remove an administrator's unit or
  one that the OS image ships in `/etc`. Every file is checked with `os.Lstat`; a
  directory or other non-regular file is refused and left alone
  ([ADR-0005](../adr/0005-transactional-writes-lstat-checks.md)). A symlink to
  `/dev/null` is the one exception: it is a systemd mask, so disable classifies it
  as masked, never removes it, and reports it in `DaemonActionResult.MaskedFiles`
  and in the message with the command that undoes it (`systemctl unmask
  <unit>`). A mask is how an operator keeps automatic updates off across image
  updates. The packaged units are never touched. A disable with only packaged
  units stops and disables the timer; the opt-out that survives image updates is
  `systemctl mask`.
- `updex daemon status`: `Installed` means a timer file exists in either directory.
  `Source` is `etc` when the timer file in use is in `/etc/systemd/system` (it
  overrides the packaged one), else `packaged`; `Masked` is true when that timer
  file is a symlink to `/dev/null`, and a masked timer reports no `Schedule`
  because it never fires; `UnitFiles` lists the files in use and `Schedule` is the timer's effective
  `OnCalendar` schedule: the `TimersCalendar` property that `systemctl show`
  reports, so administrator drop-ins such as
  `/etc/systemd/system/updex-update.timer.d/*.conf` and the reset meaning of an
  empty `OnCalendar=` count, or, when systemd cannot report it (a runner
  without `Show`, a failing query, no calendar trigger), the schedule computed
  from the timer file in use plus its drop-ins in `/etc`, `/run` and the
  packaged directory, by systemd's rules (`OnCalendar` appends inside `[Timer]`,
  an empty value clears the list, and a drop-in name in a higher-priority
  directory hides the same name below). The
  next run and last run come from `systemctl show -p PROPERTY --value`, one call
  per property through the `systemd.ShowRunner` interface (an optional runner
  interface, like `ContextSystemctlRunner`; a runner without it leaves them
  empty): the timer's `NextElapseUSecRealtime` (`NextRun`) and the service's
  `ExecMainExitTimestamp` (`LastRun`) and `Result` (`LastResult`), all as systemd
  prints them. An empty value, `n/a` and `0` mean none: `NextRun` is empty when
  nothing is scheduled, and `LastRun` and `LastResult` are empty when the service
  has not run since boot (`Result` is `success` for a service that never ran, so it
  is read only when `LastRun` is set). A failed query fails the command, as for the
  enabled and active queries. Independently, `DaemonStatus` reads the persistent
  last-run record at `RuntimePaths.LastRunPath` before checking for a timer:
  `LastUpdate` (`last_update` in JSON) includes the run outcome, refresh state,
  and feature/transfer results, also for manual updates and after reboot.
  The reader uses Lstat, a non-following non-blocking open, an identity check
  and a 1 MiB bound, without locks or writes. Absent files and unknown formats
  mean no record; unknown enums become `other`. Invalid or unreadable records
  set `LastUpdateError` (`last_update_error`), without failing status. The CLI
  lists unsuccessful features with class and version and escapes non-printable
  strings.
  Each record entry also carries `last_ok`: the feature's own `at` when its
  outcome is `updated`, `current`, `held_by_rollback` or `needs_image`, else the
  value carried from the previous record, so a format 1 record written before the
  field existed still gives the `at` of its ok entry. From it `DaemonStatus`
  computes `StaleFeatures` (`stale_features` in JSON): every entry of the record
  that is enabled and unmasked now (a quiet read-only domain load; a load that
  fails counts every entry) and whose `last_ok` is older than `LastOKWarnAge`
  (7 days), or that has none and is `failed` or `skipped_unreachable`. The CLI
  prints `last ok <time>` or `never ok` on an unsuccessful feature line, then one
  `Warning:` line per stale feature. That is what makes a source that fails for
  ever visible, which the skip of
  [ADR-0018](../adr/0018-skip-an-update-run-when-every-source-is-unreachable.md)
  would otherwise hide. The shared exported record types preserve the writer's
  JSON shape
  and behavior; see [the record spec](../specs/last-run-record.md) and
  `updex/lastrun_status_test.go` / `cmd/updex/daemon_status_test.go`.
- `--dry-run` on `daemon enable`/`daemon disable` passes `DryRun` into the SDK options: the context check and the installed/not-installed precondition still run, but no unit file is written or removed and no systemctl call is made. The `DaemonActionResult` carries `DryRun` and the absolute `UnitFiles` paths (timer then service), and the CLI prints the result's `Message` with a `[DRY RUN] ` prefix in text mode
- `Client.EnableDaemon`, `Client.DisableDaemon`, and `Client.DaemonStatus`
  own unit construction and lifecycle sequencing; the daemon CLI retains only
  root authorization, SDK invocation, and text/JSON formatting
- Unit installation (the `/etc` path, `Manager.Install`) refuses to overwrite existing timer/service files; callers must disable first. The existence check is `os.Lstat`-based per [ADR-0005](../adr/0005-transactional-writes-lstat-checks.md) (`systemd.unitFileState`): a symlink (dangling or live), directory, or other non-regular entry at either unit path is refused outright (`unit path … exists and is not a regular file; remove it manually`) rather than written through, and each unit is written as a fresh 0644 regular file via temp-file-plus-rename in the unit directory (`systemd.writeUnitFile`), so the write never follows a link that appears between check and write. `Manager.Exists` uses the same Lstat view and treats any occupied unit path — including a dangling symlink — as present, so `daemon enable` reports "already installed" instead of attempting a write the guard would reject, and `daemon status` never reports a planted entry as absent
- The service runs as root, so `DaemonUnits()` sets `systemd.ServiceConfig.Sandbox` and `GenerateService` appends the `systemd.SandboxDirectives` block to `[Service]`: `NoNewPrivileges=yes`, `ProtectSystem=full`, `ProtectHome=yes`, `PrivateTmp=yes`, `ProtectKernelTunables=yes`, `ProtectKernelModules=yes`, `ProtectKernelLogs=yes`, `ProtectControlGroups=yes`, `ProtectClock=yes`, `ProtectHostname=yes`, `RestrictRealtime=yes`, `RestrictSUIDSGID=yes`, `RestrictNamespaces=yes`, `LockPersonality=yes`, `MemoryDenyWriteExecute=yes`, `SystemCallArchitectures=native`, `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6`, `SystemCallFilter=@system-service @mount` (`@mount` lets `bootc status` remount `/sysroot` inside the service's own mount namespace for the minimum image version check, frostyard/updex#463; see "Sandbox" in the minimum image version section)
- `ProtectSystem=full` (not `strict`) was chosen so `/var` stays writable without a `ReadWritePaths=` list: the default `/var/lib/extensions.d` staging directory, the `/var/lib/extensions` link directory, and hand-written transfers with a `Target.Path` elsewhere under `/var` keep working; `/usr`, `/boot`, `/efi`, and `/etc` are read-only, which the `--no-refresh` staged path never writes. No `CapabilityBoundingSet=` is set. Other `GenerateService` callers keep the minimal unit unless they opt in
- In-flight cancellation: `EnableDaemon`, `DisableDaemon`, and `DaemonStatus` thread their `ctx` through every `systemd.Manager` operation they call (`Install`, `Remove`, `Enable`, `Start`, `IsEnabled`, `IsActive`, and the `daemon-reload` each triggers). `Manager` checks `ctx` before touching the runner at all, then prefers the runner's `ContextSystemctlRunner` methods (`DaemonReloadContext`, `EnableContext`, `DisableContext`, `StartContext`, `StopContext`, `IsActiveContext`, `IsEnabledContext`) when it implements that optional interface, falling back to the legacy `SystemctlRunner` methods otherwise so existing external runners stay source-compatible without gaining cancellation. `DefaultSystemctlRunner` implements both: its `*Context` methods run `systemctl` via `exec.CommandContext` and its legacy methods delegate to them with `context.Background()`. If `ctx` is canceled or expires while a `systemctl` subprocess is running, the process is killed immediately and the call returns promptly with an error matching `context.Canceled`/`context.DeadlineExceeded` (`errors.Is`) rather than the raw "signal: killed" process error

### Varlink service

`updex-varlink.socket` listens on `/run/frostyard/org.frostyard.Updex`
([ADR-0025](../adr/0025-serve-extension-updates-over-varlink.md),
[ADR-0026](../adr/0026-enable-and-disable-features-over-varlink.md); the contract
is the [Varlink interface spec](../specs/varlink-interface.md)). For each
connection systemd starts `updex-varlink@.service`, which runs the hidden
command `updex varlink-server`:

1. `activatedConnection` (`cmd/updex/varlink.go`) takes descriptor 3, moves it
   to one with close-on-exec and unsets the `LISTEN_*` variables, so the
   commands of an operation never get the connection. Their output goes to the
   journal, because the unit's standard output is not the socket.
2. `varlinkservice.Service.Serve` reads one JSON message at a time, with a limit
   of 30 seconds for each message and each reply.
   Each method checks its parameters and hands an `operation` to `perform`: the
   polkit action and the work. `perform` calls `permit`: `varlinkpeer.Identify` reads
   `SO_PEERCRED` and `SO_PEERPIDFD`, and `AskPolkit` calls `CheckAuthorization`
   on the system bus. `WatchHangup` cancels the open question when the client
   leaves, and `HungUp` asks the socket again just before the work starts.
3. The work is `Client.UpdateFeatures` with only
   `FailUncheckedRefresh` set, or `Client.EnableFeature` or
   `Client.DisableFeature` with only `Now` and `Force` from the call, under the
   normal [operation lock](#operation-lock). Its context ends after 5 minutes.
   That stops the requests to the sources and the commands that check an image, so
   a refresh that needs such a check is then left out. The SDK moves links and
   refreshes without the context, so those run to their end. The error is
   mapped to a Varlink error (`failure` and `changeFailure`), and the results go
   with it (for a feature change, `FeatureSteps`), with the fixed texts of
   `internal/varlinkservice/texts.go` in place of SDK errors. `redact` and `NewReporter` there remove the source URLs from
   what the service writes to the journal.

`RuntimeMaxSec=30min` in the unit is the last resort against a command that
hangs. At each stop the process gets a SIGTERM and `Serve` ends the connection
without a reply. The process exits when the running command has ended. If the
command does not end, systemd kills both after the stop timeout. With
`KillMode=mixed` the command does not get the SIGTERM. Otherwise it could end
before the process knows of the stop, and the client would get a reply.
`CollectMode=inactive-or-failed` lets systemd unload unreferenced connection
instances even on failure. The failure remains in the journal, not in the list
of failed units after unloading.

The units and the policy are files in `packaging/`. They do not come from
`updex units`, and `updex daemon` does not touch them.

### System image service

The hidden `updex system-image-server` command serves snosi, not the extension
SDK ([ADR-0027](../adr/0027-run-the-system-image-stager-over-varlink.md)). It
expects one accepted Unix stream on descriptor 3. snosi owns the socket,
units, polkit policy and client contract; updex does not install them.

- `org.frostyard.SystemImage.Upgrade` requires `more` and asks about
  `org.frostyard.SystemImage.upgrade` before running the fixed
  `/usr/libexec/bootc-update-stage` with no arguments. The stager locks itself.
- `org.frostyard.SystemImage.RollBack` replies once and asks about
  `org.frostyard.SystemImage.roll-back`, a separate action whose snosi defaults
  are `auth_admin` in all sessions. Both methods accept optional
  `allowInteractiveAuthentication` (default false); UID 0 bypasses polkit.
  See [ADR-0029](../adr/0029-select-a-system-image-instead-of-toggling-rollback.md).

`RollBack` requires `targetDigest`, the `sha256:` image digest of the wanted
next boot, from either `status.rollback.image.imageDigest` or
`status.booted.image.imageDigest` in `bootc status --format json`. Clients read
live status and warn about discarding a staged update **before** allowing
polkit to ask. If the user agrees, the client supplies `expectedStagedDigest`
from `status.staged.image.imageDigest`; omission never permits discarding an
update. Digests are only compared, never passed to bootc.

After authorization, the service takes `/run/snosi/update-stage.lock` with a
non-blocking `flock` and reads bootc status. It returns `Busy` if another run
holds the lock. It toggles only when the boot order differs, and only when no
staged update exists or its digest matches the user's confirmation. An
ambiguous or stale target, an unconfirmed stage, or an otherwise satisfied
boot order with an unlocked stage that could still apply returns
`StateChanged` without toggling. An already satisfied request returns
`changed: false` and leaves a download-only stage alone. Selecting the
booted digest cancels a pending rollback; replaying a request after booting
the desired image does not queue the image just left.

The lock is held through `bootc rollback`, the `/boot` flush and a second
status read. The service flushes even after a nonzero exit because bootc may
already have rewritten the boot menu. It also flushes before acknowledging an
already satisfied request because a manual bootc command may have just set the
order. The service opens `/boot` as a read-only directory (not `O_PATH`, which
would not trigger an automount), calls `syncfs` for filesystem writeback and
then `fsync` to flush the device cache on FAT, and closes the descriptor.

Success after a toggle also requires unchanged booted and rollback digests,
the requested `rollbackQueued` value, and no staged deployment. The reply
reports `changed`, `rollbackQueued` and `discardedStagedUpdate`. If the flush
fails, `Failed` warns that the boot order change may not have been saved and
advises a normal restart rather than forcing the computer off. `Failed` does
not prove nothing changed; neither does a lost connection. Refresh status;
never auto-retry. The lock coordinates with the stager and `snosi-stream`, not
an administrator running bootc by hand. `RollBack` does not rewrite the
stager's historical result or reboot the host.

The journal records authorization and command failures. A call disconnected
before mutation does not start one; a started run is not timed out or stopped
because of the client. A status probe has its own timeout and output limit.

## CLI Commands

```
updex features list                     List all features with status (alias: updex feature)
                                         CATALOG column shows provenance: a catalog
                                         name, image:<id>, local:etc|usr|run, or unknown;
                                         RUNNING (merged now) and LINKED (next boot)
                                         hold one value per transfer, in TRANSFERS order
updex features enable <name>            Enable a feature
  --now                                 Download extensions immediately
updex features disable <name>           Disable a feature
  --now                                 Unmerge and remove files immediately
  --force                               Allow removal of merged extensions
updex features update [FEATURE...]      Download and install new versions for every
                                         enabled feature, or only for the named ones;
                                         an unknown, disabled or masked name is an
                                         error, checked before anything is downloaded
                                         or linked
  --no-vacuum                           Skip removing old versions
  --dry-run                             Preview update work without filesystem/sysext changes
updex features rollback <name>          Link every transfer to an older staged version and
                                         record the rejected one; update holds until a newer
                                         version is published
  --to <version>                        Link this staged version (all transfers)
  --now                                 Apply with a systemd-sysext refresh
  --clear                               Delete the rollback record, change no link
updex features check [FEATURE...]       Check for available updates, for every enabled
                                         feature or only for the named ones (an
                                         unknown, disabled or masked name is an error);
                                         CURRENT is the version
                                         the systemd-sysext link points to (staging
                                         fallback when there is no usable link);
                                         RUNNING is the merged version, LINKED the one the
                                         next boot merges (PENDING REBOOT line when they
                                         differ); a
                                         component that cannot be checked is reported
                                         with UPDATE=error (JSON `error`) and the
                                         command exits non-zero
  --component <name>                    Scope any features subcommand above to one
                                         named component (default: default-dir + every
                                         discovered component); persistent flag on
                                         `updex features`, mutually exclusive with -C

updex components                        List discovered systemd-sysupdate components
                                         (name, source dir, feature count)
  -q, --quiet                           Print only the names, one per line, without
                                         progress messages; nothing when there are
                                         none (--json stdout is unchanged)

updex catalog list                      List sysexts from configured catalogs
updex catalog search <term>             Substring search across catalogs
updex catalog add [REPO/]NAME           Fetch conf, write .transfer/.feature into the
                                         catalog's component, enable + download now
updex catalog remove [REPO/]NAME        DisableFeature --now + delete generated files
  --force                               Allow removal of merged extensions
  --repo <name>                         Persistent flag on `updex catalog`, equivalent
                                         to the REPO/ prefix (error if they conflict)

updex daemon enable                     Enable the auto-update timer (packaged
                                         units; writes marked /etc units only
                                         without the package)
updex daemon disable                    Stop and disable the timer; remove only
                                         the /etc units updex wrote
updex daemon status                     Timer state, units in use, next run,
                                         last run and result

Global flags:
  -C, --definitions <path>              Custom path to config files (bypasses component
                                         discovery entirely; mutually exclusive with --component)
  --verify                              Enable GPG verification
  --no-refresh                          Skip systemd-sysext refresh
  --json                                Output as JSON (from clix)
  --dry-run                             Preview without modifying filesystem (from clix)
  --verbose                             Enable debug output (from clix)
```

`features rollback` is the exception: it requires root only without `--dry-run`. Other mutating commands enforce root before reading `--dry-run`, so examples that preview `features enable`, `features disable`, `features update`, `catalog add`, `catalog remove`, `daemon enable`, or `daemon disable` still need `sudo` when run through the CLI.

## Dependencies

| Package | Purpose |
|---------|---------|
| `github.com/spf13/cobra` | CLI framework |
| `github.com/frostyard/clix` | CLI utilities (output formatting, reporters) |
| `github.com/frostyard/std` | Standard library extensions |
| `github.com/hashicorp/go-version` | Semantic version comparison |
| `github.com/schollz/progressbar/v3` | Download progress bars |
| `gopkg.in/ini.v1` | INI file parsing |
| `github.com/ulikunitz/xz` | XZ decompression |
| `github.com/klauspost/compress` | ZSTD decompression |
| `github.com/ProtonMail/go-crypto` | GPG signature verification (openpgp) |
| `github.com/godbus/dbus/v5` | The polkit question of the Varlink service (pure Go) |
| `golang.org/x/sys` | `SO_PEERPIDFD` and `poll` for the Varlink service |
| `golang.org/x/term` | Terminal check: the progress bar only on a terminal stderr |
| `github.com/erofs/go-erofs` | EROFS reader for `imagecompat/` (Apache-2.0, pure Go, standard library only) |

Runtime, not a Go dependency: `erofs-utils` >= 1.8.5 (`dump.erofs`) reads a
compressed EROFS image (`imagecompat/`). The packages declare it; a standalone
binary needs it on the host (see the
[packaging guide](packaging-and-maintainers.md)). The packages also declare
polkit, which only the Varlink service uses.

## CI and Releases

`make ci` is the canonical credential-free local gate. It starts with
`make verify` (core ADR-0044: `ci` calls `verify` and adds what CI alone
runs), so the shared `verify-static` checks (module tidiness, vet, formatting,
golangci-lint at the exact pin) and the non-E2E tests run first, and the
non-E2E tests then run again with coverage below. `verify` runs them under
umask 0077 (with `-count=1`, because the Go test cache does not key on the
umask) and the coverage run uses the caller's umask (0022 in GitHub CI), so CI
exercises both (updex#524). `make lint-version-check` fails unless the
installed `golangci-lint` matches the `mise.toml` pin and was built with a Go
minor no older than `go.mod`'s `go` line (MAJOR.MINOR only; a `go.mod` without
a readable `go` line fails too); the CI Lint job installs the same
`mise.lock`-verified release through `jdx/mise-action`, so `mise.toml` is the
single place to bump it. It mirrors the host-independent build, test and docs checks of a pull request
(not `govulncheck`, `Release config` or the site preview) in fail-fast order:
those static checks,
the docs-integrity checker's fixture self-test
(`make test-docs-check`) and the docs-integrity gate itself
(`node scripts/check-docs.mjs`) and the public-guide check
(`make product-guide-check`), the same three checks as the `docs-gate` job (so
`make ci` needs Node.js), the corrections gate (`make corrections-check`, the
form of every record in `.memory/corrections/`, then `make corrections-base`,
the append-only comparison with `BASE`; `BASE` is empty on a push or
merge-group run, so the comparison is skipped there, and a `BASE` that does not
resolve to a commit fails; a `BASE` that resolves but holds no
`scripts/check-corrections.mjs` skips the comparison with a notice; core
ADR-0081), the changelog checker in advisory mode and its strict fixtures
(`make changelog-advisory`, `make test-changelog`; neither fails the gate), all
non-E2E package tests (with `-coverprofile`),
the `max(80.0, baseline - 0.5)` total statement-coverage gate
(`make test-coverage-check` (`scripts/test-coverage-check.sh`) then
`make coverage-check` (`scripts/check-coverage.sh`), with the committed
`.coverage-baseline`), the black-box `tests/e2e/` suite as a separate
non-coverage step, the systemd unit checker self-test and verification
(`make test-units-check`, `make units-check`), the same unit tests under the
race detector with `-short`, then Linux
amd64 and arm64 builds. `scripts/check-corrections.mjs` is a byte-identical
copy of frostyard/core's script: change it in core, then copy it, never here.
The unit and race stages do not filter by test name, but the race stage's
`-short` skips some subprocess tests (the man-page and units hook checks among
them), which the unit stage runs; the E2E suite also retains its dedicated
workflow job. `make verify` is the non-mutating subset for read-only
reviewers, including cross-review agents: `verify-static` plus the
non-E2E tests, with nothing that formats or rewrites the checkout. The
`Verify` CI job runs `make ci` itself (core ADR-0071 baseline row B12) rather
than repeating the static steps.

The real compressed-image test runs `mkfs.erofs -zlz4hc` and `dump.erofs` and
fails, with the install command, without erofs-utils >= 1.8.5 (core ADR-0043).
CI installs erofs-utils before tests in the `unit-test`, `race-test` and
`verify` jobs of `ci.yml` and the `compliance` job of
`nightly-compliance.yml`; that step fails when the installed package is older
than 1.8.5 (`dpkg --compare-versions`).

The credentialed `Release config` job in `.github/workflows/ci.yml` closes
the remaining pre-merge release-surface gap: on pull requests, pushes to
`main`, and merge-queue branches it runs the same SHA-pinned GoReleaser Pro v2
action as the publishing workflows, with `args: check`, read-only repository
permission, and checkout credentials disabled. Trusted runs fail if
`GORELEASER_KEY` is unavailable, rather than passing without validation. Fork
and Dependabot pull requests cannot receive that secret, so their job explicitly records that
the configuration was not validated; the trusted merge-queue run supplies the
enforced pre-merge result.
`updex/release_config_workflow_contract_test.go` pins the event coverage, least
privileges, secret handling, and release/snapshot action parity.

`updex/workflow_pins_contract_test.go` pins the core ADR-0021 shape of every
workflow under `.github/workflows/`: each external `uses:` is a full
40-character commit SHA with a `# <version>` comment, the same SHA carries the
same label in every file, each workflow declares top-level `permissions:`, and
each `actions/checkout` step sets `persist-credentials: false` (no job pushes;
release and snapshot publish through the API).

`.github/workflows/risk-paths.yml` runs the `label` job first, then calls
core's `frostyard/core/.github/workflows/pr-triage.yml` as job `pr-triage`,
pinned to a core commit SHA, on `pull_request_target` (opened, synchronize,
reopened, edited, labeled), without `merge_group`, and as no required check. It
declares `permissions: {}`, with the job at `contents: read` +
`pull-requests: write`. It reads `.github/risk-paths.json` at the base SHA and
checks out nothing. It adds 1 level label, `level:L1` to `level:L4` (L1 read
every line, L2 read the diff, L3 skim, L4 title and CI), and `risk:high` for L1
and L2; the organization floors can raise the computed level, and an existing
stricter level label stays (the workflow never lowers 1). A missing
`risk:high` label fails the job; the 4 level labels only give a warning when
absent. It never removes `risk:high`, and it removes `ready-for-human` when the
head moves after the label
([core ADR-0077](https://github.com/frostyard/core/blob/main/docs/adr/0077-bind-ready-for-human-to-the-head-commit.md)).
The labeler is in the same workflow because `actions/labeler` reads the labels
and then sets the whole list, so a label added between the read and the write
is lost (updex#483). The `pr-triage` job runs after the `label` job
(`needs: label`, `if: ${{ !cancelled() }}`), the `label` job skips an edit and a
label change, and the concurrency group `risk-paths-<PR number>` (no cancel in
progress) runs at most 1 run per pull request at a time, so no label job
overlaps a pr-triage job. Do not add another workflow that sets pull-request
labels. The rule is in
[core ADR-0068](https://github.com/frostyard/core/blob/main/docs/adr/0068-label-pull-requests-that-touch-high-risk-paths.md),
[ADR-0078](https://github.com/frostyard/core/blob/main/docs/adr/0078-sort-pull-requests-by-levels-l1-to-l4.md)
and [the risk-paths spec](https://github.com/frostyard/core/blob/main/docs/specs/risk-paths.md).
`updex/risk_paths_contract_test.go` pins the caller shape, the version 2 list
schema with a level on each glob, the boundary-plus-category `why`, rule C with
levels, strict JSON without duplicate keys, the glob syntax of the spec, and a
full match of each glob against at least 1 repository file, and
`TestRiskPathsListCoversHighRiskFiles` requires that the list covers each named
high-risk file. Core's validator is the authority. A rename or move of a listed
file must update the list in the same PR.

`.github/workflows/pr-title.yml` (`amannn/action-semantic-pull-request`,
SHA-pinned, `pull_request` `opened|edited|synchronize|reopened` plus
`merge_group`, read-only permissions, no checkout) fails a pull request whose
title is not a Conventional Commit, and — because the repository squash-merges with the
"commit or PR title" default, under which a single-commit PR lands under its
commit's subject — also validates the lone commit's subject
(`validateSingleCommit: true`). The accepted types mirror `CONTRIBUTING.md`
and the `.goreleaser.yaml` changelog groups. `Conventional PR title` is one of
the contexts the default-branch ruleset requires, so the workflow also runs on
`merge_group`: there is no pull-request title to lint on a merge-queue branch,
so the validation step carries `if: github.event_name == 'pull_request'` and
the job succeeds with that step skipped. The guard is on the step, never on
the job — a required job excluded from the event never reports and stalls the
queue ([frostyard/core ADR-0042](https://github.com/frostyard/core/blob/main/docs/adr/0042-adopt-a-merge-queue-on-the-default-branch.md)).

`.github/workflows/release.yml` runs only for tag pushes. It publishes tagged
GoReleaser Pro releases and packages and attests build provenance for
`dist/checksums.txt` and every distributable asset
(`actions/attest-build-provenance`, SHA-pinned; workflow permissions
`id-token: write` and `attestations: write`; users verify with
`gh attestation verify <artifact> --repo frostyard/updex`, see
[the CLI reference, "Install"](../specs/cli-reference.md#install)). It then
requests APT publication: a `repository_dispatch` of type `publish-deb` to
`frostyard/apt-publisher` with the repository and tag, authenticated by
`APT_PUBLISH_TOKEN`. apt-publisher publishes the `.deb` files and then
dispatches `build` to `frostyard/snosi` once they are installable, so this
workflow neither publishes packages nor dispatches to snosi itself
([core ADR-0055](https://github.com/frostyard/core/blob/main/docs/adr/0055-publish-debian-packages-through-the-apt-publisher.md),
[ADR-0056](https://github.com/frostyard/core/blob/main/docs/adr/0056-rebuild-images-after-apt-publication.md)).
The request has no ref guard (a tag run's ref is `refs/tags/<tag>`, never
`refs/heads/<default>`) and is not `continue-on-error`.
`updex/release_workflow_contract_test.go` pins the tag-only trigger, the
unguarded publication request (no repogen, no snosi dispatch) and the
provenance attestation (`TestReleaseWorkflowAttestsBuildProvenance`).

`updex/manpage_hook_contract_test.go` pins the release man-page hook: it runs
`go run ./cmd/updex-cli man` exactly as GoReleaser's before-hook
`scripts/manpages.sh` does and checks its output (the assertions are in the test), so a dependency bump that drops or
renames the fang-injected hidden `man` subcommand fails the Unit Tests job on
the pull request instead of GoReleaser at tag time (skipped under `-short`).
The packaged modes of the completions and man page are in the
[packaging guide](packaging-and-maintainers.md#shell-completions-and-man-page).

`scripts/units.sh` is the third GoReleaser `before.hooks` generator. It writes
`updex-update.{timer,service}` from `updex.DaemonUnits()` and
`updex-suite-switch.service` from `updex.SuiteSwitchUnit()`, and
`nfpms.contents` installs all 3 (mode 0644) under `/usr/lib/systemd/system`;
the package does not enable these units (see
[Auto-update daemon](#auto-update-daemon)). It links
`updex-varlink.socket` into `sockets.target.wants`
(`updex/varlink_packaging_contract_test.go`).
The deb's maintainer scripts are `packaging/deb/postinst` and
`packaging/deb/prerm` (`updex/deb_postinst_contract_test.go`). `updex/units_hook_contract_test.go`
runs the hook (skipped under `-short`), compares the files byte for byte with
the generator, pins their contract lines (also the bounded retry and that boot
does not wait for the suite-switch unit), the `.goreleaser.yaml` hook order, the
3 `nfpms.contents` destinations and the CI
steps, and runs `scripts/check-deb-units.sh` against a fake `dpkg-deb`.
`make units-check` fails on any output line containing `updex-`, because
`systemd-analyze verify` exits 0 for an unknown directive, and a missing
`systemd-analyze` fails rather than skips. After GoReleaser publishes,
`snapshot.yml` runs `scripts/check-deb-units.sh` on the amd64 `.deb`, failing
the nightly unless the 5 units and the polkit policy are listed as 0644 files
and the link for the Varlink socket is there.

Releases are tagged `vMAJOR.MINOR.PATCH`. Maintainers run `make bump`, which
first runs `make svu-version-check` (fails with `mise install` when svu is
missing or is not the `mise.toml` pin), then `make bump-main-check`, which
fails unless the branch is `main` and `HEAD` equals `origin/main` after
`git fetch origin +refs/heads/main:refs/remotes/origin/main` (an explicit
destination, so a remote without a fetch refspec cannot leave a stale tracking
ref; core ADR-0012), then builds, tests, formats, lints, and tags the next
version with `$(SVU) next` from a clean working tree and pushes the tag. `bump-main-check` runs a
second time directly before the tag is derived, so a branch change during the
long build cannot tag the wrong commit. Version and build time are embedded via
ldflags; `--version` prints them.
`updex/makefile_bump_svu_contract_test.go` pins the svu pin, its `mise.lock`
checksums for linux-x64 and linux-arm64, the check's placement before
`$(SVU) next` and its failure modes, and `bump-main-check`'s 2 call sites and
behaviour.

The stable release notes can be curated from `changelog.d/` fragments. The
`stable` stream is declared in `.github/changelog.json`; the grammar and the
owner-only `no-changelog` exemption are in `changelog.d/README.md`. The
read-only `.github/workflows/changelog.yml` is advisory and is not a required
status: pull-request events carry labels, and a merge group uses its own base
and head without assuming a per-PR label list. `scripts/changelog.mjs` checks
missing, invalid, exempt, out-of-scope and unclassified changes and renders
dated, ordered Markdown with a consumed-path manifest. `make ci` runs the
checker in advisory mode, and `make test-changelog` runs the strict fixtures.
On a stable tag, `scripts/release-notes.sh` adds `--release-notes` only for a
populated, valid render from the previous reachable stable tag; an empty range
or a render error leaves `release --clean` unchanged, so generated notes
remain the fallback. `svu`, `make bump`, the rolling `dev` release, packaging,
provenance and APT publication are unchanged.

`.github/workflows/snapshot.yml` publishes a GoReleaser Pro nightly under the
singleton `dev` tag after a successful `Tests` workflow that a push to `main`
started. Checkout is pinned to the triggering `workflow_run.head_sha`, so
publication always uses the exact commit whose tests succeeded.
GoReleaser's `nightly.keep_single_release` deletes and recreates that release,
so concurrent runs race while uploading the same artifact names and fail with
GitHub HTTP 422 `already_exists`. The workflow-level concurrency block keeps
`cancel-in-progress: true`, with a group whose test is the same as the snapshot
job's `if`: publishing runs share `goreleaser-nightly`, which allows only one
publisher at a time and cancels stale publishing runs so the newest successful
push-triggered test result is the release that survives, while a run that will
be skipped gets its own `snapshot-skipped-<run id>` group so it can neither
cancel nor replace a publish.
[frostyard/core ADR-0096](https://github.com/frostyard/core/blob/main/docs/adr/0096-keep-runs-that-fail-the-publishing-test-out-of-the-group.md)
records this group expression.
`updex/snapshot_workflow_contract_test.go` pins this: the group expression tied
to the job's `if` with boolean `cancel-in-progress: true` and no job-level
concurrency, the `workflow_run` trigger on `Tests` for `main`, and the job's
`workflow_run.conclusion == 'success'` and `workflow_run.event == 'push'` guard
([core ADR-0034](https://github.com/frostyard/core/blob/main/docs/adr/0034-cancel-stale-rolling-dev-releases.md)).
