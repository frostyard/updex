// Package catalog provides primitives for consuming sysext catalogs such as
// fedora-sysexts (https://fedora-sysexts.github.io/): repo configuration
// loading, sysext enumeration, and rendering of the catalog's published
// sysupdate .conf files into updex-managed .transfer/.feature files.
//
// The package deliberately has no built-in repos: catalogs like
// fedora-sysexts only apply to specific systems (ucore, Fedora
// atomic/CoreOS), so every repo comes from a *.catalog configuration file.
package catalog

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/ini.v1"
)

const catalogSuffix = ".catalog"

// ConfigRoots are the directories scanned for *.catalog repo definitions,
// in priority order (earlier roots win per filename). SDK callers should
// inject roots via updex.RuntimePaths rather than mutating this variable;
// it remains for compatibility wrappers and tests that have not yet migrated.
var ConfigRoots = []string{
	"/etc/updex/catalogs.d",
	"/run/updex/catalogs.d",
	"/usr/local/lib/updex/catalogs.d",
	"/usr/lib/updex/catalogs.d",
}

// ErrNoCatalogs is returned by LoadRepos when no *.catalog files exist in
// any ConfigRoots directory, so callers can print setup guidance.
var ErrNoCatalogs = errors.New("no catalogs configured")

// LoadReposFrom loads all configured catalog repos from the given configRoots,
// earlier roots winning per filename, sorted by name. It returns ErrNoCatalogs
// when no .catalog file exists anywhere. This is the explicit-roots variant of
// LoadRepos.
func LoadReposFrom(configRoots []string) ([]Repo, error) {
	files := make(map[string]string) // name -> path, first root wins

	for _, dir := range configRoots {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("failed to read directory %s: %w", dir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), catalogSuffix) {
				continue
			}
			name := strings.TrimSuffix(entry.Name(), catalogSuffix)
			if _, exists := files[name]; !exists {
				files[name] = filepath.Join(dir, entry.Name())
			}
		}
	}

	if len(files) == 0 {
		return nil, ErrNoCatalogs
	}

	repos := make([]Repo, 0, len(files))
	for name, path := range files {
		repo, err := parseRepoFile(name, path)
		if err != nil {
			return nil, fmt.Errorf("failed to parse %s: %w", path, err)
		}
		repos = append(repos, repo)
	}

	slices.SortFunc(repos, func(a, b Repo) int {
		return cmp.Compare(a.Name, b.Name)
	})

	return repos, nil
}

// ErrRepoNotFound is returned by LoadRepoFrom when no root holds a
// <name>.catalog file.
var ErrRepoNotFound = errors.New("catalog not configured")

// LoadRepoFrom loads the single repo name from the first of configRoots that
// holds <name>.catalog, the same file LoadReposFrom would pick: entries are
// found with os.Lstat, so a dangling or otherwise unloadable higher-priority
// symlink is selected and fails to parse rather than letting a lower root
// win. Unlike LoadReposFrom, an invalid file for another repo cannot make it
// fail. It returns ErrRepoNotFound when no root holds the file.
func LoadRepoFrom(configRoots []string, name string) (Repo, error) {
	if !repoNamePattern.MatchString(name) {
		return Repo{}, fmt.Errorf("invalid catalog name %q (allowed: [a-zA-Z0-9_-]+)", name)
	}
	for _, dir := range configRoots {
		path := filepath.Join(dir, name+catalogSuffix)
		info, err := os.Lstat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return Repo{}, fmt.Errorf("failed to stat %s: %w", path, err)
		}
		// Mirror LoadReposFrom, whose os.ReadDir entries skip only real
		// directories.
		if info.IsDir() {
			continue
		}
		repo, err := parseRepoFile(name, path)
		if err != nil {
			return Repo{}, fmt.Errorf("failed to parse %s: %w", path, err)
		}
		return repo, nil
	}
	return Repo{}, ErrRepoNotFound
}

// LoadRepos loads all configured catalog repos from ConfigRoots, earlier
// roots winning per filename, sorted by name. It returns ErrNoCatalogs when
// no .catalog file exists anywhere.
//
// Deprecated: Use LoadReposFrom with explicit catalog roots.
func LoadRepos() ([]Repo, error) {
	return LoadReposFrom(ConfigRoots)
}

// Repo describes one configured catalog repo, loaded from a
// <name>.catalog INI file:
//
//	[Catalog]
//	SiteURL=https://extensions.fcos.fr/fedora
//	ListURL=https://api.github.com/repos/fedora-sysexts/fedora/contents/
//	# Component=catalog-fedora   (optional; default catalog-<name>)
//	# AllowInsecure=no           (optional; permits non-HTTPS URLs when yes)
//	# AllowUnsigned=no           (optional; honors the catalog's Verify= when yes)
type Repo struct {
	// Name is the repo name, derived from the .catalog filename stem.
	Name string
	// SiteURL is the base URL sysext artifacts are served from; the
	// catalog's <name>.conf, SHA256SUMS, and .raw files all resolve
	// beneath <SiteURL>/<sysext>/. Required, stored without trailing slash,
	// and HTTPS unless AllowInsecure is true.
	SiteURL string
	// ListURL is a GitHub contents API endpoint (or compatible) used to
	// enumerate available sysexts. Optional: without it list/search skip
	// this repo; add/remove only need SiteURL. HTTPS unless AllowInsecure
	// is true.
	ListURL string
	// Component is the systemd-sysupdate component that added sysexts'
	// .transfer/.feature files are written under (sysupdate.<Component>.d).
	// Defaults to "catalog-<name>".
	Component string
	// AllowInsecure permits non-HTTPS SiteURL and ListURL values. It is
	// intended only for explicitly trusted development and test endpoints.
	AllowInsecure bool
	// AllowUnsigned lets the catalog's published Verify= value decide whether
	// its SHA256SUMS must carry a GPG signature. Without it, verification is
	// always required for this repo's transfers regardless of what the
	// catalog or the generated .transfer says. It is independent of
	// AllowInsecure, and cannot be combined with it: HTTPS is the only origin
	// authentication an unsigned catalog has left. SHA256 checks still apply.
	AllowUnsigned bool
}

// repoNamePattern matches valid repo and component names, mirroring the
// systemd-sysupdate component charset (see sysupdate.d(5)) since both repo
// names and Component values become component directory names.
var repoNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// RepoByName returns the repo with the given name from repos.
func RepoByName(repos []Repo, name string) (Repo, bool) {
	for _, r := range repos {
		if r.Name == name {
			return r, true
		}
	}
	return Repo{}, false
}

func parseRepoFile(name, path string) (Repo, error) {
	if !repoNamePattern.MatchString(name) {
		return Repo{}, fmt.Errorf("invalid catalog name %q (allowed: [a-zA-Z0-9_-]+)", name)
	}

	cfg, err := ini.Load(path)
	if err != nil {
		return Repo{}, fmt.Errorf("failed to load INI file: %w", err)
	}

	sec, err := cfg.GetSection("Catalog")
	if err != nil {
		return Repo{}, fmt.Errorf("missing [Catalog] section")
	}

	repo := Repo{
		Name:      name,
		Component: "catalog-" + name,
	}
	if key, err := sec.GetKey("SiteURL"); err == nil {
		repo.SiteURL = strings.TrimRight(key.String(), "/")
	}
	if key, err := sec.GetKey("ListURL"); err == nil {
		repo.ListURL = key.String()
	}
	if key, err := sec.GetKey("Component"); err == nil && key.String() != "" {
		repo.Component = key.String()
	}
	if key, err := sec.GetKey("AllowInsecure"); err == nil {
		repo.AllowInsecure, err = key.Bool()
		if err != nil {
			return Repo{}, fmt.Errorf("invalid AllowInsecure value: %w", err)
		}
	}
	if key, err := sec.GetKey("AllowUnsigned"); err == nil {
		repo.AllowUnsigned, err = key.Bool()
		if err != nil {
			return Repo{}, fmt.Errorf("invalid AllowUnsigned value: %w", err)
		}
	}

	if repo.SiteURL == "" {
		return Repo{}, fmt.Errorf("SiteURL is required")
	}
	if repo.AllowUnsigned && repo.AllowInsecure {
		return Repo{}, fmt.Errorf("AllowUnsigned=yes cannot be combined with AllowInsecure=yes: an unsigned catalog relies on HTTPS to authenticate its origin")
	}
	if err := validateRepoURL("SiteURL", repo.SiteURL, repo.AllowInsecure); err != nil {
		return Repo{}, err
	}
	if repo.ListURL != "" {
		if err := validateRepoURL("ListURL", repo.ListURL, repo.AllowInsecure); err != nil {
			return Repo{}, err
		}
	}
	if !repoNamePattern.MatchString(repo.Component) {
		return Repo{}, fmt.Errorf("invalid Component %q (allowed: [a-zA-Z0-9_-]+)", repo.Component)
	}

	return repo, nil
}

func validateRepoURL(field, value string, allowInsecure bool) error {
	parsed, err := url.Parse(value)
	if err != nil {
		return fmt.Errorf("invalid %s: %w", field, err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("%s must be an absolute URL", field)
	}

	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && scheme != "http" {
		return fmt.Errorf("%s must use http or https", field)
	}
	if scheme != "https" && !allowInsecure {
		return fmt.Errorf("%s must use https unless AllowInsecure=yes", field)
	}
	return nil
}
