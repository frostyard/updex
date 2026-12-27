package updex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/frostyard/updex/v2/catalog"
	"github.com/frostyard/updex/v2/config"
	"github.com/frostyard/updex/v2/download"
	"github.com/frostyard/updex/v2/internal/dirmode"
	"github.com/frostyard/updex/v2/sysext"
	"github.com/frostyard/updex/v2/version"
)

// catalogRepos loads the configured catalog repos, translating the empty
// configuration into actionable guidance. Catalog operations are
// component-scoped, so they cannot be combined with a Definitions override.
func (c *Client) catalogRepos() ([]catalog.Repo, error) {
	if c.config.Definitions != "" {
		return nil, fmt.Errorf("catalog operations cannot be combined with a definitions override (--definitions)")
	}
	repos, err := catalog.LoadReposFrom(c.paths.catalogConfigRoots)
	if errors.Is(err, catalog.ErrNoCatalogs) {
		firstRoot := ""
		if len(c.paths.catalogConfigRoots) > 0 {
			firstRoot = c.paths.catalogConfigRoots[0]
		}
		return nil, fmt.Errorf("no catalogs configured: create a <name>.catalog file under %s (see the catalogs section of docs/specs/cli-reference.md in the updex repository)", firstRoot)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load catalogs: %w", err)
	}
	return repos, nil
}

// catalogRepo resolves a single configured repo by name.
func (c *Client) catalogRepo(repos []catalog.Repo, name string) (catalog.Repo, error) {
	repo, ok := catalog.RepoByName(repos, name)
	if !ok {
		var names []string
		for _, r := range repos {
			names = append(names, r.Name)
		}
		return catalog.Repo{}, fmt.Errorf("unknown catalog %q (configured: %s)", name, strings.Join(names, ", "))
	}
	return repo, nil
}

// CatalogList enumerates the sysexts available from the configured catalog
// repos, marking those already installed (added) and enabled. Repos without
// a ListURL are skipped with a warning unless explicitly selected via
// opts.Repo, in which case the missing ListURL is an error.
func (c *Client) CatalogList(ctx context.Context, opts CatalogListOptions) ([]CatalogEntry, error) {
	repos, err := c.catalogRepos()
	if err != nil {
		return nil, err
	}

	if opts.Repo != "" {
		repo, err := c.catalogRepo(repos, opts.Repo)
		if err != nil {
			return nil, err
		}
		repos = []catalog.Repo{repo}
	}

	// Non-nil so an empty listing serializes as JSON [] rather than null.
	entries := make([]CatalogEntry, 0)

	for _, repo := range repos {
		if repo.ListURL == "" {
			if opts.Repo != "" {
				return nil, fmt.Errorf("catalog %q has no ListURL configured; listing is unavailable", repo.Name)
			}
			c.warn("catalog %q has no ListURL configured; skipping", repo.Name)
			continue
		}

		c.msg("Listing catalog %q", repo.Name)
		names, cacheRes, err := catalog.CachedListIn(ctx, c.httpClient, repo, catalog.CachedListOptions{
			NoCache: opts.NoCache,
		}, c.paths.catalogCacheDir)
		if err != nil {
			return nil, err
		}
		switch {
		case cacheRes.Stale:
			c.warn("live fetch for catalog %q failed; using stale cached listing (age %s)",
				repo.Name, cacheRes.Age.Round(time.Minute))
		case cacheRes.FromCache && cacheRes.Age > 0:
			c.msg("Using cached listing for %q (age %s); use --no-cache to refresh",
				repo.Name, cacheRes.Age.Round(time.Minute))
		}
		if cacheRes.WriteErr != nil {
			c.warn("failed to persist listing cache for %q", repo.Name)
		}

		features, err := config.LoadComponentFeaturesIn(repo.Component, c.paths.definitionRoots)
		if err != nil {
			return nil, fmt.Errorf("failed to load features for component %q: %w", repo.Component, err)
		}

		for _, name := range names {
			if opts.Search != "" && !strings.Contains(name, opts.Search) {
				continue
			}
			entry := CatalogEntry{Name: name, Repo: repo.Name}
			for _, f := range features {
				if f.Name != name {
					continue
				}
				// Installed means "this repo's catalog add wrote this
				// definition". A same-named feature that is hand-written,
				// package-shipped, or added from another catalog sharing
				// this Component is not this repo's install. f.FilePath is
				// the highest-priority (i.e. /etc) file, which is where
				// catalog add writes.
				if owner, ok := catalog.GeneratedFileRepo(f.FilePath); !ok || owner != repo.Name {
					break
				}
				entry.Installed = true
				entry.Enabled = f.Enabled && !f.Masked
				break
			}
			entries = append(entries, entry)
		}
	}

	return entries, nil
}

// CatalogAdd installs a sysext from a configured catalog: it fetches the
// catalog's published transfer definition, writes the generated
// .transfer/.feature files into the repo's component directory, and enables
// the feature with an immediate download (EnableFeature with Now). From
// then on the sysext is managed by the standard feature operations; only
// CatalogRemove knows it came from a catalog.
//
// Except in a dry run, CatalogAdd holds the operation lock; when another
// updex operation holds it, CatalogAdd changes nothing and returns an error
// that wraps ErrBusy.
func (c *Client) CatalogAdd(ctx context.Context, name string, opts CatalogAddOptions) (*CatalogAddResult, error) {
	if err := catalog.ValidateSysextName(name); err != nil {
		return nil, err
	}
	release, err := c.lockMutation(opts.DryRun)
	if err != nil {
		return nil, err
	}
	defer release()
	// A real add ends in EnableFeature(Now), so it ends in a link. Refuse a
	// runner that cannot be told where to link before any definition is
	// written, rather than part-way through the add's rollback transaction.
	if !opts.DryRun {
		if err := c.requireLinkableRunner(); err != nil {
			return nil, err
		}
	}
	repos, err := c.catalogRepos()
	if err != nil {
		return nil, err
	}

	type hit struct {
		repo catalog.Repo
		conf []byte
	}
	var hits []hit

	if opts.Repo != "" {
		repo, err := c.catalogRepo(repos, opts.Repo)
		if err != nil {
			return nil, err
		}
		conf, err := catalog.FetchConf(ctx, c.httpClient, repo, name)
		if err != nil {
			return nil, err
		}
		hits = append(hits, hit{repo, conf})
	} else {
		for _, repo := range repos {
			conf, err := catalog.FetchConf(ctx, c.httpClient, repo, name)
			if errors.Is(err, catalog.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			hits = append(hits, hit{repo, conf})
		}
		if len(hits) == 0 {
			return nil, fmt.Errorf("%q not found in any configured catalog", name)
		}
		if len(hits) > 1 {
			var candidates []string
			for _, h := range hits {
				candidates = append(candidates, h.repo.Name+"/"+name)
			}
			return nil, fmt.Errorf("%q exists in multiple catalogs; specify one of: %s", name, strings.Join(candidates, ", "))
		}
	}

	repo, conf := hits[0].repo, hits[0].conf

	transferData, err := catalog.RenderTransferTo(conf, repo, name, c.paths.catalogTargetPath)
	if err != nil {
		return nil, err
	}
	featureData := catalog.RenderFeature(repo, name)

	dir := config.EtcComponentDirIn(repo.Component, c.paths.definitionRoots)
	result := &CatalogAddResult{
		Name:         name,
		Repo:         repo.Name,
		Component:    repo.Component,
		TransferFile: filepath.Join(dir, name+".transfer"),
		FeatureFile:  filepath.Join(dir, name+".feature"),
		DryRun:       opts.DryRun,
	}

	// Refuse to overwrite definitions this repo did not generate. The
	// marker header names its generating repo, so a hand-written file, a
	// package-shipped one, or another catalog's file sharing this
	// Component all stop the add rather than being clobbered.
	existedBefore := false
	for _, path := range []string{result.TransferFile, result.FeatureFile} {
		exists, err := managedFileExists(path)
		if err != nil {
			return nil, fmt.Errorf("cannot determine whether %s exists: %w", path, err)
		}
		if !exists {
			continue
		}
		owner, ok := catalog.GeneratedFileRepo(path)
		if !ok {
			return nil, fmt.Errorf("refusing to overwrite %s: not generated by updex catalog", path)
		}
		if owner != repo.Name {
			return nil, fmt.Errorf("refusing to overwrite %s: generated by catalog %q, not %q", path, owner, repo.Name)
		}
		existedBefore = true
	}

	if opts.DryRun {
		c.msg("Would write %s", result.TransferFile)
		c.msg("Would write %s", result.FeatureFile)
		c.msg("Would enable feature %q and download extensions", name)
		return result, nil
	}

	// Snapshot everything the add is about to touch so a failure restores
	// the previous state exactly: a fresh add rolls back to nothing, a
	// re-add rolls back to its previously working definitions. Every
	// failure past this point must go through rollback — a half-written
	// definition is as damaging as a half-installed one. Each individual
	// definition write is atomic, while the snapshots protect the
	// multi-file transaction.
	dropInDir := filepath.Join(dir, name+".feature.d")
	snapshots := []fileSnapshot{
		snapshotFile(result.TransferFile),
		snapshotFile(result.FeatureFile),
		snapshotFile(filepath.Join(dropInDir, updexDropInName)),
	}
	var managedState *catalogManagedStateSnapshot
	rollback := func() error {
		if existedBefore {
			c.warn("add failed; restoring previous catalog state")
		} else {
			c.warn("add failed; rolling back generated catalog state")
		}
		var rollbackErrs []error
		if managedState != nil {
			if err := managedState.restore(); err != nil {
				rollbackErrs = append(rollbackErrs, err)
			}
		}
		for i := len(snapshots) - 1; i >= 0; i-- {
			s := snapshots[i]
			if s.existed && !s.captured {
				c.warn("leaving %s as-is: its contents could not be read when the add started", s.path)
			}
			if err := s.restore(); err != nil {
				rollbackErrs = append(rollbackErrs, err)
			}
		}
		// Only removes directories left empty, so administrator drop-ins
		// and a pre-existing component keep their contents.
		_ = os.Remove(dropInDir)
		if !existedBefore {
			_ = os.Remove(dir)
		}
		return errors.Join(rollbackErrs...)
	}
	fail := func(operationErr error) (*CatalogAddResult, error) {
		return result, errors.Join(operationErr, rollback())
	}

	if err := dirmode.MkdirAll(dir, 0o755); err != nil {
		return fail(fmt.Errorf("failed to create component directory: %w", err))
	}
	if err := writeManagedFile(result.TransferFile, string(transferData)); err != nil {
		return fail(fmt.Errorf("failed to write transfer file: %w", err))
	}
	if err := writeManagedFile(result.FeatureFile, string(featureData)); err != nil {
		return fail(fmt.Errorf("failed to write feature file: %w", err))
	}

	transfers, err := config.LoadComponentTransfersIn(repo.Component, c.paths.definitionRoots, c.paths.osReleasePaths)
	if err != nil {
		return fail(fmt.Errorf("failed to load generated transfer: %w", err))
	}
	var generatedTransfer *config.Transfer
	for _, transfer := range transfers {
		if transfer.Component == name {
			generatedTransfer = transfer
			break
		}
	}
	if generatedTransfer == nil {
		return fail(fmt.Errorf("generated transfer %q was not loadable", name))
	}
	state, err := snapshotCatalogManagedState(generatedTransfer, c.paths.sysextLinkDir)
	if err != nil {
		return fail(fmt.Errorf("failed to snapshot catalog-managed install state: %w", err))
	}
	managedState = &state
	defer func() {
		if err := managedState.cleanup(); err != nil {
			c.warn("failed to clean catalog rollback snapshots: %v", err)
		}
	}()
	c.msg("Added %s/%s to %s", repo.Name, name, dir)

	// enable installs every active transfer of the feature, but only the
	// generated one is snapshotted. Note the others so a failed refresh
	// does not claim a clean rollback over their staged images and links.
	var unsnapshotted []string
	if features, domain, err := c.loadDomain(repo.Component); err != nil {
		unsnapshotted = append(unsnapshotted, "(unknown: could not load definitions: "+err.Error()+")")
	} else {
		for _, t := range splitFeatureTransfers(features, domain, name, true).active {
			if t.Component != name {
				unsnapshotted = append(unsnapshotted, t.Component)
			}
		}
	}

	enableResult, err := c.enableFeature(ctx, name, EnableFeatureOptions{
		Now:       true,
		NoRefresh: opts.NoRefresh,
		Component: repo.Component,
	})
	result.Enable = enableResult
	if err != nil {
		rollbackErr := rollback()
		if enableResult != nil {
			// The rollback changed what the enable has read from the host, and
			// a reboot does not finish an add that was rolled back.
			enableResult.State = nil
			enableResult.RebootRequired = false
			enableResult.NextActionMessage = ""
			if enableResult.RefreshError != "" {
				enableResult.NextActionMessage = catalogRefreshFailureAdvice(name, result, existedBefore, err, rollbackErr, unsnapshotted)
			}
		}
		return result, errors.Join(err, rollbackErr)
	}

	return result, nil
}

// catalogRefreshFailureAdvice replaces the standalone-enable advice after a
// catalog add whose final refresh failed. EnableFeature's own message says
// the feature is enabled and a reboot will activate it, which is false once
// the add has been rolled back. It reports the on-disk outcome only; it
// does not infer the live merge state, except to repeat that the refresh
// itself reported ErrActivationIncomplete.
func catalogRefreshFailureAdvice(name string, result *CatalogAddResult, existedBefore bool, refreshErr, rollbackErr error, unsnapshotted []string) string {
	var msg string
	if rollbackErr == nil && len(unsnapshotted) > 0 {
		msg = fmt.Sprintf("Catalog add of '%s' failed at the sysext refresh. Its definitions were rolled back, but the rollback is incomplete or uncertain: the feature also installs other transfers (%s) that the add does not snapshot, so their staged images and sysext links may remain on disk. Inspect the staged images and sysext links for those transfers and remove them if unwanted, address the refresh problem, then retry the add. Do not assume the feature is installed, active or restored", name, strings.Join(unsnapshotted, ", "))
	} else if rollbackErr != nil {
		msg = fmt.Sprintf("Catalog add of '%s' failed at the sysext refresh and its rollback is incomplete or uncertain: the on-disk state may be partly restored. Inspect %s, %s and the sysext links and staged images, and resolve the rollback errors reported with this failure before retrying", name, result.TransferFile, result.FeatureFile)
		if existedBefore {
			msg += "; previous definitions existed and were not confirmed restored"
		}
		msg += ". Do not assume the feature is installed, active or restored"
	} else if existedBefore {
		msg = fmt.Sprintf("Catalog add of '%s' failed at the sysext refresh and was rolled back: the previous definitions were restored on disk, together with any staged images and sysext link that existed before the add. Address the refresh problem and retry the add", name)
	} else {
		msg = fmt.Sprintf("Catalog add of '%s' failed at the sysext refresh and was rolled back: the definitions this add generated and the staged images and links it created were removed. Staged images or a sysext link that already existed before the add were left in place. Address the refresh problem and retry the add", name)
	}
	if errors.Is(refreshErr, sysext.ErrActivationIncomplete) {
		msg += ". The refresh reported that extensions were merged before activation failed; the live merge state is not known to match the restored files"
	}
	return msg
}

// fileSnapshot captures a file's contents (or its absence) so a failed
// operation can restore exactly what was there before.
type fileSnapshot struct {
	path string
	data []byte
	mode os.FileMode
	// existed records that something was at path when the snapshot was
	// taken, even if its contents could not be read.
	existed bool
	// captured records that data holds those contents. A path that
	// existed but could not be read (a directory, an unreadable file) is
	// existed && !captured, and restore leaves it strictly alone —
	// removing it would destroy state this snapshot cannot rebuild.
	captured bool
}

func snapshotFile(path string) fileSnapshot {
	s := fileSnapshot{path: path, mode: 0644}
	// Lstat, not Stat: a symlink is state in its own right. Reading and
	// rewriting its target would both mis-capture it and write outside
	// the component directory on restore.
	info, err := os.Lstat(path)
	if err != nil {
		return s
	}
	s.existed = true
	if !info.Mode().IsRegular() {
		return s
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return s
	}
	s.data, s.mode, s.captured = data, info.Mode().Perm(), true
	return s
}

// restore rewrites the captured contents, or removes the file when it did
// not exist at snapshot time. It is a no-op for a path that existed but
// whose contents could not be captured. Restoration errors are returned so
// the caller can preserve both the operation and rollback failures.
func (s fileSnapshot) restore() error {
	switch {
	case !s.existed:
		if err := os.Remove(s.path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove newly created %s: %w", s.path, err)
		}
	case !s.captured:
		// Nothing to rewrite and nothing safe to delete.
	default:
		if err := dirmode.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
			return fmt.Errorf("recreate parent for %s: %w", s.path, err)
		}
		if err := writeManagedFileWithMode(s.path, s.data, s.mode); err != nil {
			return fmt.Errorf("restore %s: %w", s.path, err)
		}
	}
	return nil
}

type filesystemEntryKind uint8

const (
	filesystemEntryAbsent filesystemEntryKind = iota
	filesystemEntryRegular
	filesystemEntrySymlink
)

type filesystemEntrySnapshot struct {
	path       string
	kind       filesystemEntryKind
	backupPath string
	linkTarget string
}

func snapshotFilesystemEntry(path string) (filesystemEntrySnapshot, error) {
	snapshot := filesystemEntrySnapshot{path: path, kind: filesystemEntryAbsent}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return snapshot, nil
	}
	if err != nil {
		return snapshot, err
	}
	switch {
	case info.Mode().IsRegular():
		source, err := os.Open(path)
		if err != nil {
			return snapshot, err
		}
		defer source.Close()
		sourceInfo, err := source.Stat()
		if err != nil {
			return snapshot, err
		}
		if !sourceInfo.Mode().IsRegular() || !os.SameFile(info, sourceInfo) {
			return snapshot, fmt.Errorf("%s changed while preparing its rollback snapshot", path)
		}
		backup, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".rollback-*")
		if err != nil {
			return snapshot, err
		}
		backupPath := backup.Name()
		removeBackup := true
		defer func() {
			if removeBackup {
				_ = backup.Close()
				_ = os.Remove(backupPath)
			}
		}()
		if _, err := io.Copy(backup, source); err != nil {
			return snapshot, err
		}
		if err := backup.Chmod(info.Mode().Perm()); err != nil {
			return snapshot, err
		}
		if err := backup.Sync(); err != nil {
			return snapshot, err
		}
		if err := backup.Close(); err != nil {
			return snapshot, err
		}
		removeBackup = false
		snapshot.kind = filesystemEntryRegular
		snapshot.backupPath = backupPath
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return snapshot, err
		}
		snapshot.kind = filesystemEntrySymlink
		snapshot.linkTarget = target
	default:
		return snapshot, fmt.Errorf("%s is not a regular file or symlink (mode %s)", path, info.Mode().Type())
	}
	return snapshot, nil
}

func (s filesystemEntrySnapshot) restore() error {
	switch s.kind {
	case filesystemEntryAbsent:
		if err := os.Remove(s.path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove newly created %s: %w", s.path, err)
		}
	case filesystemEntryRegular:
		if err := dirmode.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
			return fmt.Errorf("recreate parent for %s: %w", s.path, err)
		}
		if err := os.Rename(s.backupPath, s.path); err != nil {
			return fmt.Errorf("restore %s: %w", s.path, err)
		}
	case filesystemEntrySymlink:
		if err := dirmode.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
			return fmt.Errorf("recreate parent for %s: %w", s.path, err)
		}
		temp := fmt.Sprintf("%s.rollback-%d", s.path, time.Now().UnixNano())
		if err := os.Symlink(s.linkTarget, temp); err != nil {
			return fmt.Errorf("prepare symlink restoration for %s: %w", s.path, err)
		}
		if err := os.Rename(temp, s.path); err != nil {
			_ = os.Remove(temp)
			return fmt.Errorf("restore symlink %s: %w", s.path, err)
		}
	}
	return nil
}

func (s filesystemEntrySnapshot) cleanup() error {
	if s.backupPath == "" {
		return nil
	}
	if err := os.Remove(s.backupPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove rollback snapshot %s: %w", s.backupPath, err)
	}
	return nil
}

type catalogManagedStateSnapshot struct {
	targetDir        string
	targetDirExisted bool
	patterns         []*version.Pattern
	staged           map[string]filesystemEntrySnapshot
	link             filesystemEntrySnapshot
}

func snapshotCatalogManagedState(transfer *config.Transfer, sysextLinkDir string) (catalogManagedStateSnapshot, error) {
	var installedPatterns []string
	for _, pattern := range transfer.Target.Patterns() {
		installedPatterns = append(installedPatterns, pattern)
		if stripped := download.StripCompressionSuffix(pattern); stripped != pattern {
			installedPatterns = append(installedPatterns, stripped)
		}
	}
	patterns, firstErr := version.ParsePatterns(installedPatterns)
	if len(patterns) == 0 {
		return catalogManagedStateSnapshot{}, fmt.Errorf("invalid target pattern: %w", firstErr)
	}
	targetDir := transfer.Target.Path
	if targetDir == "" {
		targetDir = sysextLinkDir
	}
	state := catalogManagedStateSnapshot{
		targetDir: targetDir,
		patterns:  patterns,
		staged:    make(map[string]filesystemEntrySnapshot),
	}
	if _, err := os.Lstat(targetDir); err == nil {
		state.targetDirExisted = true
	} else if !os.IsNotExist(err) {
		return catalogManagedStateSnapshot{}, fmt.Errorf("inspect staging directory %s: %w", targetDir, err)
	}
	entries, err := os.ReadDir(targetDir)
	if err != nil && state.targetDirExisted {
		return catalogManagedStateSnapshot{}, fmt.Errorf("read staging directory %s: %w", targetDir, err)
	}
	if err != nil && !os.IsNotExist(err) {
		return catalogManagedStateSnapshot{}, fmt.Errorf("read staging directory %s: %w", targetDir, err)
	}
	for _, entry := range entries {
		if !matchesCatalogTarget(entry.Name(), patterns) {
			continue
		}
		path := filepath.Join(targetDir, entry.Name())
		snapshot, err := snapshotFilesystemEntry(path)
		if err != nil {
			return catalogManagedStateSnapshot{}, errors.Join(
				fmt.Errorf("snapshot staged image %s: %w", path, err),
				state.cleanup(),
			)
		}
		state.staged[path] = snapshot
	}

	linkName := sysext.SysextLinkName(transfer)
	if linkName == "" {
		return catalogManagedStateSnapshot{}, errors.Join(
			fmt.Errorf("cannot determine sysext link name"),
			state.cleanup(),
		)
	}
	link, err := snapshotFilesystemEntry(filepath.Join(sysextLinkDir, linkName))
	if err != nil {
		return catalogManagedStateSnapshot{}, errors.Join(
			fmt.Errorf("snapshot sysext link: %w", err),
			state.cleanup(),
		)
	}
	state.link = link
	return state, nil
}

func (s catalogManagedStateSnapshot) restore() error {
	var rollbackErrs []error
	entries, err := os.ReadDir(s.targetDir)
	if err == nil {
		for _, entry := range entries {
			if !matchesCatalogTarget(entry.Name(), s.patterns) {
				continue
			}
			path := filepath.Join(s.targetDir, entry.Name())
			if _, existed := s.staged[path]; existed {
				continue
			}
			info, err := os.Lstat(path)
			if err != nil {
				rollbackErrs = append(rollbackErrs, fmt.Errorf("inspect newly staged image %s: %w", path, err))
				continue
			}
			if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
				continue
			}
			if err := os.Remove(path); err != nil {
				rollbackErrs = append(rollbackErrs, fmt.Errorf("remove newly staged image %s: %w", path, err))
			}
		}
	} else if !os.IsNotExist(err) {
		rollbackErrs = append(rollbackErrs, fmt.Errorf("read staging directory %s during rollback: %w", s.targetDir, err))
	}
	for _, snapshot := range s.staged {
		if err := snapshot.restore(); err != nil {
			rollbackErrs = append(rollbackErrs, err)
		}
	}
	if err := s.link.restore(); err != nil {
		rollbackErrs = append(rollbackErrs, err)
	}
	if !s.targetDirExisted {
		_ = os.Remove(s.targetDir)
	}
	return errors.Join(rollbackErrs...)
}

func (s catalogManagedStateSnapshot) cleanup() error {
	var cleanupErrs []error
	for _, snapshot := range s.staged {
		if err := snapshot.cleanup(); err != nil {
			cleanupErrs = append(cleanupErrs, err)
		}
	}
	if err := s.link.cleanup(); err != nil {
		cleanupErrs = append(cleanupErrs, err)
	}
	return errors.Join(cleanupErrs...)
}

func matchesCatalogTarget(name string, patterns []*version.Pattern) bool {
	for _, pattern := range patterns {
		if pattern.Matches(name) {
			return true
		}
	}
	return false
}

// CatalogRemove undoes CatalogAdd for a sysext: it disables the feature
// with full cleanup (DisableFeature with Now: unmerge, remove downloaded
// images and the /var/lib/extensions link — requiring opts.Force when the
// extension is currently merged) and deletes the generated
// .transfer/.feature files and drop-ins from the repo's /etc component
// directory.
//
// Except in a dry run, CatalogRemove holds the operation lock; when another
// updex operation holds it, CatalogRemove changes nothing and returns an error
// that wraps ErrBusy.
func (c *Client) CatalogRemove(ctx context.Context, name string, opts CatalogRemoveOptions) (*CatalogRemoveResult, error) {
	if err := catalog.ValidateSysextName(name); err != nil {
		return nil, err
	}
	release, err := c.lockMutation(opts.DryRun)
	if err != nil {
		return nil, err
	}
	defer release()
	repos, err := c.catalogRepos()
	if err != nil {
		return nil, err
	}

	if opts.Repo != "" {
		repo, err := c.catalogRepo(repos, opts.Repo)
		if err != nil {
			return nil, err
		}
		repos = []catalog.Repo{repo}
	}

	// A sysext is catalog-managed only when its feature file in the repo's
	// /etc component directory carries a marker header naming *this* repo.
	// A same-named feature that merely lives in the same component
	// (hand-written, package-shipped, defined in a lower root, or added
	// from a different catalog sharing the Component) must never be
	// disabled or deleted here.
	var owners []catalog.Repo
	for _, repo := range repos {
		featureFile := filepath.Join(config.EtcComponentDirIn(repo.Component, c.paths.definitionRoots), name+".feature")
		if owner, ok := catalog.GeneratedFileRepo(featureFile); ok && owner == repo.Name {
			owners = append(owners, repo)
		}
	}

	if len(owners) == 0 {
		return nil, fmt.Errorf("%q is not a catalog-managed sysext (no generated definition found)", name)
	}
	if len(owners) > 1 {
		var candidates []string
		for _, r := range owners {
			candidates = append(candidates, r.Name+"/"+name)
		}
		return nil, fmt.Errorf("%q is managed by multiple catalogs; specify one of: %s", name, strings.Join(candidates, ", "))
	}
	repo := owners[0]

	dir := config.EtcComponentDirIn(repo.Component, c.paths.definitionRoots)
	transferFile := filepath.Join(dir, name+".transfer")
	dropInDir := filepath.Join(dir, name+".feature.d")

	// Validate both definitions *before* anything destructive runs.
	// DisableFeature{Now} removes images and links described by whatever
	// transfer currently claims this feature, so discovering a foreign
	// transfer — or a path we refuse to manage, such as a symlink —
	// afterwards would mean having already destroyed state belonging to a
	// definition we then decline to delete.
	featureFile := filepath.Join(dir, name+".feature")
	if _, err := managedFileExists(featureFile); err != nil {
		return nil, fmt.Errorf("cannot determine whether %s exists: %w", featureFile, err)
	}
	transferExists, err := managedFileExists(transferFile)
	if err != nil {
		return nil, fmt.Errorf("cannot determine whether %s exists: %w", transferFile, err)
	}
	if transferExists {
		if owner, ok := catalog.GeneratedFileRepo(transferFile); !ok || owner != repo.Name {
			return nil, fmt.Errorf(
				"refusing to remove %q: %s was not generated by catalog %q; disable it with 'updex features disable %s --now' and remove the files manually",
				name, transferFile, repo.Name, name)
		}
	}

	result := &CatalogRemoveResult{
		Name:      name,
		Repo:      repo.Name,
		Component: repo.Component,
		DryRun:    opts.DryRun,
	}

	// The definitions go away, so a setting that overrides the saved one does
	// not matter here.
	disableResult, err := c.disableFeature(ctx, name, DisableFeatureOptions{
		Now:       true,
		Force:     opts.Force,
		DryRun:    opts.DryRun,
		NoRefresh: opts.NoRefresh,
		Component: repo.Component,
	}, false)
	result.Disable = disableResult
	if err != nil {
		return result, err
	}

	// Only updex's own drop-in is removed: anything else in the
	// <name>.feature.d directory (e.g. an administrator's 50-local.conf)
	// belongs to the operator and outlives the catalog sysext.
	paths := []string{
		transferFile,
		featureFile,
		filepath.Join(dropInDir, updexDropInName),
	}
	for _, path := range paths {
		exists, err := managedFileExists(path)
		if err != nil {
			return result, fmt.Errorf("cannot determine whether %s exists: %w", path, err)
		}
		if !exists {
			continue
		}
		if opts.DryRun {
			c.msg("Would remove %s", path)
			result.RemovedFiles = append(result.RemovedFiles, path+" (would remove)")
			continue
		}
		if err := os.Remove(path); err != nil {
			return result, fmt.Errorf("failed to remove %s: %w", path, err)
		}
		result.RemovedFiles = append(result.RemovedFiles, path)
	}

	if !opts.DryRun {
		// Drop the drop-in and component directories only when nothing else
		// lives in them; os.Remove refuses to delete non-empty directories.
		_ = os.Remove(dropInDir)
		_ = os.Remove(dir)
		c.msg("Removed %s/%s", repo.Name, name)
	}

	return result, nil
}
