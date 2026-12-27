package updex

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frostyard/updex/v2/config"
	"github.com/frostyard/updex/v2/sysext"
)

// A caller can tell the refusals apart, and none of them changes anything.
func TestFeatureActionRefusals(t *testing.T) {
	client, runner, targetDir := refreshFailureFixture(t, true)
	if err := os.WriteFile(filepath.Join(targetDir, "testext_1.0.0.raw"), []byte("installed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(os.DevNull, filepath.Join(client.config.Definitions, "hidden.feature")); err != nil {
		t.Fatal(err)
	}
	// The hierarchy says that the image is merged.
	state := filepath.Join(client.paths.sysextHierarchies[0], sysext.MergedStateDirName)
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "extensions"), []byte("testext\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for feature, want := range map[string]error{"missing": ErrFeatureNotFound, "hidden": ErrFeatureMasked, "testfeature": ErrExtensionsActive} {
		result, err := client.DisableFeature(t.Context(), feature, DisableFeatureOptions{Now: true})
		if !errors.Is(err, want) || err.Error() != result.Error || result.DropIn != "" {
			t.Errorf("DisableFeature(%s) = %+v, %v, want %v", feature, result, err, want)
		}
		if want == ErrExtensionsActive {
			continue
		}
		if _, err := client.EnableFeature(t.Context(), feature, EnableFeatureOptions{Now: true}); !errors.Is(err, want) {
			t.Errorf("EnableFeature(%s) = %v, want %v", feature, err, want)
		}
	}
	if runner.UnmergeCalled || runner.RefreshCalled {
		t.Error("a refusal unmerged or refreshed")
	}
	if _, err := os.Stat(config.EtcComponentDirIn("", client.paths.definitionRoots)); !os.IsNotExist(err) {
		t.Errorf("a refusal wrote a setting (%v)", err)
	}
}

// A dry run does no steps, and an SDK result has the steps outside its JSON, so
// the output of the command line does not change.
func TestDryRunDoesNothingAndJSONIsUnchanged(t *testing.T) {
	client, runner, targetDir := refreshFailureFixture(t, true)
	runner.RefreshErr = nil
	if err := os.WriteFile(filepath.Join(targetDir, "testext_1.0.0.raw"), []byte("installed"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		disabled, err := client.DisableFeature(t.Context(), "testfeature", DisableFeatureOptions{Now: true, DryRun: dryRun})
		if err != nil {
			t.Fatal(err)
		}
		enabled, err := client.EnableFeature(t.Context(), "testfeature", EnableFeatureOptions{Now: true, DryRun: dryRun})
		if err != nil {
			t.Fatal(err)
		}
		for _, result := range []*FeatureActionResult{disabled, enabled} {
			if none := reflect.DeepEqual(result.Steps, FeatureSteps{}); none != dryRun {
				t.Errorf("dry run %v: steps of %s = %+v", dryRun, result.Action, result.Steps)
			}
			data, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if text := string(data); strings.Contains(strings.ToLower(text), `"steps"`) || strings.Contains(text, `"refreshed"`) || strings.Contains(text, `"linked"`) {
				t.Errorf("the JSON has the steps: %s", text)
			}
		}
	}
}
