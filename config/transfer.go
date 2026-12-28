package config

import (
	"cmp"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"

	"github.com/frostyard/updex/v2/internal/fault"
	"github.com/frostyard/updex/v2/version"
	"gopkg.in/ini.v1"
)

const transferSuffix = ".transfer"

// Transfer represents a parsed .transfer configuration file
type Transfer struct {
	Component string          // Derived from filename
	FilePath  string          // Path to the .transfer file
	Transfer  TransferSection // [Transfer] section
	Source    SourceSection   // [Source] section
	Target    TargetSection   // [Target] section

	// SpecifierError is set when a specifier in a Source or Target
	// MatchPattern expanded to an empty string, for example %w on a host
	// whose os-release has no VERSION_ID. Such a pattern matches no
	// published image, so a run would end with "no versions available".
	// The message names the section, the pattern, the specifier and its
	// source: `Target MatchPattern "foo_@v_%w_%a.raw": specifier %w is
	// empty: os-release has no VERSION_ID`. It is marked fault.Config. The
	// load does not fail: a transfer that updex filters out
	// (FilterSysextTransfers) can carry it without breaking anything; the
	// SDK reports it where it selects a version or reads the status.
	SpecifierError error

	// ProtectVersionError is set when a specifier in ProtectVersion= expanded
	// to an empty string (TransferSection.ProtectVersion keeps the literal
	// part: "1%w" with %w empty is "1"). The load does not fail, but every
	// vacuum of the transfer (sysext.VacuumWith, PlanVacuumWith and their
	// wrappers) returns an error that wraps it and removes nothing, because
	// the version it was meant to protect is unknown. The update itself is
	// not affected.
	ProtectVersionError error
}

// TransferSection represents the [Transfer] section of a .transfer file
type TransferSection struct {
	MinVersion        string   // Minimum version to consider
	ProtectVersion    string   // Version to never remove (supports specifiers)
	Verify            bool     // Verify GPG signatures (default: true)
	InstancesMax      int      // Maximum number of versions to keep (default: 2)
	Features          []string // Features this transfer belongs to (OR logic: any enabled activates)
	RequisiteFeatures []string // All of these features must be enabled (AND logic)
}

// SourceSection represents the [Source] section of a .transfer file
type SourceSection struct {
	Type          string   // Source type (url-file, url-tar, etc.)
	Path          string   // Base URL or path
	MatchPattern  string   // Primary pattern with @v placeholder for version (first pattern)
	MatchPatterns []string // All patterns (for matching different compression formats)
}

// TargetSection represents the [Target] section of a .transfer file
type TargetSection struct {
	Type           string   // Target type (regular-file, directory, partition, etc.)
	Path           string   // Target directory path
	PathRelativeTo string   // Base directory Path is relative to (e.g. "boot"); used by non-sysext OS transfers
	MatchPattern   string   // Primary pattern with @v placeholder for version (first pattern)
	MatchPatterns  []string // All patterns (for matching different compression formats)
	CurrentSymlink string   // Optional legacy staging symlink name
	Mode           uint32   // File mode (e.g., 0644)
	ReadOnly       bool     // Whether to set read-only flag

	// AnySuitePatterns holds, for each target pattern that contains %w, the
	// same pattern with every other specifier expanded as in MatchPatterns
	// and %w replaced by version.SuiteWildcard. Parse them with
	// version.ParseAnySuitePatterns: they match the images of every suite
	// (os-release VERSION_ID), for example the trixie (13) and forky (14)
	// images of 1 component in 1 directory. It is nil when no target pattern
	// contains %w; "%%w" is a literal "%w", not a suite.
	AnySuitePatterns []string
}

// Patterns returns MatchPatterns if non-empty, falling back to
// []string{MatchPattern} if MatchPattern is set. Returns nil when both are empty.
func (s SourceSection) Patterns() []string {
	if len(s.MatchPatterns) > 0 {
		return s.MatchPatterns
	}
	if s.MatchPattern != "" {
		return []string{s.MatchPattern}
	}
	return nil
}

// Patterns returns MatchPatterns if non-empty, falling back to
// []string{MatchPattern} if MatchPattern is set. Returns nil when both are empty.
func (t TargetSection) Patterns() []string {
	if len(t.MatchPatterns) > 0 {
		return t.MatchPatterns
	}
	if t.MatchPattern != "" {
		return []string{t.MatchPattern}
	}
	return nil
}

// LoadTransfersIn loads all .transfer files using explicit definition roots
// and os-release paths.
func LoadTransfersIn(customPath string, roots, osReleasePaths []string) ([]*Transfer, error) {
	if customPath != "" {
		return loadTransfersFromPaths([]string{customPath}, osReleasePaths)
	}
	return loadTransfersFromPaths(ComponentSearchPathsIn("", roots), osReleasePaths)
}

// LoadTransfers loads all .transfer files from the specified directory or
// the legacy default search paths (/etc/sysupdate.d, /run/sysupdate.d, ...).
// It does not discover named components or filter non-sysext transfers. Use
// LoadAllTransfersIn for the sysexts across all components, or
// LoadComponentTransfersIn to load one component without filtering.
func LoadTransfers(customPath string) ([]*Transfer, error) {
	return LoadTransfersIn(customPath, SearchRoots, OSReleasePaths)
}

// LoadComponentTransfersIn loads .transfer files for a single named component
// using the given definition roots and os-release paths. Pass "" for the
// legacy default component. It does not filter non-sysext transfers.
func LoadComponentTransfersIn(name string, roots, osReleasePaths []string) ([]*Transfer, error) {
	return loadTransfersFromPaths(ComponentSearchPathsIn(name, roots), osReleasePaths)
}

// LoadComponentTransfers loads .transfer files for a single named component,
// following its own /etc > /run > /usr/local/lib > /usr/lib precedence (see
// ComponentSearchPathsIn). Pass "" for the legacy default component. It does
// not filter non-sysext transfers; see FilterSysextTransfers.
//
// Deprecated: Use LoadComponentTransfersIn with explicit roots and os-release paths.
func LoadComponentTransfers(name string) ([]*Transfer, error) {
	return LoadComponentTransfersIn(name, SearchRoots, OSReleasePaths)
}

// LoadAllTransfersIn loads the transfer domain updex operates on by default
// using the given definition roots and os-release paths. It keeps only
// sysext-shaped transfers. A non-empty customPath bypasses component discovery.
func LoadAllTransfersIn(customPath string, roots, osReleasePaths []string) ([]*Transfer, []string, error) {
	if customPath != "" {
		t, err := LoadTransfersIn(customPath, roots, osReleasePaths)
		if err != nil {
			return nil, nil, err
		}
		return FilterSysextTransfers(t), nil, nil
	}

	legacy, err := LoadTransfersIn("", roots, osReleasePaths)
	if err != nil {
		return nil, nil, err
	}
	components, err := DiscoverComponentsIn(roots)
	if err != nil {
		return nil, nil, err
	}

	byName := make(map[string]*Transfer)
	sourceOf := make(map[string]string)
	var order []string
	var warnings []string

	put := func(t *Transfer, source string) {
		if prevSource, exists := sourceOf[t.Component]; exists {
			warnings = append(warnings, fmt.Sprintf(
				"transfer %q defined in both %s and %s; using %s", t.Component, prevSource, source, source))
		} else {
			order = append(order, t.Component)
		}
		byName[t.Component] = t
		sourceOf[t.Component] = source
	}

	for _, t := range FilterSysextTransfers(legacy) {
		put(t, "the default directory")
	}
	for _, comp := range components {
		ct, err := LoadComponentTransfersIn(comp.Name, roots, osReleasePaths)
		if err != nil {
			return nil, nil, err
		}
		for _, t := range FilterSysextTransfers(ct) {
			put(t, fmt.Sprintf("component %q", comp.Name))
		}
	}

	transfers := make([]*Transfer, 0, len(order))
	for _, name := range order {
		transfers = append(transfers, byName[name])
	}
	slices.SortFunc(transfers, func(a, b *Transfer) int {
		return cmp.Compare(a.Component, b.Component)
	})

	return transfers, warnings, nil
}

// LoadAllTransfers loads the transfer domain updex operates on by default:
// the union of the legacy default sysupdate.d directory and every
// discovered named component (see DiscoverComponentsIn), keeping only
// sysext-shaped transfers (see FilterSysextTransfers). If customPath is
// non-empty, component discovery is bypassed entirely and this behaves like
// LoadTransfers(customPath) with the sysext filter applied, matching the
// explicit single-directory override semantics of the --definitions flag.
//
// Transfer names are expected to be globally unique across the union, since
// they're derived from distinct sysext names. When the same name is defined
// by more than one source, the most specific source wins — a named
// component beats the legacy default directory, and among colliding
// components the alphabetically last one wins — and the collision is
// reported as a warning string rather than an error.
//
// Deprecated: Use LoadAllTransfersIn with explicit roots and os-release paths.
func LoadAllTransfers(customPath string) ([]*Transfer, []string, error) {
	return LoadAllTransfersIn(customPath, SearchRoots, OSReleasePaths)
}

// searchPaths, with earlier paths taking priority for a given filename.
func loadTransfersFromPaths(searchPaths, osReleasePaths []string) ([]*Transfer, error) {
	// Collect all .transfer files, with earlier paths taking priority
	transferFiles, err := collectConfigFiles(searchPaths, transferSuffix)
	if err != nil {
		return nil, err
	}

	if len(transferFiles) == 0 {
		return nil, nil
	}

	// Parse all transfer files
	specCtx := newSpecifierContextFrom(osReleasePaths)
	var transfers []*Transfer
	for component, filePath := range transferFiles {
		t, err := parseTransferFile(filePath, component, specCtx)
		if err != nil {
			return nil, fmt.Errorf("failed to parse %s: %w", filePath, err)
		}
		if t != nil { // nil means masked
			transfers = append(transfers, t)
		}
	}

	// Sort by component name for consistent ordering
	slices.SortFunc(transfers, func(a, b *Transfer) int {
		return cmp.Compare(a.Component, b.Component)
	})

	return transfers, nil
}

// IsSysextTransfer reports whether t has the shape updex supports: a
// url-file source downloaded to a regular-file target inside an extensions
// staging directory. Native OS images share the legacy default sysupdate.d
// directory with non-sysext transfers — GPT "partition" targets for the A/B
// root, and a "regular-file" target relative to the ESP for the UKI (see
// sysupdate.d(5), Target's PathRelativeTo=) — which updex must ignore
// rather than fail on.
func IsSysextTransfer(t *Transfer) bool {
	if t.Source.Type != "url-file" {
		return false
	}
	if t.Target.Type != "" && t.Target.Type != "regular-file" {
		return false
	}
	if t.Target.PathRelativeTo != "" {
		return false
	}
	return true
}

// FilterSysextTransfers returns the subset of transfers that are
// sysext-shaped url-file-to-regular-file transfers (see IsSysextTransfer),
// silently dropping OS transfers such as A/B partition updates or the UKI.
func FilterSysextTransfers(transfers []*Transfer) []*Transfer {
	var filtered []*Transfer
	for _, t := range transfers {
		if IsSysextTransfer(t) {
			filtered = append(filtered, t)
		}
	}
	return filtered
}

func parseTransferFile(filePath, component string, specCtx *specifierContext) (*Transfer, error) {
	// A /dev/null symlink masks the transfer while still claiming its filename
	// during the earlier priority-path collection.
	linkTarget, err := os.Readlink(filePath)
	if err == nil && linkTarget == "/dev/null" {
		return nil, nil
	}

	cfg, err := ini.Load(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to load INI file: %w", err)
	}

	t := &Transfer{
		Component: component,
		FilePath:  filePath,
		Transfer: TransferSection{
			Verify:       true, // Match systemd-sysupdate's default
			InstancesMax: 2,    // Default to 2
		},
		Target: TargetSection{
			Path: "/var/lib/extensions.d", // Default staging path
			Mode: 0644,                    // Default file mode
		},
	}

	// Parse [Transfer] section
	if sec, err := cfg.GetSection("Transfer"); err == nil {
		if key, err := sec.GetKey("MinVersion"); err == nil {
			t.Transfer.MinVersion = key.String()
		}
		if key, err := sec.GetKey("ProtectVersion"); err == nil {
			var err error
			t.Transfer.ProtectVersion, err = expandChecked(key.String(), specCtx)
			if err != nil {
				t.ProtectVersionError = fault.Mark(fault.Config, fmt.Errorf("ProtectVersion %q: %w", key.String(), err))
			}
		}
		if key, err := sec.GetKey("Verify"); err == nil {
			t.Transfer.Verify = key.MustBool(true)
		}
		if key, err := sec.GetKey("InstancesMax"); err == nil {
			t.Transfer.InstancesMax = key.MustInt(2)
		}
		if key, err := sec.GetKey("Features"); err == nil {
			t.Transfer.Features = strings.Fields(key.String())
		}
		if key, err := sec.GetKey("RequisiteFeatures"); err == nil {
			t.Transfer.RequisiteFeatures = strings.Fields(key.String())
		}
	}

	// Parse [Source] section
	if sec, err := cfg.GetSection("Source"); err == nil {
		if key, err := sec.GetKey("Type"); err == nil {
			t.Source.Type = key.String()
		}
		if key, err := sec.GetKey("Path"); err == nil {
			t.Source.Path = strings.TrimRight(key.String(), "/")
		}
		if key, err := sec.GetKey("MatchPattern"); err == nil {
			// Handle multiple patterns (space-separated alternatives).
			// Specifiers (%a, %v, %w, …) are expanded before the patterns are used.
			patterns := parsePatterns(key.String())
			for i, p := range patterns {
				var err error
				patterns[i], err = expandChecked(p, specCtx)
				t.noteSpecifierError("Source", p, err)
			}
			t.Source.MatchPatterns = patterns
			if len(patterns) > 0 {
				t.Source.MatchPattern = patterns[0] // Keep first for backward compat
			}
		}
	} else {
		return nil, fmt.Errorf("missing [Source] section")
	}

	// Parse [Target] section
	if sec, err := cfg.GetSection("Target"); err == nil {
		if key, err := sec.GetKey("Type"); err == nil {
			t.Target.Type = key.String()
		}
		if key, err := sec.GetKey("Path"); err == nil {
			t.Target.Path = key.String()
		}
		if key, err := sec.GetKey("PathRelativeTo"); err == nil {
			t.Target.PathRelativeTo = key.String()
		}
		if key, err := sec.GetKey("MatchPattern"); err == nil {
			// Handle multiple patterns (space-separated alternatives).
			// Specifiers are expanded here for the same reason as Source.MatchPattern.
			patterns := parsePatterns(key.String())
			for i, p := range patterns {
				var err error
				patterns[i], err = expandChecked(p, specCtx)
				t.noteSpecifierError("Target", p, err)
				if anySuite, ok := expandAnySuite(p, patterns[i], specCtx); ok {
					t.Target.AnySuitePatterns = append(t.Target.AnySuitePatterns, anySuite)
				}
			}
			t.Target.MatchPatterns = patterns
			if len(patterns) > 0 {
				t.Target.MatchPattern = patterns[0] // Keep first for backward compat
			}
		}
		if key, err := sec.GetKey("CurrentSymlink"); err == nil {
			t.Target.CurrentSymlink = key.String()
		}
		if key, err := sec.GetKey("Mode"); err == nil {
			var mode uint32
			if _, err := fmt.Sscanf(key.String(), "%o", &mode); err == nil {
				t.Target.Mode = mode
			}
		}
		if key, err := sec.GetKey("ReadOnly"); err == nil {
			t.Target.ReadOnly = key.MustBool(false)
		}
	} else {
		return nil, fmt.Errorf("missing [Target] section")
	}

	// Validate required fields
	if t.Source.Type == "" {
		return nil, fmt.Errorf("Source.Type is required")
	}
	if t.Source.Path == "" {
		return nil, fmt.Errorf("Source.Path is required")
	}
	if t.Source.MatchPattern == "" {
		return nil, fmt.Errorf("Source.MatchPattern is required")
	}
	if t.Target.MatchPattern == "" {
		return nil, fmt.Errorf("Target.MatchPattern is required")
	}

	return t, nil
}

// noteSpecifierError records the first empty specifier of a MatchPattern in
// SpecifierError. section is "Source" or "Target"; raw is the pattern as the
// file writes it.
func (t *Transfer) noteSpecifierError(section, raw string, err error) {
	if err == nil || t.SpecifierError != nil {
		return
	}
	t.SpecifierError = fault.Mark(fault.Config, fmt.Errorf("%s MatchPattern %q: %w", section, raw, err))
}

// specifierContext caches values that are constant for the lifetime of a
// LoadTransfers call, avoiding repeated syscalls and file reads.
type specifierContext struct {
	osRelease     map[string]string
	hostname      string
	shortHostname string
	bootID        string
	machineID     string
	kernelRelease string
}

func newSpecifierContext() *specifierContext {
	return newSpecifierContextFrom(OSReleasePaths)
}

func newSpecifierContextFrom(osReleasePaths []string) *specifierContext {
	osRelease := readOSReleaseFrom(osReleasePaths)
	hostname, _ := os.Hostname()
	shortHostname := hostname
	if dot := strings.IndexByte(shortHostname, '.'); dot >= 0 {
		shortHostname = shortHostname[:dot]
	}
	return &specifierContext{
		osRelease:     osRelease,
		hostname:      hostname,
		shortHostname: shortHostname,
		bootID:        readFileOneLine("/proc/sys/kernel/random/boot_id"),
		machineID:     readFileOneLine("/etc/machine-id"),
		kernelRelease: readFileOneLine("/proc/sys/kernel/osrelease"),
	}
}

// expandSpecifiers expands systemd-style %x specifiers per sysupdate.d(5).
// It performs a single left-to-right scan so that %% → % cannot trigger
// a second round of expansion.
func expandSpecifiers(s string, ctx *specifierContext) string {
	out, _, _ := expand(s, ctx, false)
	return out
}

// expandChecked is expandSpecifiers that also returns an error when a
// specifier expanded to an empty string: "specifier %w is empty: os-release
// has no VERSION_ID". The expansion is returned either way.
func expandChecked(s string, ctx *specifierContext) (string, error) {
	out, _, err := expand(s, ctx, false)
	return out, err
}

// expandAnySuite returns the any-suite variant of raw (see
// TargetSection.AnySuitePatterns): every specifier expanded as
// expandSpecifiers expands it, except %w, which becomes
// version.SuiteWildcard. expanded is expandSpecifiers(raw). It reports false
// when raw has no %w specifier, or when raw or its expansion already holds a
// NUL byte: such a pattern matches no file name, and its NUL must never turn
// into a wildcard.
func expandAnySuite(raw, expanded string, ctx *specifierContext) (string, bool) {
	if strings.Contains(expanded, version.SuiteWildcard) || strings.Contains(raw, version.SuiteWildcard) {
		return "", false
	}
	out, sawSuite, _ := expand(raw, ctx, true)
	if !sawSuite {
		return "", false
	}
	return out, true
}

// expand is the single-pass specifier scan. With anySuite, %w becomes
// version.SuiteWildcard instead of VERSION_ID. sawSuite reports whether a %w
// specifier (not "%%w") was found. empty names the first specifier that
// expanded to an empty string, and its source.
func expand(s string, ctx *specifierContext, anySuite bool) (out string, sawSuite bool, empty error) {
	if !strings.ContainsRune(s, '%') {
		return s, false, nil
	}

	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '%' || i+1 >= len(s) {
			b.WriteByte(s[i])
			i++
			continue
		}
		// We have a % followed by at least one character.
		var repl string
		switch s[i+1] {
		case 'A':
			repl = ctx.osRelease["IMAGE_VERSION"]
		case 'a':
			repl = goarchToSystemdArch()
		case 'B':
			repl = ctx.osRelease["BUILD_ID"]
		case 'b':
			repl = ctx.bootID
		case 'H':
			repl = ctx.hostname
		case 'l':
			repl = ctx.shortHostname
		case 'M':
			repl = ctx.osRelease["IMAGE_ID"]
		case 'm':
			repl = ctx.machineID
		case 'o':
			repl = ctx.osRelease["ID"]
		case 'T':
			repl = "/tmp"
		case 'V':
			repl = "/var/tmp"
		case 'v':
			repl = ctx.kernelRelease
		case 'w':
			sawSuite = true
			if anySuite {
				repl = version.SuiteWildcard
			} else {
				repl = ctx.osRelease["VERSION_ID"]
			}
		case 'W':
			repl = ctx.osRelease["VARIANT_ID"]
		case '%':
			repl = "%"
		default:
			// Unknown specifier — leave as-is.
			b.WriteByte(s[i])
			i++
			continue
		}
		if repl == "" && empty == nil {
			empty = fmt.Errorf("specifier %%%c is empty: %s", s[i+1], specifierSource(s[i+1]))
		}
		b.WriteString(repl)
		i += 2
	}
	return b.String(), sawSuite, empty
}

// specifierSource says where the value of a specifier comes from, for the
// message of an empty specifier.
func specifierSource(c byte) string {
	switch c {
	case 'A':
		return "os-release has no IMAGE_VERSION"
	case 'B':
		return "os-release has no BUILD_ID"
	case 'M':
		return "os-release has no IMAGE_ID"
	case 'o':
		return "os-release has no ID"
	case 'w':
		return "os-release has no VERSION_ID"
	case 'W':
		return "os-release has no VARIANT_ID"
	case 'b':
		return "/proc/sys/kernel/random/boot_id is empty or unreadable"
	case 'H', 'l':
		return "the hostname is empty"
	case 'm':
		return "/etc/machine-id is empty or unreadable"
	case 'v':
		return "/proc/sys/kernel/osrelease is empty or unreadable"
	default:
		return "no value"
	}
}

// goarchToSystemd maps Go architecture identifiers to systemd's naming convention.
// See the systemd architecture table in systemd.unit(5).
var goarchToSystemd = map[string]string{
	"amd64":    "x86-64",
	"386":      "x86",
	"arm64":    "arm64",
	"arm":      "arm",
	"riscv64":  "riscv64",
	"ppc64":    "ppc64",
	"ppc64le":  "ppc64-le",
	"s390x":    "s390x",
	"mips":     "mips",
	"mipsle":   "mips-le",
	"mips64":   "mips64",
	"mips64le": "mips64-le",
	"loong64":  "loongarch64",
}

func goarchToSystemdArch() string {
	if arch, ok := goarchToSystemd[runtime.GOARCH]; ok && arch != "" {
		return arch
	}
	return runtime.GOARCH
}

// readFileOneLine returns the first (and usually only) line of a file, trimmed.
func readFileOneLine(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimRight(string(data), "\n"), "\n")
	return strings.TrimSpace(line)
}

// OSReleasePaths are the os-release files consulted for %-specifier
// expansion and OS image naming, in order; the first readable one wins.
// SDK callers should inject paths via updex.RuntimePaths rather than
// mutating this variable; it remains for compatibility wrappers and tests
// that have not yet migrated.
var OSReleasePaths = []string{"/etc/os-release", "/usr/lib/os-release"}

// ImageNameFrom returns an identifier for the OS image this system runs,
// reading from the given os-release paths (first readable one wins).
// It returns the first non-empty value of VARIANT_ID, IMAGE_ID, and ID,
// in that order, or "" if none is set.
func ImageNameFrom(paths []string) string {
	osRelease := readOSReleaseFrom(paths)
	for _, key := range []string{"VARIANT_ID", "IMAGE_ID", "ID"} {
		if v := osRelease[key]; v != "" {
			return v
		}
	}
	return ""
}

// ImageName returns an identifier for the OS image this system runs,
// preferring VARIANT_ID (set by ublue-os images and Fedora variants),
// then IMAGE_ID (set by frostyard/snosi images), then ID as a last
// resort. It returns "" when os-release provides none of them.
//
// Deprecated: Use ImageNameFrom with explicit os-release paths.
func ImageName() string {
	return ImageNameFrom(OSReleasePaths)
}

// readOSReleaseFrom reads the first readable file in the given paths and
// returns its key-value pairs. This is the explicit-paths variant of readOSRelease.
func readOSReleaseFrom(paths []string) map[string]string {
	result := make(map[string]string)

	var data []byte
	var err error
	for _, path := range paths {
		if data, err = os.ReadFile(path); err == nil {
			break
		}
	}
	if err != nil {
		return result
	}

	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}

		key := parts[0]
		value := strings.Trim(parts[1], "\"'")
		result[key] = value
	}

	return result
}

// parsePatterns extracts all patterns from a space-separated list of alternatives
// e.g., "foo_@v.raw.xz foo_@v.raw" -> ["foo_@v.raw.xz", "foo_@v.raw"]
func parsePatterns(patterns string) []string {
	patterns = strings.TrimSpace(patterns)
	if patterns == "" {
		return nil
	}
	return strings.Fields(patterns)
}

// FilterTransfersByFeatures filters transfers based on enabled features.
// A transfer is included if it is active (see CheckTransferActivation):
// - It has no Features and no RequisiteFeatures (standalone, always included)
// - It has Features and at least one of them is enabled (OR logic)
// - It has RequisiteFeatures and all of them are enabled (AND logic)
// Both conditions must be satisfied if both are specified.
func FilterTransfersByFeatures(transfers []*Transfer, features []*Feature) []*Transfer {
	if len(features) == 0 {
		// No features defined, return all transfers
		return transfers
	}

	enabled := EnabledFeatureSet(features)
	var filtered []*Transfer
	for _, t := range transfers {
		if CheckTransferActivation(t, enabled).Active {
			filtered = append(filtered, t)
		}
	}
	return filtered
}

// EnabledFeatureSet returns the names of the features that are enabled and
// not masked (see IsFeatureEnabled), as a set. A name that is not in features
// is never in the set.
func EnabledFeatureSet(features []*Feature) map[string]bool {
	enabled := make(map[string]bool, len(features))
	for _, f := range features {
		if f.Enabled && !f.Masked {
			enabled[f.Name] = true
		}
	}
	return enabled
}

// TransferActivation says whether a transfer is active for a set of enabled
// features and, when it is not, why (sysupdate.d(5), "Features=" and
// "RequisiteFeatures=").
type TransferActivation struct {
	// Active is true when the transfer belongs to no feature, or when it
	// satisfies both conditions below.
	Active bool

	// MissingRequisites lists, in file order, the RequisiteFeatures= entries
	// that are not enabled. A transfer is active only when this is empty.
	MissingRequisites []string

	// NeedsOneOf lists the Features= entries when none of them is enabled.
	// It is empty when Features= is empty or when at least one entry is
	// enabled.
	NeedsOneOf []string
}

// CheckTransferActivation applies the sysupdate.d(5) activation rule to a
// transfer: it is active when Features= is empty or at least one listed
// feature is enabled (OR), and every feature in RequisiteFeatures= is
// enabled (AND). A transfer with neither list belongs to no feature and is
// always active. enabled is the set of enabled feature names (see
// EnabledFeatureSet); a name that is not in it, a feature that does not
// exist included, is not enabled.
func CheckTransferActivation(t *Transfer, enabled map[string]bool) TransferActivation {
	var a TransferActivation
	if feats := t.Transfer.Features; len(feats) > 0 {
		hasEnabled := false
		for _, name := range feats {
			if enabled[name] {
				hasEnabled = true
				break
			}
		}
		if !hasEnabled {
			a.NeedsOneOf = slices.Clone(feats)
		}
	}
	for _, name := range t.Transfer.RequisiteFeatures {
		if !enabled[name] {
			a.MissingRequisites = append(a.MissingRequisites, name)
		}
	}
	a.Active = len(a.NeedsOneOf) == 0 && len(a.MissingRequisites) == 0
	return a
}

// GetTransfersForFeature returns the transfers that are associated with a
// feature: the feature appears in their Features= or in their
// RequisiteFeatures=. It says nothing about whether a transfer is active, and
// must not decide what is downloaded, linked or removed: use
// CheckTransferActivation for that.
func GetTransfersForFeature(transfers []*Transfer, featureName string) []*Transfer {
	var result []*Transfer
	for _, t := range transfers {
		if slices.Contains(t.Transfer.Features, featureName) {
			result = append(result, t)
			continue
		}
		// Also check RequisiteFeatures
		if slices.Contains(t.Transfer.RequisiteFeatures, featureName) {
			result = append(result, t)
		}
	}
	return result
}
