// Package updex provides a programmatic API for managing systemd-sysext images
// through a feature-based interface.
//
// Features are the primary unit of management. Each feature groups related
// sysext transfers that can be enabled, disabled, updated, and checked together.
//
// Basic usage:
//
//	client := updex.NewClient(updex.ClientConfig{
//	    Verify: true,
//	})
//
//	results, err := client.UpdateFeatures(ctx, updex.UpdateFeaturesOptions{})
//	if err != nil {
//	    log.Fatal(err)
//	}
package updex

import (
	"net/http"
	"slices"
	"time"

	"github.com/frostyard/std/reporter"
	"github.com/frostyard/updex/v2/catalog"
	"github.com/frostyard/updex/v2/config"
	"github.com/frostyard/updex/v2/download"
	"github.com/frostyard/updex/v2/imagecompat"
	"github.com/frostyard/updex/v2/internal/httpclient"
	"github.com/frostyard/updex/v2/sysext"
	"github.com/frostyard/updex/v2/systemd"
)

// RuntimePaths holds the filesystem paths an updex.Client consults at
// runtime. Zero values resolve to the current production defaults so the
// CLI and existing SDK callers require no change. Values are captured
// immutably at NewClient: subsequent mutations to the compatibility package
// variables (config.SearchRoots, catalog.ConfigRoots, etc.) cannot redirect
// an already-constructed client.
//
// Set non-zero fields only to override specific paths; mixing zero and
// non-zero fields within one RuntimePaths is valid.
type RuntimePaths struct {
	// DefinitionRoots are the systemd-style root directories searched for
	// sysupdate.d and sysupdate.<name>.d directories (see
	// config.ComponentSearchPathsIn). Zero value uses config.SearchRoots
	// (/etc, /run, /usr/local/lib, /usr/lib).
	DefinitionRoots []string

	// OSReleasePaths are the os-release files consulted for
	// %-specifier expansion and image-name identification. Zero value uses
	// config.OSReleasePaths (/etc/os-release, /usr/lib/os-release).
	OSReleasePaths []string

	// CatalogConfigRoots are the directories scanned for *.catalog repo
	// definition files (see catalog.LoadReposFrom). Zero value uses
	// catalog.ConfigRoots.
	CatalogConfigRoots []string

	// CatalogCacheDir is the directory for catalog listing caches.
	// Zero value captures catalog.CacheDir at construction.
	//
	// Use the sentinel value DisableCatalogCache to explicitly disable
	// caching without affecting other clients.
	CatalogCacheDir string

	// CatalogTargetPath is the trusted staging directory for catalog
	// transfers. Zero value uses catalog.TargetPath
	// (/var/lib/extensions.d).
	CatalogTargetPath string

	// SysextLinkDir is the directory where systemd-sysext looks for
	// extension images. Zero value uses sysext.SysextDir
	// (/var/lib/extensions).
	SysextLinkDir string

	// RunExtensionsDir is systemd-sysext's runtime image search directory.
	// An image there is merged on the next refresh; it does not record which
	// images are merged now. Zero value uses sysext.RunExtensionsDir
	// (/run/extensions).
	RunExtensionsDir string

	// SysextHierarchies are the hierarchies whose .systemd-sysext metadata
	// records the extensions merged by systemd-sysext. Zero value uses
	// sysext.MergedHierarchies (/usr, /opt).
	SysextHierarchies []string

	// SysBlockDir is where vacuum looks for loop backing paths when merge
	// metadata has only names. Zero value uses /sys/block.
	SysBlockDir string

	// LockPath is the lock file every mutating operation holds while it
	// runs (UpdateFeatures, EnableFeature, DisableFeature, CatalogAdd,
	// CatalogRemove, EnableDaemon and DisableDaemon, except in a dry run).
	// A second operation on the same file returns ErrBusy. Its parent
	// directory is created with mode 0755 and the file with mode 0600 when
	// missing; a symlink or other non-regular file is refused. Zero value
	// uses DefaultLockPath (/run/updex/lock).
	LockPath string

	// RollbackDir is the directory that holds one rollback record per
	// feature (<RollbackDir>/<feature>), written by RollbackFeature and read
	// by every operation that links. Created with mode 0755 when missing; a
	// symlink or other non-directory is refused. Zero value uses
	// DefaultRollbackDir (/var/lib/updex/rollback).
	RollbackDir string

	// LastRunPath is the machine-readable record of the last UpdateFeatures
	// run that was not a dry run (format 1, docs/specs/last-run-record.md).
	// Every such run writes it with a temp file plus rename, mode 0644; its
	// parent directory is created with mode 0755 when missing. A symlink or
	// other non-regular file at the path, and a parent that is not a
	// directory, are refused with a warning: a failed write never fails the
	// update. Zero value uses DefaultLastRunPath
	// (/var/lib/updex/last-run.json).
	LastRunPath string
}

// DisableCatalogCache is a sentinel value for RuntimePaths.CatalogCacheDir
// that explicitly disables catalog listing caching for a client without
// affecting other clients or the package-level CacheDir variable.
const DisableCatalogCache = "\x00"

// runtimePaths holds the resolved (never-zero) path values captured at
// client construction. The zero-value resolution happens once in NewClient.
type runtimePaths struct {
	definitionRoots    []string
	osReleasePaths     []string
	catalogConfigRoots []string
	catalogCacheDir    string // "" means disabled
	catalogTargetPath  string
	sysextLinkDir      string
	runExtensionsDir   string
	sysextHierarchies  []string
	sysBlockDir        string
	lockPath           string
	rollbackDir        string
	lastRunPath        string
}

// The unexported defaults below are the paths a client uses when its
// RuntimePaths leaves the field zero. Production never changes them (all are
// empty), so the compatibility variables (config.SearchRoots,
// config.OSReleasePaths, sysext.SysextDir, catalog.ConfigRoots,
// catalog.TargetPath) and the sysext.RunExtensionsDir constant apply as
// before. TestMain in each
// test binary sets them to empty temporary paths, so a client constructed
// without Paths can never read the host's definitions, os-release files,
// sysext images, or catalog roots.
//
// A test that replaces one compatibility variable itself keeps that value:
// the replacement is used even while the default points at a temporary path.
// The production values below are captured once, as the process started,
// before any test replaces a compatibility variable.
var (
	definitionRootsDefault    []string
	osReleasePathsDefault     []string
	catalogConfigRootsDefault []string
	catalogTargetPathDefault  string
	sysextLinkDirDefault      string
	runExtensionsDirDefault   string
	sysBlockDirDefault        string

	productionDefinitionRoots = slices.Clone(config.SearchRoots)
	productionOSReleasePaths  = slices.Clone(config.OSReleasePaths)
	productionCatalogRoots    = slices.Clone(catalog.ConfigRoots)
	productionCatalogTarget   = catalog.TargetPath
	productionSysextLinkDir   = sysext.SysextDir
)

// defaultPaths returns the test default for a path list when it is set and the
// compatibility variable still holds its production value. A test that
// replaced the compatibility variable keeps its own value.
func defaultPaths(def, compat, production []string) []string {
	if def != nil && slices.Equal(compat, production) {
		return slices.Clone(def)
	}
	return slices.Clone(compat)
}

// defaultPath is the string form of defaultPaths.
func defaultPath(def, compat, production string) string {
	if def != "" && compat == production {
		return def
	}
	return compat
}

// resolveRuntimePaths converts a RuntimePaths (zero = default) to a fully
// resolved runtimePaths, reading the package-level globals exactly once and
// taking defensive copies of all slices so later global mutations cannot
// affect the client.
func resolveRuntimePaths(rp RuntimePaths) runtimePaths {
	p := runtimePaths{}

	if len(rp.DefinitionRoots) > 0 {
		p.definitionRoots = slices.Clone(rp.DefinitionRoots)
	} else {
		p.definitionRoots = defaultPaths(definitionRootsDefault, config.SearchRoots, productionDefinitionRoots)
	}

	if len(rp.OSReleasePaths) > 0 {
		p.osReleasePaths = slices.Clone(rp.OSReleasePaths)
	} else {
		p.osReleasePaths = defaultPaths(osReleasePathsDefault, config.OSReleasePaths, productionOSReleasePaths)
	}

	if len(rp.CatalogConfigRoots) > 0 {
		p.catalogConfigRoots = slices.Clone(rp.CatalogConfigRoots)
	} else {
		p.catalogConfigRoots = defaultPaths(catalogConfigRootsDefault, catalog.ConfigRoots, productionCatalogRoots)
	}

	switch rp.CatalogCacheDir {
	case DisableCatalogCache:
		p.catalogCacheDir = ""
	case "":
		p.catalogCacheDir = catalog.CacheDir
	default:
		p.catalogCacheDir = rp.CatalogCacheDir
	}

	if rp.CatalogTargetPath != "" {
		p.catalogTargetPath = rp.CatalogTargetPath
	} else {
		p.catalogTargetPath = defaultPath(catalogTargetPathDefault, catalog.TargetPath, productionCatalogTarget)
	}

	if rp.SysextLinkDir != "" {
		p.sysextLinkDir = rp.SysextLinkDir
	} else {
		p.sysextLinkDir = defaultPath(sysextLinkDirDefault, sysext.SysextDir, productionSysextLinkDir)
	}

	switch {
	case rp.RunExtensionsDir != "":
		p.runExtensionsDir = rp.RunExtensionsDir
	case runExtensionsDirDefault != "":
		// sysext.RunExtensionsDir is a constant, so a test default always
		// replaces it.
		p.runExtensionsDir = runExtensionsDirDefault
	default:
		p.runExtensionsDir = sysext.RunExtensionsDir
	}

	if len(rp.SysextHierarchies) > 0 {
		p.sysextHierarchies = slices.Clone(rp.SysextHierarchies)
	} else {
		p.sysextHierarchies = slices.Clone(sysext.MergedHierarchies)
	}

	p.sysBlockDir = defaultPath(sysBlockDirDefault, rp.SysBlockDir, "")

	if rp.LockPath != "" {
		p.lockPath = rp.LockPath
	} else {
		p.lockPath = lockPathDefault
	}

	if rp.RollbackDir != "" {
		p.rollbackDir = rp.RollbackDir
	} else {
		p.rollbackDir = rollbackDirDefault
	}

	if rp.LastRunPath != "" {
		p.lastRunPath = rp.LastRunPath
	} else {
		p.lastRunPath = lastRunPathDefault
	}

	return p
}

// Client provides programmatic access to updex operations.
type Client struct {
	config     ClientConfig
	paths      runtimePaths
	httpClient *http.Client
	reporter   reporter.Reporter
	runner     sysext.SysextRunner
	systemd    *systemd.Manager

	// afterSuiteSwitchScan, when set, runs after the unlocked scan of a
	// suite-switch run and before it takes the lock. Tests use it to change
	// the links between both scans.
	afterSuiteSwitchScan func()
}

// ClientConfig holds configuration for the Client.
type ClientConfig struct {
	// Definitions is the custom path to directory containing .transfer files.
	// If empty, standard paths are used:
	//   - /etc/sysupdate.d/*.transfer
	//   - /run/sysupdate.d/*.transfer
	//   - /usr/local/lib/sysupdate.d/*.transfer
	//   - /usr/lib/sysupdate.d/*.transfer
	Definitions string

	// Verify enables GPG signature verification on SHA256SUMS files.
	Verify bool

	// Verbose enables debug-level output through the Progress reporter.
	Verbose bool

	// Progress is an optional progress reporter for receiving progress updates.
	// If nil, no progress is reported.
	Progress reporter.Reporter

	// SysextRunner is an optional runner for systemd-sysext commands.
	// If nil, uses the default runner that executes real commands.
	// Set this in tests to inject a mock.
	SysextRunner sysext.SysextRunner

	// BootcRunner is an optional runner for "bootc status --json", which
	// gives the staged deployment's image version for the minimum image
	// version check (ADR-0016). If nil, the real bootc found in PATH is used;
	// without bootc the check falls back to the booted os-release. The runner
	// is called at most once per operation, and only when a staged image sets
	// UPDEX_MIN_IMAGE_VERSION. Set this in tests to inject a fake.
	BootcRunner imagecompat.BootcRunner

	// ErofsDumpRunner is an optional runner for the erofs-utils
	// "dump.erofs" program, which reads the extension-release file of a
	// compressed EROFS image without mounting it (ADR-0016). go-erofs reads
	// uncompressed images; a compressed one is read through this runner. If
	// nil, the real dump.erofs found in PATH is used, and a missing or too
	// old one (erofs-utils < 1.8.5) makes the minimum image version check
	// fail closed with imagecompat.ErrErofsToolUnavailable. One runner per
	// client; set this in tests to inject a fake.
	ErofsDumpRunner imagecompat.ErofsDumpRunner

	// SystemdManager is an optional manager for systemd unit files and
	// systemctl operations. If nil, a production manager for
	// /etc/systemd/system and the real systemctl command is used. Tests can
	// inject a manager with a temporary unit path and mock runner.
	SystemdManager *systemd.Manager

	// OnDownloadProgress is an optional callback for download progress tracking.
	// If non-nil, it is passed to [download.Download] and called with the
	// response content length (-1 if unknown). The returned io.Writer receives
	// downloaded bytes. Retries call this once per attempt, so return a fresh
	// independent writer each time to avoid double-counting progress. Return
	// nil from the callback to disable progress for a given download.
	OnDownloadProgress download.ProgressFunc

	// HTTPClient is an optional HTTP client used for all downloads and manifest
	// fetches. If nil, a default client with a 10-minute timeout is created.
	// Providing a shared client enables HTTP keep-alive connection reuse across
	// multiple downloads from the same host.
	//
	// updex uses a shallow copy of the given client (or of the default one)
	// whose Transport wraps the client's own transport (or
	// http.DefaultTransport when it has none). The wrapper only records, for an
	// UpdateFeatures run, whether a source answered (ADR-0018); Timeout,
	// CheckRedirect and Jar are kept as given. The given client itself is not
	// changed.
	HTTPClient *http.Client

	// Paths holds the filesystem paths this client consults at runtime.
	// Zero values resolve to current production defaults at NewClient time.
	// See RuntimePaths for field-by-field documentation.
	Paths RuntimePaths
}

// NewClient creates a new updex API client with the given configuration.
// Filesystem paths in cfg.Paths are resolved once at construction: the
// client captures immutable copies of all path configuration, so subsequent
// mutations to package-level globals (config.SearchRoots, catalog.ConfigRoots,
// etc.) cannot redirect this client.
func NewClient(cfg ClientConfig) *Client {
	r := cfg.Progress
	if r == nil {
		r = reporter.NoopReporter{}
	}
	sr := cfg.SysextRunner
	if sr == nil {
		sr = &sysext.DefaultRunner{}
	}
	sm := cfg.SystemdManager
	if sm == nil {
		sm = systemd.NewManager()
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = httpclient.New(10 * time.Minute)
	}
	// Copy the client and wrap its transport, so a source that answered can be
	// told from one that could not be reached (ADR-0018). The copy keeps
	// Timeout, CheckRedirect and Jar, and the caller's client stays unchanged.
	wrapped := *hc
	base := wrapped.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	wrapped.Transport = sourceTrackerTransport{base: base}
	hc = &wrapped
	er := cfg.ErofsDumpRunner
	if er == nil {
		er = imagecompat.DefaultErofsDumpRunner{}
	}
	cfg.ErofsDumpRunner = er
	return &Client{
		config:     cfg,
		paths:      resolveRuntimePaths(cfg.Paths),
		httpClient: hc,
		reporter:   r,
		runner:     sr,
		systemd:    sm,
	}
}

func (c *Client) msg(format string, a ...any) {
	c.reporter.Message(format, a...)
}

func (c *Client) warn(format string, a ...any) {
	c.reporter.Warning(format, a...)
}

func (c *Client) retryNotify(what string) func(attempt, maxAttempts int, reason error) {
	return func(attempt, maxAttempts int, reason error) {
		c.warn("retrying %s (attempt %d/%d): %v", what, attempt, maxAttempts, reason)
	}
}

func (c *Client) debug(format string, a ...any) {
	if c.config.Verbose {
		c.reporter.Message("debug: "+format, a...)
	}
}
