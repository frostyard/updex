package updex

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/frostyard/updex/v2/config"
	"github.com/frostyard/updex/v2/sysext"
)

// featureChange is one enable or disable. Its steps only do the work and note
// here what they did. What the result says about the host comes from report,
// which reads the host after the last step.
type featureChange struct {
	result    *FeatureActionResult
	component string
	enable    bool
	now       bool
	// mustTakeEffect makes a saved setting that is not in effect an error.
	mustTakeEffect bool

	// transfers are all transfers associated with the feature. subject are
	// those that the action installs or removes; the others stay as they are.
	transfers, subject []*config.Transfer
	inactive           []InactiveTransfer

	installs      []transferInstall
	wasActive     bool // what the disable removes was merged before, or may have been
	unmergeFailed bool
	refreshed     bool
	incomplete    bool // the refresh merged, but did not create the accounts
}

// report makes the result of a feature change that ended with err. It is the
// only place that says what the host has now, and it reads that from the host.
// Without a saved setting nothing was changed, so there is nothing to read.
func (c *Client) report(change *featureChange, err error) (*FeatureActionResult, error) {
	result := change.result
	if result.DropIn != "" {
		state, settingErr := c.observe(change)
		if err == nil && change.mustTakeEffect {
			err = settingErr
		}
		result.State = state
		change.reportInstalls()
		result.RebootRequired = change.rebootRequired()
		result.NextActionMessage = change.message()
	}
	if err != nil {
		result.Error = err.Error()
		c.warn("%s", result.Error)
		return result, err
	}
	result.Success = true
	return result, nil
}

// observe reads what the host has now. settingErr is set when the setting is not
// the one that was saved, or cannot be read.
func (c *Client) observe(change *featureChange) (state *FeatureState, settingErr error) {
	state = &FeatureState{Extensions: make([]ExtensionState, 0, len(change.transfers))}
	state.Setting, settingErr = c.effectiveSetting(change)
	for _, t := range change.transfers {
		state.Extensions = append(state.Extensions, c.observeExtension(t))
	}
	return state, settingErr
}

// effectiveSetting reads the definitions after the setting was saved. The error
// wraps ErrSettingNotInEffect when the feature does not have the state that was
// saved, or when that cannot be read. A ClientConfig.Definitions directory is
// read without the system's drop-ins, so nothing can be confirmed then, and
// that is not an error.
func (c *Client) effectiveSetting(change *featureChange) (string, error) {
	if !change.mustTakeEffect || c.config.Definitions != "" {
		return SettingUnknown, nil
	}
	var features []*config.Feature
	var err error
	if change.component != "" {
		features, err = config.LoadComponentFeaturesIn(change.component, c.paths.definitionRoots)
	} else {
		features, _, err = config.LoadAllFeaturesIn("", c.paths.definitionRoots)
	}
	name, dropIn := change.result.Feature, change.result.DropIn
	if err != nil {
		return SettingUnknown, fmt.Errorf("%w: cannot check %s: %w", ErrSettingNotInEffect, dropIn, err)
	}
	setting := SettingDisabled
	if config.IsFeatureEnabled(features, name) {
		setting = SettingEnabled
	}
	if setting != change.wantSetting() {
		return setting, refuse(ErrSettingNotInEffect, "feature '%s' is still %s: another drop-in of the feature overrides %s", name, setting, dropIn)
	}
	return setting, nil
}

func (change *featureChange) wantSetting() string {
	if change.enable {
		return SettingEnabled
	}
	return SettingDisabled
}

// observeExtension reads what the host has of one transfer. What cannot be read
// is named in Unconfirmed and warned about.
func (c *Client) observeExtension(t *config.Transfer) ExtensionState {
	state := ExtensionState{Component: t.Component, Images: []string{}}
	unconfirmed := func(field string, err error) {
		c.warn("could not confirm the %s of %s: %v", field, t.Component, err)
		state.Unconfirmed = append(state.Unconfirmed, field)
	}

	running, err := sysext.MergedVersionIn(t, c.paths.sysextHierarchies)
	if err == nil && running == "" {
		// "Not merged" needs metadata that can be read.
		err = sysext.CheckMergedState(c.paths.sysextHierarchies)
	}
	if err != nil {
		unconfirmed(FieldRunningVersion, err)
	} else {
		state.RunningVersion = running
	}

	link, linked, err := c.observeLink(t)
	if err != nil {
		unconfirmed(FieldLink, err)
	} else {
		state.Link, state.LinkedVersion = link, linked
	}

	images, err := sysext.ImagesAt(t, c.paths.sysextLinkDir)
	if err != nil {
		unconfirmed(FieldImages, err)
	}
	for _, image := range images {
		state.Images = append(state.Images, image.Name)
		if image.Version != "" {
			state.versions = append(state.versions, image.Version)
		}
	}
	return state
}

// observeLink says what is at the place of the transfer's systemd-sysext link,
// and the version that a usable link names.
func (c *Client) observeLink(t *config.Transfer) (link, version string, err error) {
	name := sysext.SysextLinkName(t)
	if name == "" {
		return "", "", errors.New("the transfer has no link name")
	}
	path := filepath.Join(c.paths.sysextLinkDir, name)
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return LinkNone, "", nil
	case err != nil:
		return "", "", err
	case info.Mode()&os.ModeSymlink == 0:
		return LinkOther, "", nil
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return LinkBroken, "", nil
	} else if err != nil {
		return "", "", err
	}
	version, err = sysext.LinkedVersionAt(t, c.paths.sysextLinkDir)
	switch {
	case err != nil:
		return "", "", err
	case version == "":
		return LinkOther, "", nil
	}
	return LinkImage, version, nil
}

// extension returns the state of one component of the feature.
func (s *FeatureState) extension(component string) ExtensionState {
	for _, e := range s.Extensions {
		if e.Component == component {
			return e
		}
	}
	return ExtensionState{Component: component, Unconfirmed: []string{FieldRunningVersion, FieldLink, FieldImages}}
}

func (e ExtensionState) unconfirmed(field string) bool {
	return slices.Contains(e.Unconfirmed, field)
}

// absent reports that nothing of the extension is on the host.
func (e ExtensionState) absent() bool {
	return e.RunningVersion == "" && e.Link == LinkNone && len(e.Images) == 0 && len(e.Unconfirmed) == 0
}

// reportInstalls lists what an enable with Now installed. A step can be undone
// by a later one, so each entry is compared with the host.
func (change *featureChange) reportInstalls() {
	result := change.result
	for _, in := range change.installs {
		version := in.outcome.Version
		if in.held || version == "" {
			continue
		}
		e := result.State.extension(in.transfer.Component)
		onDisk := slices.Contains(e.versions, version)
		linked := e.LinkedVersion == version
		entry := e.Component + "@" + version
		if in.outcome.Downloaded && (onDisk || e.unconfirmed(FieldImages)) {
			result.DownloadedFiles = append(result.DownloadedFiles, entry)
		}
		if in.outcome.Relinked && linked {
			result.LinkedFiles = append(result.LinkedFiles, entry)
		}
		if !onDisk || linked || e.unconfirmed(FieldLink) {
			continue
		}
		why := e.Component + " of feature " + result.Feature + " "
		switch {
		case in.needsImage != "":
			why += in.needsImage
		case in.imageBlocked != "":
			why += "waits: " + in.imageBlocked
		case slices.ContainsFunc(change.installs, func(in transferInstall) bool { return in.err != nil }):
			why += "waits: the installation did not finish"
		default:
			why += "is on disk, but not linked"
		}
		result.NotLinked = append(result.NotLinked, why)
	}
}

// rebootRequired says whether something that the action did, or found on the way
// to what the caller asked for, takes effect only after a reboot.
func (change *featureChange) rebootRequired() bool {
	result := change.result
	switch {
	case result.RefreshError != "", change.unmergeFailed, change.wasActive:
		return true
	case change.refreshed:
		return false
	case result.Unmerged:
		return true
	}
	if len(change.installs) == 0 {
		return false
	}
	// No refresh followed the links.
	finished := !slices.ContainsFunc(change.installs, func(in transferInstall) bool { return in.err != nil })
	return slices.ContainsFunc(change.subject, func(t *config.Transfer) bool {
		e := result.State.extension(t.Component)
		if e.unconfirmed(FieldLink) || e.unconfirmed(FieldRunningVersion) {
			return finished
		}
		return refreshPending(e.RunningVersion, e.LinkedVersion)
	})
}

// message says in words what the host has now, and what to do next. Every claim
// about the host is from result.State.
func (change *featureChange) message() string {
	result := change.result
	parts := []string{change.settingSentence()}
	add := func(format string, args ...any) { parts = append(parts, fmt.Sprintf(format, args...)) }

	if len(result.State.Extensions) == 0 {
		add("No extensions belong to it.")
	} else {
		var found []string
		for _, e := range result.State.Extensions {
			found = append(found, e.Component+": "+e.describe())
		}
		add("On this system now: %s.", strings.Join(found, "; "))
	}
	if change.enable {
		change.enableAdvice(add)
	} else {
		change.disableAdvice(add)
	}
	return strings.Join(parts, " ")
}

func (change *featureChange) settingSentence() string {
	name, dropIn := change.result.Feature, change.result.DropIn
	if !change.mustTakeEffect {
		return fmt.Sprintf("Feature '%s': its setting was not looked at, because its definitions are to be removed.", name)
	}
	switch setting := change.result.State.Setting; setting {
	case change.wantSetting():
		return fmt.Sprintf("Feature '%s' %s.", name, setting)
	case SettingUnknown:
		return fmt.Sprintf("Feature '%s' is saved as %s in %s, but could not confirm that this is in effect.", name, change.wantSetting(), dropIn)
	default:
		return fmt.Sprintf("Feature '%s' is still %s: another drop-in of the feature overrides %s.", name, setting, dropIn)
	}
}

// describe says what the host has of the extension.
func (e ExtensionState) describe() string {
	var merged, link, images string
	switch {
	case e.unconfirmed(FieldRunningVersion):
		merged = "could not confirm whether it is merged"
	case e.RunningVersion == "":
		merged = "not merged"
	case e.RunningVersion == sysext.UnknownVersion:
		merged = "merged (version not known)"
	default:
		merged = "version " + e.RunningVersion + " merged"
	}
	switch {
	case e.unconfirmed(FieldLink):
		link = "could not confirm its link"
	case e.Link == LinkImage:
		link = "version " + e.LinkedVersion + " linked"
	case e.Link == LinkBroken:
		link = "its link names a missing image"
	case e.Link == LinkOther:
		link = "something else is in place of its link"
	default:
		link = "not linked"
	}
	switch {
	case e.unconfirmed(FieldImages):
		images = "could not confirm its images on disk"
	case len(e.Images) == 0:
		images = "no image on disk"
	default:
		images = "on disk: " + strings.Join(e.Images, " ")
	}
	return merged + ", " + link + ", " + images
}

// incompleteAdvice is about a refresh that merged what is linked, but did not
// create the accounts.
const incompleteAdvice = "The refresh ran, but activation did not finish (the sysext accounts may be missing); reboot to finish it."

func (change *featureChange) enableAdvice(add func(string, ...any)) {
	result := change.result
	if len(result.NotLinked) > 0 {
		add("Not linked: %s.", strings.Join(result.NotLinked, ", "))
	}
	var held []string
	for _, in := range change.installs {
		if in.held {
			held = append(held, in.transfer.Component+": "+in.heldMessage())
		}
	}
	if len(held) > 0 {
		add("Not updated: %s.", strings.Join(held, ", "))
	}
	if len(change.inactive) > 0 {
		add("Waiting for another feature, so not downloaded: %s.", inactiveSummary(change.inactive))
	}
	if change.refreshed {
		var unmerged []string
		for _, t := range change.subject {
			e := result.State.extension(t.Component)
			if activationPending(e.RunningVersion, e.LinkedVersion) && !e.unconfirmed(FieldRunningVersion) {
				unmerged = append(unmerged, e.Component)
			}
		}
		if len(unmerged) > 0 {
			add("The refresh ran without an error, but the linked version is not merged: %s.", strings.Join(unmerged, ", "))
		}
	}
	switch {
	case change.incomplete:
		add(incompleteAdvice)
	case result.RefreshError != "":
		add("The systemd-sysext refresh failed. If extensions are linked but not merged, reboot to activate them (a plain 'systemd-sysext refresh' does not create the sysext accounts).")
	case result.RefreshSkipped != "" && result.RebootRequired:
		add("%s. Reboot to activate it.", result.RefreshSkipped)
	case result.RefreshSkipped != "":
		add("%s.", result.RefreshSkipped)
	case result.RebootRequired:
		add("No refresh ran; reboot to merge what is linked.")
	case !change.now && result.State.Setting != SettingDisabled && slices.ContainsFunc(change.subject, func(t *config.Transfer) bool {
		return result.State.extension(t.Component).Link != LinkImage
	}):
		add("Run 'updex features update' to download extensions.")
	}
}

func (change *featureChange) disableAdvice(add func(string, ...any)) {
	result := change.result
	var left, loadable []string
	for _, t := range change.subject {
		e := result.State.extension(t.Component)
		if !e.absent() {
			left = append(left, e.Component)
		}
		if e.Link == LinkImage || e.Link == LinkOther || e.unconfirmed(FieldLink) {
			loadable = append(loadable, e.Component)
		}
	}
	if !change.now {
		if len(left) > 0 && result.State.Setting != SettingEnabled {
			add("Run 'updex features disable %s --now' to remove what is left of %s.", result.Feature, strings.Join(left, ", "))
		}
		return
	}
	if result.Unmerged && len(loadable) > 0 {
		add("The link of %s was not removed, or this could not be confirmed, so systemd-sysext may load the extension again, also after a reboot; remove what is there and disable the feature again.", strings.Join(loadable, ", "))
	}
	switch {
	case change.unmergeFailed:
		add("The unmerge failed, so nothing was removed. Extensions of this system may be unmerged; reboot to merge what is linked.")
	case change.incomplete:
		add(incompleteAdvice)
	case result.RefreshError != "":
		add("The systemd-sysext refresh failed after the unmerge, so extensions of this system may be unmerged; run 'systemd-sysext refresh' (or reboot) to merge what is linked.")
	case result.Unmerged && !change.refreshed:
		add("All extensions of this system were unmerged and no refresh followed; run 'systemd-sysext refresh' (or reboot) to merge what is linked.")
	}
	if change.wasActive {
		add("Reboot required for changes to take effect: an extension of the feature was active before, or may have been.")
	}
	if len(result.Kept) > 0 {
		add("%s", keptSentence(result.Kept))
	}
}

func keptSentence(kept []KeptTransfer) string {
	parts := make([]string, len(kept))
	for i, k := range kept {
		parts[i] = fmt.Sprintf("%s (still active through feature(s) %s)", k.Component, strings.Join(k.ActiveThrough, ", "))
	}
	return fmt.Sprintf("Not removed, because another enabled feature activates them: %s.", strings.Join(parts, ", "))
}
