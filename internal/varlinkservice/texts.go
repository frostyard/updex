package varlinkservice

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/frostyard/std/reporter"
	"github.com/frostyard/updex/v2/sysext"
	"github.com/frostyard/updex/v2/updex"
)

// An error of the SDK can hold paths of this system and source URLs with a
// password. The caller may be any local user, so a reply has only the texts
// of this file. The journal has the error itself without the URLs.

const (
	seeLog = " The system log has the details."

	textTimeLimit        = "One or more components could not be updated, because the update took longer than 5 minutes. You can start it again." + seeLog
	textUnreachable      = "No source of the extensions could be reached." + seeLog
	textComponents       = "One or more components could not be updated." + seeLog
	textBoth             = "One or more components could not be updated, and the activation of the others did not finish." + seeLog
	textRefreshFailed    = "One or more components could not be updated, and the refresh of the extensions failed." + seeLog
	textRefreshUnchecked = "The extensions were not refreshed, because one of them could not be checked. New versions may not be active." + seeLog
	textActivation       = "The extensions were merged, but their activation did not finish. A restart may finish it." + seeLog
	textFailed           = "The update did not finish." + seeLog

	textRefreshSkipped = "refresh skipped: an extension could not be checked"
)

// The texts for a feature that was to be enabled or disabled.
const (
	textNoFeature        = "This system has no feature with this name. Nothing was changed."
	textMasked           = "The feature is masked on this system. Nothing was changed."
	textRefreshBlocked   = "The extensions cannot be removed now, because the running system may not be able to run another extension that would become active too. Nothing was changed. Disable the feature without removing its extensions, and restart."
	textNotSaved         = "The setting of the feature could not be saved. Nothing was changed." + seeLog
	textNotInEffect      = "The setting of the feature was saved, but it is not in effect, or this could not be checked. Another setting of this system may override it. No extension was installed or removed." + seeLog
	textInstallTimeLimit = "The feature is enabled, but its extensions could not be installed within 5 minutes. The next update tries again." + seeLog
	textInstallFailed    = "The feature is enabled, but its extensions could not be installed. The next update tries again." + seeLog
	textEnableRefresh    = "The feature is enabled and its extensions are installed, but the refresh of the extensions failed. A restart activates them." + seeLog
	textEnableActivation = "The feature is enabled and its extensions were merged, but their activation did not finish. A restart may finish it." + seeLog
	textUnmergeFailed    = "The feature is disabled, but its extensions could not be removed. Extensions of this system may not be active until a restart." + seeLog
	textRemoveFailed     = "The feature is disabled, but not all of its files could be removed. The extensions of this system are not active until a restart." + seeLog
	textDisableRefresh   = "The feature is disabled and its extensions are removed, but the refresh failed. Other extensions may not be active until a restart." + seeLog
	textDisableActivate  = "The feature is disabled and its extensions are removed. The other extensions were merged, but their activation did not finish. A restart may finish it." + seeLog

	textUnlinkFailed  = "The feature is disabled, but the link of an extension, or what is in its place, could not be removed. That extension may still be active, also after a restart." + seeLog
	textUnlinkRefresh = "The feature is disabled, but the link of an extension, or what is in its place, could not be removed, and the refresh of the extensions did not finish. Extensions of this system may not be active until a restart." + seeLog

	textRefreshError = "the refresh of the extensions failed"
)

// componentTexts has the text for each updex.UpdateResult.ErrorClass.
var componentTexts = map[string]string{
	"network":     "the source could not be reached or did not answer in time",
	"http_status": "the source answered with an error",
	"signature":   "the signature could not be verified",
	"checksum":    "the file does not match its checksum",
	"disk_space":  "the disk is full",
	"link":        "the extension could not be linked",
	"config":      "the configuration is not valid",
	"":            "not linked: another component of this feature failed",
}

// refreshTooOld is the only refresh_skipped text that has no error in it. A
// reply has its first part; what the next boot can run is not checked here. The
// SDK uses it also for a running image without a version, with
// updex.ErrRefreshUnchecked.
var refreshTooOld = regexp.MustCompile(`^(refresh skipped: [\w.+-]+ needs image >= [\w.+~-]+ \(running image [\w.+~-]+\)); it takes effect at the next boot$`)

// publicResults returns a copy of results with the texts for the caller. err is
// the error of the update.
func publicResults(results []updex.UpdateFeaturesResult, err error) []updex.UpdateFeaturesResult {
	public := make([]updex.UpdateFeaturesResult, len(results))
	copy(public, results)
	for i := range public {
		feature := &public[i]
		feature.RefreshSkipped = publicSkipped(feature.RefreshSkipped, errors.Is(err, updex.ErrRefreshUnchecked))
		feature.Results = slices.Clone(feature.Results)
		for j := range feature.Results {
			component := &feature.Results[j]
			if component.Error == "" {
				continue
			}
			text, ok := componentTexts[component.ErrorClass]
			if !ok {
				text = "the component could not be updated"
			}
			component.Error = text
		}
	}
	return public
}

// publicSkipped returns the text for the caller about a refresh that was left
// out.
func publicSkipped(skipped string, unchecked bool) string {
	if skipped == "" {
		return ""
	}
	if tooOld := refreshTooOld.FindStringSubmatch(skipped); tooOld != nil && !unchecked {
		return tooOld[1]
	}
	return textRefreshSkipped
}

// publicChange returns result with the texts for the caller. Error is only the
// cause of a failed installation; the message of the reply says the rest.
func publicChange(result updex.FeatureActionResult) updex.FeatureActionResult {
	if result.RefreshSkipped != "" {
		skipped := publicSkipped(result.RefreshSkipped, false)
		result.NextActionMessage = strings.ReplaceAll(result.NextActionMessage, result.RefreshSkipped, skipped)
		result.RefreshSkipped = skipped
	}
	if result.RefreshError != "" {
		result.RefreshError = textRefreshError
	}
	result.Error = ""
	if result.ErrorClass != "" {
		text, ok := componentTexts[result.ErrorClass]
		if !ok {
			text = "an extension could not be installed"
		}
		result.Error = text
	}
	return result
}

// urlText is the rest of a line from the first URL on. The text after a URL
// can repeat parts of it ("invalid port ..."), and a URL that does not parse
// has no safe end. net/url and net/http quote one without a scheme after the
// operation.
var urlText = regexp.MustCompile(`([\w+.-]*://|\b(Get|parse) ").*`)

// redact removes the source URLs from an SDK text, because a URL can have a
// password or a token.
func redact(text string) string {
	return urlText.ReplaceAllString(text, "[URL removed]")
}

// logReporter removes the source URLs from the progress of an update.
type logReporter struct{ reporter.Reporter }

// NewReporter returns a reporter that passes the progress of an update on to
// r, for the journal, without the source URLs.
func NewReporter(r reporter.Reporter) reporter.Reporter { return logReporter{r} }

func (r logReporter) Message(format string, args ...any) {
	r.Reporter.Message("%s", redact(fmt.Sprintf(format, args...)))
}

func (r logReporter) MessagePlain(format string, args ...any) {
	r.Reporter.MessagePlain("%s", redact(fmt.Sprintf(format, args...)))
}

func (r logReporter) Warning(format string, args ...any) {
	r.Reporter.Warning("%s", redact(fmt.Sprintf(format, args...)))
}

func componentFailed(results []updex.UpdateFeaturesResult) bool {
	return slices.ContainsFunc(results, func(feature updex.UpdateFeaturesResult) bool {
		return slices.ContainsFunc(feature.Results, func(component updex.UpdateResult) bool { return component.Error != "" })
	})
}

// failure returns the error name and the message for an update that ended with
// err. limit is the error of the update's context. ActivationIncomplete is only
// for an update without a failed component.
func failure(results []updex.UpdateFeaturesResult, err, limit error) (name, message string) {
	incomplete := errors.Is(err, sysext.ErrActivationIncomplete)
	switch {
	case errors.Is(err, updex.ErrSourcesUnreachable):
		return errUpdateFailed, textUnreachable
	case componentFailed(results) && incomplete:
		return errUpdateFailed, textBoth
	case componentFailed(results) && errors.Is(err, updex.ErrRefreshFailed):
		return errUpdateFailed, textRefreshFailed
	case componentFailed(results) && limit != nil && errors.Is(err, context.DeadlineExceeded):
		return errUpdateFailed, textTimeLimit
	case componentFailed(results):
		return errUpdateFailed, textComponents
	case incomplete:
		return errActivationIncomplete, textActivation
	case errors.Is(err, updex.ErrRefreshUnchecked):
		return errUpdateFailed, textRefreshUnchecked
	}
	return errUpdateFailed, textFailed
}

// changeFailure returns the error name and the message for a feature that was
// to be enabled or disabled (done) when that ended with err. limit is the error
// of the context. The message is empty for an error without parameters.
//
// The SDK saves the setting first, so without a DropIn nothing was changed.
func changeFailure(done string, result updex.FeatureActionResult, err, limit error) (name, message string) {
	enabled := done == "enabled"
	incomplete := errors.Is(err, sysext.ErrActivationIncomplete)
	switch {
	case errors.Is(err, updex.ErrBusy):
		return errOperationInProgress, ""
	case errors.Is(err, updex.ErrExtensionsActive):
		return errExtensionsActive, ""
	case errors.Is(err, updex.ErrFeatureNotFound):
		return errFeatureChangeFailed, textNoFeature
	case errors.Is(err, updex.ErrFeatureMasked):
		return errFeatureChangeFailed, textMasked
	case errors.Is(err, updex.ErrRefreshBlocked):
		return errFeatureChangeFailed, textRefreshBlocked
	case result.DropIn == "":
		return errFeatureChangeFailed, textNotSaved
	case errors.Is(err, updex.ErrSettingNotInEffect):
		return errFeatureChangeFailed, textNotInEffect
	case enabled && incomplete:
		return errFeatureActivationIncomplete, textEnableActivation
	case enabled && result.RefreshError != "":
		return errFeatureChangeFailed, textEnableRefresh
	case enabled && limit != nil && errors.Is(err, context.DeadlineExceeded):
		return errFeatureChangeFailed, textInstallTimeLimit
	case enabled:
		return errFeatureChangeFailed, textInstallFailed
	case errors.Is(err, updex.ErrExtensionNotUnlinked) && result.RefreshError != "":
		return errFeatureChangeFailed, textUnlinkRefresh
	case errors.Is(err, updex.ErrExtensionNotUnlinked):
		return errFeatureChangeFailed, textUnlinkFailed
	case incomplete:
		return errFeatureActivationIncomplete, textDisableActivate
	case result.RefreshError != "":
		return errFeatureChangeFailed, textDisableRefresh
	case result.Unmerged:
		return errFeatureChangeFailed, textRemoveFailed
	}
	return errFeatureChangeFailed, textUnmergeFailed
}
