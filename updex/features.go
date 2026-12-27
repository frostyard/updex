package updex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/frostyard/std/reporter"
	"github.com/frostyard/updex/v2/catalog"
	"github.com/frostyard/updex/v2/config"
	"github.com/frostyard/updex/v2/internal/dirmode"
	"github.com/frostyard/updex/v2/internal/fault"
	"github.com/frostyard/updex/v2/manifest"
	"github.com/frostyard/updex/v2/sysext"
	"github.com/frostyard/updex/v2/version"
)

// Features returns all configured features with their status.
//
// opts is variadic for backward compatibility: only opts[0] is used, if
// provided; additional elements are ignored. Callers with no options may
// omit it entirely.
func (c *Client) Features(ctx context.Context, opts ...FeaturesOptions) ([]FeatureInfo, error) {
	var opt FeaturesOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	c.msg("Loading configurations")

	features, transfers, err := c.loadDomain(opt.Component)
	if err != nil {
		return nil, err
	}

	if len(features) == 0 {
		c.msg("No features configured")
		return []FeatureInfo{}, nil
	}

	var featureInfos []FeatureInfo

	// Resolved once: os-release does not change between features.
	imageName := config.ImageNameFrom(c.paths.osReleasePaths)

	// The next-boot image version is read at most once, and only when a
	// staged unlinked image sets UPDEX_MIN_IMAGE_VERSION.
	nextBoot := &nextBootImage{}

	// Manifests are read only when a rollback record applies to a feature:
	// whether the record still holds needs the newest available version of
	// every component it names, also one outside the feature's transfers.
	manifests := make(map[string]*manifest.Manifest)

	for _, f := range features {
		// Get transfers associated with this feature, and the ones that are
		// active with the feature enabled: the transfers the feature's
		// commands act on (ADR-0017).
		split := splitFeatureTransfers(features, transfers, f.Name, true)
		featureTransfers := config.GetTransfersForFeature(transfers, f.Name)
		active := make(map[*config.Transfer]bool, len(split.active))
		for _, t := range split.active {
			active[t] = true
		}
		var transferNames []string
		var statuses []TransferStatus
		// The records of every feature that shares one of the acted-on
		// transfers apply, not only this feature's own (ADR-0016). A record
		// of another feature holds the whole feature: only the feature that
		// wrote it advances the transfers it names. The feature's own record
		// holds only while a component it names has no newer version. A
		// transfer that is not active is not acted on, so it brings no
		// record in (ADR-0017).
		holds := c.collectRollbackHolds(split.active)
		owner := ""
		var reason *rollbackHoldReason
		var holdErr error
		if owners := holds.ownersOtherThan(f.Name); len(owners) > 0 {
			owner = rollbackOwnerHold{feature: owners[0]}.String()
		} else if rec := holds.records[f.Name]; rec != nil {
			reason, holdErr = c.rollbackHoldReason(ctx, rec, split.active, transfers, manifests)
		}
		for _, t := range featureTransfers {
			transferNames = append(transferNames, t.Component)

			if !active[t] {
				// Not acted on: no rollback hold and no image gate apply.
				status := c.transferStatus(t)
				if status.Error != "" {
					c.warn("%s: %s", t.Component, status.Error)
				}
				statuses = append(statuses, status)
				continue
			}

			// A transfer whose merged state or link cannot be read is
			// reported as a warning, and keeps its other value, so one bad
			// transfer never breaks the listing.
			status := c.featureTransferStatus(t, holds, reason, owner, holdErr)
			if status.Error != "" {
				c.warn("%s: %s", t.Component, status.Error)
			}
			if t.ProtectVersionError != nil {
				c.warn("%s", protectVersionWarning(t))
			}
			if f.Enabled && !f.Masked && status.Error == "" {
				// Why a staged image is not linked (ADR-0016). A failure
				// here is a warning: the listing never breaks.
				gate, err := c.stagedImageGate(ctx, f.Name, t, status, nextBoot)
				if err != nil {
					c.warn("%s: %v", t.Component, err)
				}
				status.NeedsImage = gate.needs
			}
			statuses = append(statuses, status)
		}

		origin, originName := featureOrigin(f.FilePath, imageName, c.paths.definitionRoots, c.config.Definitions != "")

		info := FeatureInfo{
			Name:          f.Name,
			Description:   f.Description,
			Documentation: f.Documentation,
			Enabled:       f.Enabled,
			Masked:        f.Masked,
			Source:        f.FilePath,
			Origin:        origin,
			OriginName:    originName,
			Transfers:     transferNames,

			TransferStatus: statuses,
		}
		featureInfos = append(featureInfos, info)
	}

	c.msg("Found %d feature(s)", len(featureInfos))

	return featureInfos, nil
}

// featureOrigin classifies where a .feature file came from: a
// catalog-generated file names its catalog in the marker header (see
// catalog.GeneratedFileRepo), and everything else is identified by the
// search root it lives under. imageName is passed in rather than resolved
// here so a listing reads os-release once. definitionRoots are the roots
// captured at client construction — never the package-level SearchRoots.
//
// definitionsOverride reports whether the whole domain came from a
// -C/--definitions directory. That directory may itself sit under a
// search root (e.g. -C /etc/my-defs), where path containment alone would
// wrongly claim the file as local:etc or even image — the file was not
// discovered through the search paths at all, so the root it happens to
// live under says nothing about its provenance. The marker still wins,
// because it is a fact recorded in the file rather than an inference
// from its location.
func featureOrigin(path, imageName string, definitionRoots []string, definitionsOverride bool) (origin, originName string) {
	if repo, ok := catalog.GeneratedFileRepo(path); ok {
		return FeatureOriginCatalog, repo
	}
	if definitionsOverride {
		return FeatureOriginUnknown, ""
	}

	// Index order matches the definition roots order: /etc, /run,
	// /usr/local/lib, /usr/lib.
	switch idx, ok := config.SearchRootIndexIn(path, definitionRoots); {
	case !ok:
		return FeatureOriginUnknown, ""
	case idx == 0:
		return FeatureOriginLocal, "etc"
	case idx == 1:
		return FeatureOriginLocal, "run"
	case idx == 2:
		return FeatureOriginLocal, "usr"
	default:
		return FeatureOriginImage, imageName
	}
}

// updexDropInName is the feature drop-in file updex owns. Everything else
// in a <feature>.feature.d directory belongs to the administrator and must
// be left alone (see CatalogRemove).
const updexDropInName = "00-updex.conf"

// lookupFeature returns the feature matching name from an already-loaded
// feature set. It returns an error if the feature is not found or is
// masked. The action parameter (e.g. "enabled", "disabled") is used in the
// masked error message.
func lookupFeature(features []*config.Feature, name, action string) (*config.Feature, error) {
	for _, f := range features {
		if f.Name == name {
			if f.Masked {
				return nil, refuse(ErrFeatureMasked, "feature '%s' is masked and cannot be %s", name, action)
			}
			return f, nil
		}
	}

	return nil, refuse(ErrFeatureNotFound, "feature '%s' not found", name)
}

// The reasons why EnableFeature and DisableFeature refuse to act. Nothing was
// changed then. Callers can test for them with errors.Is; the error text names
// the feature or the extensions.
var (
	// ErrFeatureNotFound reports that the domain has no feature of that name.
	ErrFeatureNotFound = errors.New("feature not found")
	// ErrFeatureMasked reports that the feature is masked.
	ErrFeatureMasked = errors.New("feature is masked")
	// ErrExtensionsActive reports that DisableFeature with Now would remove
	// an extension that is merged, or whose merge state is unknown, and that
	// Force is not set.
	ErrExtensionsActive = errors.New("extensions are active")
	// ErrRefreshBlocked reports that DisableFeature with Now could not run the
	// refresh that has to follow its unmerge: it would activate an extension
	// that the running image cannot run or that could not be checked.
	ErrRefreshBlocked = errors.New("the refresh is not safe")
)

// ErrSettingNotInEffect reports that EnableFeature or DisableFeature saved the
// setting, but that the feature does not have it, because a later drop-in of
// the system overrides it, or that this could not be checked. When that is so
// before the installation or the removal, neither is started. The result's State
// says what the host has.
var ErrSettingNotInEffect = errors.New("the saved setting is not in effect")

// ErrExtensionNotUnlinked reports that DisableFeature with Now could not remove
// the systemd-sysext link of an extension, or what is in its place, so that the
// extension can be merged again. The removal of the images and the refresh still
// ran, or their error is reported too.
var ErrExtensionNotUnlinked = errors.New("an extension could not be unlinked")

// ErrImagesNotRemoved reports that DisableFeature with Now could not remove
// every image. No refresh ran after the unmerge.
var ErrImagesNotRemoved = errors.New("the images of an extension could not be removed")

// refusal is an error with its own text that errors.Is finds as reason.
type refusal struct {
	text   string
	reason error
}

func (e *refusal) Error() string { return e.text }
func (e *refusal) Unwrap() error { return e.reason }

func refuse(reason error, format string, args ...any) error {
	return &refusal{text: fmt.Sprintf(format, args...), reason: reason}
}

// selectFeatures validates the feature names an operation is limited to
// against the loaded domain and returns the set of names the operation may
// act on. Empty names mean no filter: selectFeatures returns nil, nil and the
// caller acts on every enabled feature.
//
// A name that is not a feature of the domain, a masked feature and a feature
// that is not enabled are all errors. Every problem is collected, in argument
// order and once per distinct name, so the operator sees every name that
// would not have been acted on instead of fixing them one run at a time.
func selectFeatures(features []*config.Feature, names []string) (map[string]bool, error) {
	if len(names) == 0 {
		return nil, nil
	}

	byName := make(map[string]*config.Feature, len(features))
	for _, f := range features {
		byName[f.Name] = f
	}

	selected := make(map[string]bool, len(names))
	seen := make(map[string]bool, len(names))
	var errs []error
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true

		f, ok := byName[name]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("feature '%s' not found", name))
		case f.Masked:
			errs = append(errs, fmt.Errorf("feature '%s' is masked", name))
		case !f.Enabled:
			errs = append(errs, fmt.Errorf("feature '%s' is not enabled; run 'updex features enable %s' first", name, name))
		default:
			selected[name] = true
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	return selected, nil
}

// writeFeatureDropIn creates a drop-in configuration file that sets a
// feature's enabled state. The drop-in is written under the same
// systemd-sysupdate component scope the feature file itself was discovered
// under (see config.ComponentOfPath): component-scoped features get
// /etc/sysupdate.<name>.d/..., legacy default and --definitions-loaded
// features keep the legacy /etc/sysupdate.d/... path. In dry-run mode it
// only logs what would happen and returns the path without writing
// anything.
func (c *Client) writeFeatureDropIn(f *config.Feature, enabled bool, dryRun bool) (string, error) {
	component, _ := config.ComponentOfPath(f.FilePath) // "" for the legacy default or a --definitions override
	dropInDir := filepath.Join(config.EtcComponentDirIn(component, c.paths.definitionRoots), f.Name+".feature.d")
	dropInFile := filepath.Join(dropInDir, updexDropInName)

	if dryRun {
		c.msg("Would create drop-in: %s", dropInFile)
		return dropInFile, nil
	}

	// ADR-0005: this is a root write under a managed definition directory,
	// so both the drop-in directory and the drop-in itself are checked with
	// Lstat (never Stat) and refused when anything non-regular is present —
	// a symlink at the directory path, dangling or live, would otherwise be
	// followed by MkdirAll and the write below it would land wherever the
	// link points; a symlink at the file path is managedFileExists' case.
	// A stat failure other than absence is an error too, so nothing
	// unreadable is ever misread as absent. The write itself then goes
	// through a temp file plus rename so it never follows a link planted
	// between check and write.
	switch info, err := os.Lstat(dropInDir); {
	case err == nil && info.IsDir():
		// present and real: nothing to create
	case err == nil:
		return "", fmt.Errorf("drop-in directory %s exists and is not a directory (mode %s); remove it manually", dropInDir, info.Mode().Type())
	case os.IsNotExist(err):
		if err := dirmode.MkdirAll(dropInDir, 0o755); err != nil {
			return "", fmt.Errorf("failed to create drop-in directory: %w", err)
		}
	default:
		return "", fmt.Errorf("failed to check drop-in directory: %w", err)
	}
	if _, err := managedFileExists(dropInFile); err != nil {
		return "", fmt.Errorf("failed to check drop-in file: %w", err)
	}

	content := fmt.Sprintf("[Feature]\nEnabled=%v\n", enabled)
	if err := writeManagedFile(dropInFile, content); err != nil {
		return "", fmt.Errorf("failed to write drop-in file: %w", err)
	}

	c.msg("Created drop-in: %s", dropInFile)
	return dropInFile, nil
}

// EnableFeature enables a feature by creating a drop-in configuration file.
// Except in a dry run it holds the operation lock; when another updex
// operation holds it, EnableFeature changes nothing and returns an error that
// wraps ErrBusy.
func (c *Client) EnableFeature(ctx context.Context, name string, opts EnableFeatureOptions) (*FeatureActionResult, error) {
	release, err := c.lockMutation(opts.DryRun)
	if err != nil {
		result := &FeatureActionResult{Feature: name, Action: "enable", DryRun: opts.DryRun, Error: err.Error()}
		c.warn("%s", result.Error)
		return result, err
	}
	defer release()

	return c.enableFeature(ctx, name, opts)
}

// enableFeature is EnableFeature for a caller that already holds the
// operation lock.
func (c *Client) enableFeature(ctx context.Context, name string, opts EnableFeatureOptions) (*FeatureActionResult, error) {
	c.msg("Enabling %s", name)
	change := &featureChange{
		result:    &FeatureActionResult{Feature: name, Action: "enable", DryRun: opts.DryRun},
		component: opts.Component, enable: true, now: opts.Now, mustTakeEffect: true,
	}
	return c.report(change, c.runEnable(ctx, change, opts))
}

// runEnable does the steps of an enable. It leaves to report what the result
// says about the host.
func (c *Client) runEnable(ctx context.Context, change *featureChange, opts EnableFeatureOptions) error {
	result := change.result
	name := result.Feature

	// --now installs, and every install ends in a link. Refuse a runner
	// that cannot be told where to link before the drop-in is written, so
	// the feature is not left enabled with nothing staged.
	if opts.Now && !opts.DryRun {
		if err := c.requireLinkableRunner(); err != nil {
			return err
		}
	}

	features, transfers, err := c.loadDomain(opts.Component)
	if err != nil {
		return err
	}

	// Verify the feature exists and is not masked
	f, err := lookupFeature(features, name, "enabled")
	if err != nil {
		return err
	}

	// Only the transfers that are active with this feature enabled are
	// downloaded and linked (ADR-0017); the others wait for the feature
	// they miss.
	split := splitFeatureTransfers(features, transfers, name, true)
	change.transfers = config.GetTransfersForFeature(transfers, name)
	change.subject = split.active
	change.inactive = split.inactiveReports()

	// Create drop-in directory and file
	dropInFile, err := c.writeFeatureDropIn(f, true, opts.DryRun)
	if err != nil {
		return err
	}
	if opts.DryRun {
		result.NextActionMessage = fmt.Sprintf("Dry run complete. Would enable feature '%s'", name)
	} else {
		result.DropIn = dropInFile
		if _, err := c.effectiveSetting(change); err != nil {
			return err
		}
	}
	if !opts.Now {
		return nil
	}

	// Handle --now flag: download extensions immediately
	c.msg("Downloading extensions")
	result.Inactive = change.inactive
	for _, in := range result.Inactive {
		c.msg("%s/%s: inactive: %s", name, in.Component, in.Reason())
	}
	if opts.DryRun {
		result.NextActionMessage += " and download extensions"
		defer func() {
			if result.RefreshSkipped != "" {
				result.NextActionMessage += "; " + result.RefreshSkipped
			}
			if len(result.Inactive) > 0 {
				result.NextActionMessage += "; not downloaded, waiting for another feature: " + inactiveSummary(result.Inactive)
			}
		}()
	}
	if split.associated() == 0 {
		c.msg("No transfers associated with this feature")
		return nil
	}
	if len(split.active) == 0 {
		c.msg("No active transfers for this feature; nothing to download")
		return nil
	}

	if opts.DryRun {
		for _, transfer := range split.active {
			c.msg("Processing %s", transfer.Component)
			c.msg("Would download: %s", transfer.Component)
			result.DownloadedFiles = append(result.DownloadedFiles, transfer.Component+" (would download)")
		}
	} else {
		// The feature's transfers are staged first and linked together: when
		// one fails, none is linked, and the images that did arrive stay
		// staged.
		change.installs = c.installTransfers(ctx, name, split.active, installFeatureOptions{Domain: transfers})
		for _, in := range change.installs {
			if in.err != nil && !in.notLinked {
				result.ErrorClass = string(classifyError(in.err))
				return fmt.Errorf("failed to download %s: %w", in.transfer.Component, in.err)
			}
		}
		for _, in := range change.installs {
			switch {
			case in.needsImage != "":
				// Too old for the next-boot image (ADR-0016): nothing of the
				// feature is linked. The image stays staged.
				c.msg("%s: not linked: %s", in.transfer.Component, in.needsImage)
			case in.imageBlocked != "":
				c.msg("%s: not linked: %s", in.transfer.Component, in.imageBlocked)
			case in.held:
				c.msg("%s: %s; nothing was downloaded or linked", in.transfer.Component, in.heldMessage())
			case in.outcome.Downloaded:
				c.msg("Downloaded %s version %s", in.transfer.Component, in.outcome.Version)
			case in.outcome.Relinked:
				c.msg("Linked staged version %s for %s", in.outcome.Version, in.transfer.Component)
			default:
				c.msg("Version %s already installed and current for %s", in.outcome.Version, in.transfer.Component)
			}
		}
	}
	if opts.NoRefresh {
		return nil
	}

	// A refresh activates every pending link on the host, not only
	// this feature's: say which others, before it runs (or would).
	//
	// The refresh also merges into the running image, not into the
	// one that boots next: a link that only the next boot can run
	// must not be activated now, so the refresh is skipped and the
	// links stay.
	pendingLinks := c.pendingActivationLinks(transfers, split.active)
	result.PendingActivations = activationsOf(pendingLinks)
	c.warnPendingActivations(result.PendingActivations, opts.DryRun)
	if blocker := c.refreshGateFor(ctx, split.active, pendingLinks, &runningImage{}); blocker != nil {
		result.RefreshSkipped = blocker.skipped()
		c.warn("%s", result.RefreshSkipped)
		return nil
	}
	if opts.DryRun {
		return nil
	}
	return c.refreshAfter(change)
}

// refreshAfter runs the refresh that ends a feature change. A failure is an
// error: what the change did may not be active. When the refresh merged the
// images and only systemd-sysusers failed, their accounts may be missing. A
// plain refresh cannot fix that, because it runs no systemd-sysusers
// (ADR-0019); a reboot can. Every other failure leaves the merge state unknown.
func (c *Client) refreshAfter(change *featureChange) error {
	c.msg("Refreshing sysext")
	if err := c.runner.Refresh(); err != nil {
		err = fmt.Errorf("sysext refresh failed: %w", err)
		change.incomplete = errors.Is(err, sysext.ErrActivationIncomplete)
		change.result.RefreshError = err.Error()
		return err
	}
	change.refreshed = true
	return nil
}

// DisableFeature disables a feature by creating a drop-in configuration file.
// Except in a dry run it holds the operation lock; when another updex
// operation holds it, DisableFeature changes nothing and returns an error that
// wraps ErrBusy.
func (c *Client) DisableFeature(ctx context.Context, name string, opts DisableFeatureOptions) (*FeatureActionResult, error) {
	release, err := c.lockMutation(opts.DryRun)
	if err != nil {
		result := &FeatureActionResult{Feature: name, Action: "disable", DryRun: opts.DryRun, Error: err.Error()}
		c.warn("%s", result.Error)
		return result, err
	}
	defer release()

	return c.disableFeature(ctx, name, opts, true)
}

// disableFeature is DisableFeature for a caller that already holds the
// operation lock. mustTakeEffect makes a setting that something overrides an
// error; without it the setting is not looked at.
func (c *Client) disableFeature(ctx context.Context, name string, opts DisableFeatureOptions, mustTakeEffect bool) (*FeatureActionResult, error) {
	c.msg("Disabling %s", name)
	change := &featureChange{
		result:    &FeatureActionResult{Feature: name, Action: "disable", DryRun: opts.DryRun},
		component: opts.Component, now: opts.Now, mustTakeEffect: mustTakeEffect,
	}
	return c.report(change, c.runDisable(ctx, change, opts))
}

// runDisable does the steps of a disable. It leaves to report what the result
// says about the host.
func (c *Client) runDisable(ctx context.Context, change *featureChange, opts DisableFeatureOptions) error {
	result := change.result
	name := result.Feature

	features, transfers, err := c.loadDomain(opts.Component)
	if err != nil {
		return err
	}

	// Verify the feature exists and is not masked
	f, err := lookupFeature(features, name, "disabled")
	if err != nil {
		return err
	}

	// Transfers for this feature (needed for merge state check and file
	// removal). A transfer that is still active with this feature disabled,
	// because another enabled feature in its Features= activates it, is kept
	// (ADR-0017): the disable removes only what it makes inactive.
	split := splitFeatureTransfers(features, transfers, name, false)
	featureTransfers := split.inactiveTransfers()
	change.transfers = config.GetTransfersForFeature(transfers, name)
	change.subject = featureTransfers
	if opts.Now {
		result.Kept = split.keptTransfers(features, name)
		for _, k := range result.Kept {
			c.msg("%s/%s: kept: still active through feature(s) %s", name, k.Component, strings.Join(k.ActiveThrough, ", "))
		}
	}

	willRemoveFiles := opts.Now

	// Check merge state BEFORE any destructive operations
	var mergedExtensions []string
	if willRemoveFiles && len(featureTransfers) > 0 {
		for _, t := range featureTransfers {
			activePaths := sysext.ActiveStatePaths{
				DefaultDir:       c.paths.sysextLinkDir,
				RunExtensionsDir: c.paths.runExtensionsDir,
				Hierarchies:      c.paths.sysextHierarchies,
			}
			activeVersion, err := sysext.GetActiveVersionWith(t, activePaths)
			if err != nil {
				c.warn("could not check merge state for %s: %v", t.Component, err)
				// Fail closed: an unknown merge state still requires --force.
				mergedExtensions = append(mergedExtensions, fmt.Sprintf("%s (merge state unknown)", t.Component))
				continue
			}
			if activeVersion != "" {
				mergedExtensions = append(mergedExtensions, fmt.Sprintf("%s (version %s)", t.Component, activeVersion))
				continue
			}
			// The removal below deletes the images of every suite, so an
			// active image of another suite needs --force too.
			otherImage, err := sysext.ActiveOtherSuiteWith(t, activePaths)
			if err != nil {
				c.warn("could not check merge state for %s: %v", t.Component, err)
				mergedExtensions = append(mergedExtensions, fmt.Sprintf("%s (merge state unknown)", t.Component))
				continue
			}
			if otherImage != "" {
				mergedExtensions = append(mergedExtensions, fmt.Sprintf("%s (image %s of another suite)", t.Component, otherImage))
			}
		}

		if len(mergedExtensions) > 0 && !opts.Force {
			var errMsg string
			if len(mergedExtensions) == 1 {
				errMsg = fmt.Sprintf("Extension %s is active. Removing requires --force and a reboot to take effect.", mergedExtensions[0])
			} else {
				errMsg = fmt.Sprintf("Extensions are active: %v. Removing requires --force and a reboot to take effect.", mergedExtensions)
			}
			return refuse(ErrExtensionsActive, "%s", errMsg)
		}

		if len(mergedExtensions) > 0 && opts.Force {
			c.warn("Extensions are currently active. Changes will take effect after reboot.")
		}
	}

	// A refresh merges into the running image, not into the one that boots
	// next. The unmerge below makes a refresh mandatory: skipping it would
	// leave every sysext on the host unmerged. So when a pending link elsewhere
	// on the host needs a newer image than the running one, the refresh cannot
	// run safely, and this refusal comes before anything changes: no
	// drop-in, no unmerge, no file removal, no refresh. The operator runs the
	// command without --now instead, which leaves every link for the next
	// boot.
	//
	// A feature with no transfers has nothing to unmerge and nothing to
	// refresh, so the preflight does not run for it: there is no reason to
	// read the host's other links.
	var pendingLinks []pendingActivationLink
	if willRemoveFiles && len(featureTransfers) > 0 && !opts.NoRefresh {
		pendingLinks = c.pendingActivationLinks(transfers, featureTransfers)
		if blocker := c.refreshGate(ctx, activationLinks(pendingLinks), &runningImage{}); blocker != nil {
			errMsg := fmt.Sprintf("cannot disable %[1]s with --now: %[2]s; run 'updex features disable %[1]s' without --now and reboot. Nothing was changed.", name, blocker.reason())
			result.NextActionMessage = fmt.Sprintf("Run 'updex features disable %s' without --now and reboot: the refresh after an unmerge would activate a sysext the running image cannot run.", name)
			return refuse(ErrRefreshBlocked, "%s", errMsg)
		}
	}

	// Create drop-in directory and file
	dropInFile, err := c.writeFeatureDropIn(f, false, opts.DryRun)
	if err != nil {
		return err
	}
	if opts.DryRun {
		c.planDisable(change, willRemoveFiles, pendingLinks)
		return nil
	}
	result.DropIn = dropInFile
	if change.mustTakeEffect {
		if _, err := c.effectiveSetting(change); err != nil {
			return err
		}
	}
	if !willRemoveFiles || len(featureTransfers) == 0 {
		return nil
	}

	// The other pending links were read above, before the unmerge: it clears
	// the merged state, after which every link would look pending.
	pending := activationsOf(pendingLinks)

	c.msg("Unmerging extensions")
	if err := c.runner.Unmerge(); err != nil {
		// Some extensions may be unmerged now. All of them are still linked,
		// so a reboot merges them again.
		change.unmergeFailed = true
		return fmt.Errorf("failed to unmerge: %w", err)
	}
	result.Unmerged = true
	change.wasActive = len(mergedExtensions) > 0

	// A link that cannot be removed does not stop the removal and the refresh,
	// because the unmerge has detached every extension of the host. The action
	// fails at the end.
	c.msg("Removing files")
	var unlinkErr error
	for _, t := range featureTransfers {
		// Remove the symlink from /var/lib/extensions
		if err := sysext.UnlinkFromSysextAt(t, c.paths.sysextLinkDir); err != nil {
			unlinkErr = joinErrors(unlinkErr, fmt.Errorf("%w: failed to unlink %s: %w", ErrExtensionNotUnlinked, t.Component, err))
		}
		// Remove all versions
		removed, err := sysext.RemoveAllVersionsAt(t, c.paths.sysextLinkDir)
		result.RemovedFiles = append(result.RemovedFiles, removed...)
		if err != nil {
			return joinErrors(fmt.Errorf("%w: failed to remove files for %s: %w", ErrImagesNotRemoved, t.Component, err), unlinkErr)
		}
	}
	c.msg("Removed %d file(s)", len(result.RemovedFiles))

	if !opts.NoRefresh {
		result.PendingActivations = pending
		c.warnPendingActivations(pending, false)
		if err := c.refreshAfter(change); err != nil {
			return joinErrors(err, unlinkErr)
		}
	}
	return unlinkErr
}

// joinErrors is errors.Join on one line.
func joinErrors(first, second error) error {
	if first == nil || second == nil {
		return errors.Join(first, second)
	}
	return fmt.Errorf("%w; %w", first, second)
}

// planDisable fills the result of a dry run: what a disable would do.
func (c *Client) planDisable(change *featureChange, remove bool, pendingLinks []pendingActivationLink) {
	result := change.result
	result.NextActionMessage = fmt.Sprintf("Dry run complete. Would disable feature '%s'", result.Feature)
	if remove && len(change.subject) > 0 {
		c.msg("Would unmerge extensions")
		result.PendingActivations = activationsOf(pendingLinks)
		c.warnPendingActivations(result.PendingActivations, true)
		for _, t := range change.subject {
			c.msg("Would remove files for: %s", t.Component)
			result.RemovedFiles = append(result.RemovedFiles, t.Component+" (would remove)")
		}
		result.NextActionMessage += " and remove extension files"
	}
	if len(result.Kept) > 0 {
		result.NextActionMessage += ". " + keptSentence(result.Kept)
	}
}

// ErrRefreshFailed reports that the systemd-sysext refresh at the end of
// UpdateFeatures failed: what the run linked may not be active. A failed
// component does not hide it. Callers can test for it with errors.Is.
var ErrRefreshFailed = errors.New("sysext refresh failed")

// ErrRefreshUnchecked reports that UpdateFeatures skipped the refresh because it
// could not check a sysext that the refresh may activate. It is returned only
// with UpdateFeaturesOptions.FailUncheckedRefresh. Callers can test for it with
// errors.Is.
var ErrRefreshUnchecked = errors.New("sysext refresh skipped")

// UpdateFeatures downloads and installs new versions for all enabled features.
//
// A feature's transfers link together: UpdateFeatures downloads every
// transfer of a feature first and links them all only when every download
// succeeded. When one fails, the feature keeps all its old links and the
// images already downloaded stay on disk for the next run; the failing
// transfer reports its error and the others report that they were not
// linked. Other features continue. After the links succeeded, the vacuum
// keeps the linked version, the merged version, ProtectVersion= and the
// newest InstancesMax versions of each transfer.
//
// opts.Features limits the run to the named features. Every name is checked
// after the lock is taken and the domain is loaded, and before anything is
// downloaded, linked, vacuumed or refreshed: a name that is not a feature of
// the loaded domain, a masked feature and a feature that is not enabled are
// errors, all of them reported together, and the run changes nothing.
// Results come back in domain order. With no names, the run updates every
// enabled, unmasked feature.
//
// Except in a dry run, UpdateFeatures holds the operation lock; when another
// updex operation holds it, UpdateFeatures changes nothing and returns an
// error that wraps ErrBusy.
//
// Except in a dry run, UpdateFeatures writes the last-run record
// (RuntimePaths.LastRunPath, ADR-0020) when it ends: the outcome, the error
// class and the version of every feature, never the error text. A busy run
// records its features as skipped_busy unless the lock holder already wrote
// a newer record. A run whose feature names selectFeatures refuses writes
// nothing. A failure to write the record is a warning: the results and the
// returned error stay the same.
func (c *Client) UpdateFeatures(ctx context.Context, opts UpdateFeaturesOptions) ([]UpdateFeaturesResult, error) {
	if opts.SuiteSwitchOnly {
		if err := checkSuiteSwitchOptions(opts); err != nil {
			return nil, err
		}
		// The fast path of every boot: an unlocked, read-only scan. When no
		// link points to another suite, the run takes no lock, downloads,
		// links and refreshes nothing, and writes no last-run record, so the
		// timer's record stays (ADR-0021). The run that follows scans again
		// under the lock before it changes anything, and it records a domain
		// that cannot be loaded as a failed run (ADR-0020).
		quiet := *c
		quiet.reporter = reporter.NoopReporter{}
		if features, transfers, err := quiet.loadDomain(opts.Component); err == nil {
			names := quiet.suiteSwitchSelection(features, transfers)
			if len(names) == 0 {
				return make([]UpdateFeaturesResult, 0), nil
			}
			// A busy run records these features as skipped_busy.
			opts.Features = names
		}
		if c.afterSuiteSwitchScan != nil {
			c.afterSuiteSwitchScan()
		}
	}
	if opts.DryRun {
		return c.updateFeatures(ctx, opts, nil)
	}
	run := newLastRun(time.Now(), opts)
	results, err := c.updateFeatures(ctx, opts, run)
	// A run that held the operation lock wrote its record before it released
	// the lock; this writes the record of a run that did not get the lock
	// (busy, or a lock error).
	c.writeLastRun(run, time.Now(), err)
	return results, err
}

// checkSuiteSwitchOptions refuses the options a suite-switch run cannot
// take: it selects its own features, and it exists to refresh. A refused
// run writes no last-run record.
func checkSuiteSwitchOptions(opts UpdateFeaturesOptions) error {
	if len(opts.Features) > 0 {
		return fault.Mark(fault.Config, errors.New("a suite-switch run takes no feature names"))
	}
	if opts.NoRefresh {
		return fault.Mark(fault.Config, errors.New("a suite-switch run must refresh: it cannot be combined with NoRefresh"))
	}
	return nil
}

// suiteSwitchSelection returns, in domain order, the enabled and unmasked
// features of the loaded domain that have an active transfer whose sysext
// link points to an image of another suite (sysext.LinkedOtherSuiteAt). It
// reads the links only. A link that cannot be inspected is a warning, and
// that transfer does not count.
func (c *Client) suiteSwitchSelection(features []*config.Feature, transfers []*config.Transfer) []string {
	var names []string
	for _, f := range features {
		if !f.Enabled || f.Masked {
			continue
		}
		split := splitFeatureTransfers(features, transfers, f.Name, true)
		for _, t := range split.active {
			image, suite, err := sysext.LinkedOtherSuiteAt(t, c.paths.sysextLinkDir)
			if err != nil {
				c.warn("%s/%s: %v", f.Name, t.Component, err)
				continue
			}
			if image == "" {
				continue
			}
			c.msg("%s/%s: the sysext link points to %s, an image of suite %s", f.Name, t.Component, image, suite)
			names = append(names, f.Name)
			break
		}
	}
	return names
}

// suiteSwitchWaiting returns why a suite-switch run must not refresh, or ""
// when it may. The refresh changes every pending state of the host, and a
// suite-switch run must change only its own, so it fails closed:
//
//   - hostErr: the host's definitions could not be listed, so what else the
//     refresh changes is unknown;
//   - a transfer whose state cannot be read;
//   - a pending deactivation (merged, no usable link): the refresh unmerges
//     it unless another systemd-sysext directory provides the image, which
//     updex cannot prove;
//   - a pending activation (a link whose merged version is not known to
//     equal it), for example a newer image that the timer linked with
//     --no-refresh earlier on this boot (ADR-0016).
//
// Every such change waits for the next boot, and so does the run's own.
func suiteSwitchWaiting(pending []pendingActivationLink, hostErr error) string {
	const next = "; the suite switch takes effect at the next boot"
	if hostErr != nil {
		return "refresh skipped: the host's sysext definitions cannot be read, so what a refresh changes is unknown" + next
	}
	for _, p := range pending {
		switch {
		case p.stateErr != nil:
			return fmt.Sprintf("refresh skipped: cannot read the state of %s%s", p.Component, next)
		case p.Deactivate:
			return fmt.Sprintf("refresh skipped: %s is merged but not linked%s", p.Component, next)
		default:
			return fmt.Sprintf("refresh skipped: %s has an update that waits for the next boot%s", p.Component, next)
		}
	}
	return ""
}

// updateFeatures is UpdateFeatures. It fills run, the last-run record, when
// run is not nil (not a dry run), and writes it while it still holds the
// operation lock.
func (c *Client) updateFeatures(ctx context.Context, opts UpdateFeaturesOptions, run *lastRun) (_ []UpdateFeaturesResult, err error) {
	// Record what this run's HTTP requests saw, so a run that every source
	// could not reach is told apart from a run that failed (ADR-0018).
	ctx, tracker := withSourceTracker(ctx)

	release, err := c.lockMutation(opts.DryRun)
	if err != nil {
		if run != nil {
			if errors.Is(err, ErrBusy) {
				run.busy = true
				c.busyFeatures(run, opts)
			} else {
				run.runClass = fault.Other
			}
		}
		return nil, err
	}
	defer release()
	// Deferred after release, so it runs first: the record is written while
	// this run still holds the operation lock (ADR-0020). It reads the final
	// error of the run.
	defer func() {
		if run != nil {
			c.writeLastRun(run, time.Now(), err)
		}
	}()

	features, transfers, err := c.loadDomain(opts.Component)
	if err != nil {
		if run != nil {
			run.runClass = fault.Config
		}
		return nil, err
	}

	if opts.SuiteSwitchOnly {
		// The scan before the lock is only a fast path: another updex
		// operation can have moved the links since. Select again under the
		// lock, before anything is downloaded (ADR-0021).
		opts.Features = c.suiteSwitchSelection(features, transfers)
		if len(opts.Features) == 0 {
			if run != nil {
				// Nothing ran, so there is nothing to record.
				run.skip = true
			}
			return make([]UpdateFeaturesResult, 0), nil
		}
	}

	// Resolve the feature filter before anything is downloaded, linked,
	// vacuumed or refreshed: a name that cannot be updated fails the whole
	// run with nothing changed. selected is nil when no names were given.
	selected, err := selectFeatures(features, opts.Features)
	if err != nil {
		if run != nil {
			// Nothing ran, so there is nothing to record.
			run.skip = true
		}
		return nil, err
	}
	run.setDomain(features)
	var imageName string
	if run != nil {
		imageName = config.ImageNameFrom(c.paths.osReleasePaths)
	}

	// Initialize as a non-nil slice so empty results serialize as JSON `[]`
	// rather than `null`. Consumers (pilothouse, snosi scripts) that parse
	// the CLI's `--json` output depend on an array being present.
	allResults := make([]UpdateFeaturesResult, 0)
	var hasErrors bool
	var ownTransfers []*config.Transfer // transfers of the enabled features this run updates
	// transferErrs carries each failed transfer's error into the returned
	// error, so a caller that only logs the error still sees why (a link
	// restore failure in particular, see linkStaged). hardErrs holds the same
	// errors without the collateral errNotLinked of a feature whose other
	// transfer failed: only those decide whether every failure is an
	// unreachable source (ADR-0018).
	var transferErrs []error
	var hardErrs []error

	// Cache manifests by source URL to avoid redundant HTTP requests
	// when multiple transfers share the same source. getAvailableVersions
	// refetches (with verification) when a Verify=true transfer meets an
	// unverified entry; the verified manifest then replaces it here.
	manifestCache := make(map[string]*manifest.Manifest)

	// The next-boot image version is read at most once per run, and only when
	// a staged image sets UPDEX_MIN_IMAGE_VERSION.
	nextBoot := &nextBootImage{}

	for _, f := range features {
		if !f.Enabled || f.Masked {
			continue
		}
		if selected != nil && !selected[f.Name] {
			continue
		}

		// Only the active transfers are acted on (ADR-0017). The ones that
		// are not wait for a feature they miss: nothing is downloaded,
		// linked or vacuumed for them.
		split := splitFeatureTransfers(features, transfers, f.Name, true)
		if split.associated() == 0 {
			continue
		}
		featureTransfers := split.active

		ownTransfers = append(ownTransfers, featureTransfers...)

		featureResult := UpdateFeaturesResult{
			Feature: f.Name,
			// Non-nil so a feature with no per-transfer result serializes
			// its `results` as `[]` rather than `null`.
			Results:  make([]UpdateResult, 0),
			Inactive: split.inactiveReports(),
		}
		for _, in := range featureResult.Inactive {
			c.msg("%s/%s: inactive: %s", f.Name, in.Component, in.Reason())
		}

		var installs []transferInstall
		if len(featureTransfers) > 0 {
			installs = c.installTransfers(ctx, f.Name, featureTransfers, installFeatureOptions{
				DryRun:    opts.DryRun,
				NoVacuum:  opts.NoVacuum,
				Manifests: manifestCache,
				NextBoot:  nextBoot,
				Domain:    transfers,
			})
		}

		for _, in := range installs {
			transfer := in.transfer
			result := UpdateResult{
				Component:            transfer.Component,
				DryRun:               opts.DryRun,
				NeedsImage:           in.needsImage,
				NextBootImageVersion: in.nextBootImage,
			}

			if in.err != nil {
				result.Error = in.err.Error()
				if !in.notLinked {
					result.ErrorClass = string(classifyError(in.err))
				}
				// When the image is staged (or was already), report what is on
				// disk. The outcome is empty when the stage step failed.
				result.Version = in.outcome.Version
				result.Downloaded = in.outcome.Downloaded
				c.warn("%s", result.Error)
				featureResult.Results = append(featureResult.Results, result)
				hasErrors = true
				transferErr := fmt.Errorf("%s/%s: %w", f.Name, transfer.Component, in.err)
				transferErrs = append(transferErrs, transferErr)
				if !in.notLinked {
					hardErrs = append(hardErrs, transferErr)
				}
				continue
			}

			if in.needsImage != "" || in.imageBlocked != "" {
				// The staged image needs a newer base image than the one that
				// boots next (ADR-0016), or another transfer of the feature
				// does. Nothing of the feature was linked: the old links stay
				// and the images stay staged. This is not an error.
				result.Version = in.outcome.Version
				result.Downloaded = in.outcome.Downloaded
				if in.needsImage != "" {
					result.NextActionMessage = "not linked: " + in.needsImage
					if in.nextBootImage != "" {
						result.NextActionMessage += " (next-boot image " + in.nextBootImage + ")"
					} else {
						result.NextActionMessage += " (next-boot image version unknown)"
					}
				} else {
					result.NotLinked = true
					result.NextActionMessage = "not linked: " + in.imageBlocked
				}
				if opts.DryRun {
					result.NextActionMessage = "would not link: " + strings.TrimPrefix(result.NextActionMessage, "not linked: ")
				}
				c.msg("%s/%s: %s", f.Name, transfer.Component, result.NextActionMessage)
				featureResult.Results = append(featureResult.Results, result)
				continue
			}

			if in.held {
				// A rollback record holds the feature at an older version:
				// some component it names has no newer version published.
				// The old links stay; this is not an error.
				result.Held = true
				result.RejectedVersion = in.heldVersion
				result.Version = in.outcome.Version
				result.Installed = in.outcome.Version != ""
				result.NextActionMessage = in.heldMessage()
				c.msg("%s/%s: %s", f.Name, transfer.Component, result.NextActionMessage)
				featureResult.Results = append(featureResult.Results, result)
				continue
			}

			outcome := in.outcome
			v := outcome.Version
			result.Version = v
			if outcome.Downloaded {
				result.Downloaded = true
				result.Linked = !opts.DryRun
				if opts.DryRun {
					result.NextActionMessage = "Would download and install version " + v
					if !opts.NoVacuum {
						// The link moves to this version, so the plan does not
						// protect the old target unless it needs the fallback.
						paths := c.vacuumPaths(transfer, in.rejected)
						paths.LinkDir = ""
						plan, err := sysext.PlanVacuumWithReport(transfer, v, paths)
						if err != nil {
							c.warn("failed to plan vacuum for %s: %v", transfer.Component, err)
						}
						removed := plan.Removed
						result.RemovedVersions = removed
						if len(removed) > 0 {
							result.NextActionMessage += fmt.Sprintf("; would remove old versions: %v", removed)
						}
						result.RemovedOtherSuiteImages = plan.OtherSuiteRemoved
						if len(plan.OtherSuiteRemoved) > 0 {
							result.NextActionMessage += fmt.Sprintf("; would remove other-suite images: %v", plan.OtherSuiteRemoved)
						}
					}
					c.msg("Would install version %s", v)
				} else {
					result.Installed = true
					c.msg("Installed version %s", v)
				}
			} else {
				result.Installed = true
				if outcome.Relinked && !opts.DryRun {
					// The image was already staged but the systemd-sysext link
					// pointed elsewhere (another updater such as
					// systemd-sysupdate advanced its own staging symlink without
					// touching ours, or an earlier run downloaded it but did not
					// link). The link now points at this version, so the host
					// needs a refresh or reboot to run it.
					result.Linked = true
					c.msg("Linked staged version %s for %s", v, result.Component)
				} else {
					c.msg("Version %s already installed and current", v)
				}
			}

			featureResult.Results = append(featureResult.Results, result)
		}

		allResults = append(allResults, featureResult)
		if run != nil {
			origin, _ := featureOrigin(f.FilePath, imageName, c.paths.definitionRoots, c.config.Definitions != "")
			run.addFeature(f.Name, origin, installs)
		}
	}

	// The refresh activates every pending link on the host. This run's own
	// transfers are the enabled features' (the operator asked to update them,
	// and the refresh is what applies them); list the others, such as a
	// disabled feature whose link still names a newer image.
	//
	// The refresh also merges into the running image, not into the one that
	// boots next: a link that only the next boot can run must not be
	// activated now, so the refresh is skipped and the links stay.
	refreshSkipped := ""
	var uncheckedErr error
	if !opts.NoRefresh {
		pendingLinks, hostErr := c.pendingActivationLinksHost(transfers, ownTransfers)
		pending := activationsOf(pendingLinks)
		if opts.SuiteSwitchOnly {
			// A suite-switch run changes only its own links: another
			// pending activation or deactivation, or a host whose pending
			// state is unknown, waits for the next boot, and so does this
			// run's (ADR-0016, ADR-0021).
			refreshSkipped = suiteSwitchWaiting(pendingLinks, hostErr)
		}
		if refreshSkipped == "" {
			c.warnPendingActivations(pending, opts.DryRun)
			if blocker := c.refreshGateFor(ctx, ownTransfers, pendingLinks, &runningImage{}); blocker != nil {
				refreshSkipped = blocker.skipped()
				if opts.FailUncheckedRefresh && blocker.unchecked() {
					uncheckedErr = fmt.Errorf("%w: %s", ErrRefreshUnchecked, blocker.reason())
				}
			}
		}
		if refreshSkipped != "" {
			c.warn("%s", refreshSkipped)
		}
		for i := range allResults {
			allResults[i].PendingActivations = pending
			allResults[i].RefreshSkipped = refreshSkipped
		}
	}

	var refreshErr error
	refreshState := refreshNotRequested
	switch {
	case refreshSkipped != "":
		refreshState = refreshSkippedGate
		c.msg("Skipping sysext refresh: %s", refreshSkipped)
	case opts.DryRun:
		c.msg("Dry run: skipping sysext refresh")
	case !opts.NoRefresh:
		refreshState = refreshDone
		if err := c.runner.Refresh(); err != nil {
			// Installs and links are on disk but not activated. Results stay
			// populated (Installed=true is accurate); the error tells the
			// caller activation did not happen and the CLI exits non-zero.
			refreshErr = fmt.Errorf("%w: %w", ErrRefreshFailed, err)
			refreshState = refreshFailed
			c.warn("%s", refreshErr)
		}
	default:
		c.msg("Skipping sysext refresh (--no-refresh)")
	}
	if refreshState != refreshDone {
		for _, feature := range allResults {
			for i := range feature.Results {
				if feature.Results[i].Linked {
					feature.Results[i].NextActionMessage = "Reboot required to activate changes"
				}
			}
		}
	}
	if run != nil {
		run.refresh = refreshState
	}

	if hasErrors {
		head := fmt.Errorf("one or more components failed to update")
		if everySourceUnreachable(ctx, tracker, hardErrs, refreshErr) {
			// No source could be reached: the timer skips this run instead of
			// failing the unit (ADR-0018). The transfer errors stay in the
			// chain, and the results are unchanged.
			head = fmt.Errorf("one or more components failed to update: %w", ErrSourcesUnreachable)
		}
		errs := []error{head}
		errs = append(errs, transferErrs...)
		errs = append(errs, refreshErr, uncheckedErr)
		return allResults, errors.Join(errs...)
	}
	if uncheckedErr != nil {
		return allResults, uncheckedErr
	}
	return allResults, refreshErr
}

// CheckFeatures checks if newer versions are available for all enabled
// features.
//
// opts.Features limits the check to the named features. Every name is checked
// after the domain is loaded and before any version is read: a name that is
// not a feature of the loaded domain, a masked feature and a feature that is
// not enabled are errors, all of them reported together, and nothing is
// checked. Results come back in domain order. With no names, every enabled,
// unmasked feature is checked.
func (c *Client) CheckFeatures(ctx context.Context, opts CheckFeaturesOptions) ([]CheckFeaturesResult, error) {
	features, transfers, err := c.loadDomain(opts.Component)
	if err != nil {
		return nil, err
	}

	// Resolve the feature filter before any version is read: a name that
	// cannot be checked fails the whole run with nothing read. selected is
	// nil when no names were given.
	selected, err := selectFeatures(features, opts.Features)
	if err != nil {
		return nil, err
	}

	// Initialize as a non-nil slice so empty results serialize as JSON `[]`
	// rather than `null` (see UpdateFeatures for the same rationale).
	allResults := make([]CheckFeaturesResult, 0)

	// Cache manifests by source URL to avoid redundant HTTP requests
	// when multiple transfers share the same source. getAvailableVersions
	// refetches (with verification) when a Verify=true transfer meets an
	// unverified entry; the verified manifest then replaces it here.
	manifestCache := make(map[string]*manifest.Manifest)
	var hasErrors bool

	// The next-boot image version is read at most once, and only when a
	// staged unlinked image sets UPDEX_MIN_IMAGE_VERSION.
	nextBoot := &nextBootImage{}

	for _, f := range features {
		if !f.Enabled || f.Masked {
			continue
		}
		if selected != nil && !selected[f.Name] {
			continue
		}

		// Only the active transfers are checked (ADR-0017).
		split := splitFeatureTransfers(features, transfers, f.Name, true)
		if split.associated() == 0 {
			continue
		}
		featureTransfers := split.active

		featureResult := CheckFeaturesResult{
			Feature: f.Name,
			// Non-nil so a feature with no per-transfer result serializes
			// its `results` as `[]` rather than `null`.
			Results:  make([]CheckResult, 0),
			Inactive: split.inactiveReports(),
		}
		for _, in := range featureResult.Inactive {
			c.msg("%s/%s: inactive: %s", f.Name, in.Component, in.Reason())
		}

		// Every rollback record that applies to these transfers counts, not
		// only this feature's own (ADR-0016). A record of another feature
		// holds the whole feature, because only the feature that wrote it
		// advances the transfers it names; the feature's own record still
		// holds when any component it names, inside this feature or not, has
		// no newer version. The decision is the same one installTransfers
		// makes.
		holds := c.collectRollbackHolds(featureTransfers)
		owner := ""
		var reason *rollbackHoldReason
		var holdErr error
		if owners := holds.ownersOtherThan(f.Name); len(owners) > 0 {
			owner = rollbackOwnerHold{feature: owners[0]}.String()
		} else if rec := holds.records[f.Name]; rec != nil {
			reason, holdErr = c.rollbackHoldReason(ctx, rec, featureTransfers, transfers, manifestCache)
		}
		for _, transfer := range featureTransfers {
			c.msg("Checking %s/%s", f.Name, transfer.Component)

			// What the host runs and what its next boot merges. A failure to
			// read either is reported after the manifest check below, in this
			// component's Error, with the values that could be read.
			status := c.featureTransferStatus(transfer, holds, reason, owner, holdErr)

			available, m, _, err := c.getAvailableVersions(ctx, transfer, manifestCache[transfer.Source.Path])
			if m != nil {
				manifestCache[transfer.Source.Path] = m
			}
			if err != nil {
				// A component that cannot be checked is reported as such
				// rather than dropped: consumers must be able to tell
				// "could not check" from "no update" (mirrors UpdateFeatures).
				err = fmt.Errorf("failed to get available versions: %w", err)
				c.warn("%s", err)
				featureResult.Results = append(featureResult.Results, checkResultFor(transfer, status, "", err))
				hasErrors = true
				continue
			}

			if len(available) == 0 {
				continue
			}

			version.Sort(available)
			newest := available[0]

			installed, current, err := sysext.GetInstalledVersionsAt(transfer, c.paths.sysextLinkDir)
			if err != nil {
				// Without the installed set the comparison would report a
				// spurious "update available"; report the failure instead.
				err = fmt.Errorf("failed to get installed versions: %w", err)
				c.warn("%s", err)
				featureResult.Results = append(featureResult.Results, checkResultFor(transfer, status, newest, err))
				hasErrors = true
				continue
			}

			if status.Error != "" {
				err = errors.New(status.Error)
				c.warn("%s", err)
				featureResult.Results = append(featureResult.Results, checkResultFor(transfer, status, newest, err))
				hasErrors = true
				continue
			}

			// The systemd-sysext link is what the host actually merges, so it
			// decides the current version when it resolves. Staging alone can
			// be ahead: another updater (systemd-sysupdate) can advance its own
			// CurrentSymlink, and the newest staged file, without touching the
			// link updex made. With no usable link, the staging-based current
			// version stands as before.
			linked := status.LinkedVersion
			if linked != "" {
				current = linked
			}

			result := checkResultFor(transfer, status, newest, nil)
			result.CurrentVersion = current

			if rej := status.RollbackRejected; rej != "" && version.Compare(newest, rej) <= 0 {
				// A rollback holds this transfer: update links nothing at or
				// below the rejected version, so there is no update to take.
				c.msg("Held by rollback: rejected %s (newest available %s)", rej, newest)
			} else if status.RollbackHeldBy != "" {
				// The record still holds another component of the record, and
				// the feature's transfers link together, so update takes no
				// new version for this one either.
				c.msg("Held by rollback of %s (newest available %s)", status.RollbackHeldBy, newest)
			} else if len(installed) == 0 {
				result.UpdateAvailable = true
				c.msg("New version available: %s", newest)
			} else if version.Compare(newest, current) > 0 {
				result.UpdateAvailable = true
				c.msg("Update available: %s → %s", current, newest)
			} else {
				c.msg("Up to date: %s", current)
			}

			// A staged image that `features update` would not link because it
			// needs a newer base image (ADR-0016). Read-only; a failure to
			// judge the image is the component's error, as in update.
			gate, gateErr := c.stagedImageGate(ctx, f.Name, transfer, status, nextBoot)
			result.NextBootImageVersion = gate.nextBoot
			if gateErr != nil {
				c.warn("%s", gateErr)
				result.Error = gateErr.Error()
				hasErrors = true
			} else if gate.needs != "" {
				result.NeedsImage = gate.needs
				c.msg("%s: staged image %s", transfer.Component, gate.needs)
			}

			featureResult.Results = append(featureResult.Results, result)
		}

		allResults = append(allResults, featureResult)
	}

	if hasErrors {
		return allResults, fmt.Errorf("one or more components failed to check")
	}
	return allResults, nil
}

// checkResultFor builds a CheckResult carrying the transfer's status values,
// the newest version when known, and err as the component's error.
func checkResultFor(t *config.Transfer, status TransferStatus, newest string, err error) CheckResult {
	r := CheckResult{
		Component:      t.Component,
		NewestVersion:  newest,
		RunningVersion: status.RunningVersion,
		LinkedVersion:  status.LinkedVersion,
		PendingReboot:  status.PendingReboot,

		RollbackRejected: status.RollbackRejected,
		RollbackHeldBy:   status.RollbackHeldBy,
	}
	if err != nil {
		r.Error = err.Error()
	}
	return r
}
