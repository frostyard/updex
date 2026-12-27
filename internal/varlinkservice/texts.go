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
	textActivation       = "The activation of the extensions did not finish. A restart may finish it." + seeLog
	textFailed           = "The update did not finish." + seeLog

	textRefreshSkipped = "refresh skipped: an extension could not be checked"
)

// The texts for a feature that was to be enabled or disabled. The first ones are
// for a call that ended before its first step.
const (
	textNoFeature      = "This system has no feature with this name. Nothing was changed."
	textMasked         = "The feature is masked on this system. Nothing was changed."
	textRefreshBlocked = "The extensions cannot be removed, because a refresh of the extensions is not safe now. Nothing was changed."
	textNotStarted     = "The change could not be started. Nothing was changed."
)

// stepTexts has the text for each step that failed. It says only that.
var stepTexts = map[string]string{
	updex.StepSave:    "The setting of the feature could not be saved.",
	updex.StepInstall: "Not every extension of the feature could be installed.",
	updex.StepUnmerge: "The extensions could not be unmerged.",
	updex.StepUnlink:  "Not every link of the extensions could be removed.",
	updex.StepRemove:  "Not every file of the extensions could be removed.",
	updex.StepRefresh: "The refresh of the extensions failed.",
}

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
		if tooOld := refreshTooOld.FindStringSubmatch(feature.RefreshSkipped); tooOld != nil && !errors.Is(err, updex.ErrRefreshUnchecked) {
			feature.RefreshSkipped = tooOld[1]
		} else if feature.RefreshSkipped != "" {
			feature.RefreshSkipped = textRefreshSkipped
		}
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
// to be enabled or disabled when that ended with err or with a failed step. The
// message is empty for an error without parameters.
func changeFailure(steps updex.FeatureSteps, err error) (name, message string) {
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
	case len(steps.Failed) == 0:
		return errFeatureChangeFailed, textNotStarted
	}
	var texts []string
	for _, step := range steps.Failed {
		texts = append(texts, stepTexts[step])
	}
	return errFeatureChangeFailed, strings.Join(texts, " ")
}
