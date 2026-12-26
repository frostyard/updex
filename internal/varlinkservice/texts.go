package varlinkservice

import (
	"errors"
	"regexp"
	"slices"

	"github.com/frostyard/updex/v2/sysext"
	"github.com/frostyard/updex/v2/updex"
)

// An error of the SDK can hold paths of this system and source URLs with a
// password. The caller may be any local user, so a reply has only the texts
// of this file, and the journal has the error itself.

const (
	seeLog = " The system log has the details."

	textTimeLimit   = "The update took longer than 5 minutes and was stopped. A new update continues it." + seeLog
	textUnreachable = "No source of the extensions could be reached." + seeLog
	textComponents  = "One or more components could not be updated." + seeLog
	textBoth        = "One or more components could not be updated, and the activation of the others did not finish." + seeLog
	textActivation  = "The extensions are updated, but their activation did not finish. A restart finishes it." + seeLog
	textFailed      = "The update did not finish." + seeLog

	textRefreshSkipped = "refresh skipped: an extension could not be checked; it takes effect at the next boot"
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

// refreshTooOld is the only refresh_skipped text that has no error in it.
var refreshTooOld = regexp.MustCompile(`^refresh skipped: [\w.+-]+ needs image >= [\w.+~-]+ \(running image [\w.+~-]+\); it takes effect at the next boot$`)

// publicResults returns a copy of results with the texts for the caller.
func publicResults(results []updex.UpdateFeaturesResult) []updex.UpdateFeaturesResult {
	public := make([]updex.UpdateFeaturesResult, len(results))
	copy(public, results)
	for i := range public {
		feature := &public[i]
		if feature.RefreshSkipped != "" && !refreshTooOld.MatchString(feature.RefreshSkipped) {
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

func componentFailed(results []updex.UpdateFeaturesResult) bool {
	return slices.ContainsFunc(results, func(feature updex.UpdateFeaturesResult) bool {
		return slices.ContainsFunc(feature.Results, func(component updex.UpdateResult) bool { return component.Error != "" })
	})
}

// failure returns the error name and the message for an update that ended with
// err. A restart finishes an activation, but not a component that failed.
func failure(results []updex.UpdateFeaturesResult, err error) (name, message string) {
	incomplete := errors.Is(err, sysext.ErrActivationIncomplete)
	switch {
	case errors.Is(err, updex.ErrSourcesUnreachable):
		return errUpdateFailed, textUnreachable
	case componentFailed(results) && incomplete:
		return errUpdateFailed, textBoth
	case componentFailed(results):
		return errUpdateFailed, textComponents
	case incomplete:
		return errActivationIncomplete, textActivation
	}
	return errUpdateFailed, textFailed
}
