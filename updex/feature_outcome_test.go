package updex

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/frostyard/updex/v2/config"
	"github.com/frostyard/updex/v2/sysext"
)

// unmergeFails is a runner whose unmerge fails.
type unmergeFails struct{ *sysext.MockRunner }

func (unmergeFails) Unmerge() error { return errors.New("exit status 1") }

var _ sysext.PathSysextRunner = unmergeFails{}

// TestFeatureActionRebootRequired: RebootRequired says whether what the action
// did needs a reboot, and agrees with the advice in NextActionMessage.
func TestFeatureActionRebootRequired(t *testing.T) {
	enable := func(opts EnableFeatureOptions) func(*Client) (*FeatureActionResult, error) {
		return func(c *Client) (*FeatureActionResult, error) {
			return c.EnableFeature(t.Context(), "testfeature", opts)
		}
	}
	disable := func(opts DisableFeatureOptions) func(*Client) (*FeatureActionResult, error) {
		return func(c *Client) (*FeatureActionResult, error) {
			return c.DisableFeature(t.Context(), "testfeature", opts)
		}
	}
	for _, test := range []struct {
		name       string
		refreshErr error
		act        func(*Client) (*FeatureActionResult, error)
		want       bool
	}{
		{name: "enable", act: enable(EnableFeatureOptions{})},
		{name: "enable now", act: enable(EnableFeatureOptions{Now: true})},
		{name: "enable now without refresh", act: enable(EnableFeatureOptions{Now: true, NoRefresh: true}), want: true},
		{name: "enable now, refresh fails", refreshErr: errors.New("x"), act: enable(EnableFeatureOptions{Now: true}), want: true},
		{name: "enable now, dry run", act: enable(EnableFeatureOptions{Now: true, DryRun: true})},
		{name: "disable", act: disable(DisableFeatureOptions{})},
		{name: "disable now", act: disable(DisableFeatureOptions{Now: true})},
		{name: "disable now with force", act: disable(DisableFeatureOptions{Now: true, Force: true}), want: true},
		{name: "disable now without refresh", act: disable(DisableFeatureOptions{Now: true, NoRefresh: true}), want: true},
		{name: "disable now, refresh fails", refreshErr: errors.New("x"), act: disable(DisableFeatureOptions{Now: true}), want: true},
		{name: "disable now with force, dry run", act: disable(DisableFeatureOptions{Now: true, Force: true, DryRun: true})},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, runner, targetDir := refreshFailureFixture(t, strings.HasPrefix(test.name, "disable"))
			runner.RefreshErr = test.refreshErr
			if strings.HasPrefix(test.name, "disable") {
				if err := os.WriteFile(filepath.Join(targetDir, "testext_1.0.0.raw"), []byte("installed"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			result, err := test.act(client)
			if (err != nil) != (test.refreshErr != nil) {
				t.Fatalf("error = %v", err)
			}
			if result.RebootRequired != test.want {
				t.Errorf("RebootRequired = %v, want %v (%s)", result.RebootRequired, test.want, result.NextActionMessage)
			}
			if advised := strings.Contains(strings.ToLower(result.NextActionMessage), "reboot"); advised && !test.want {
				t.Errorf("the message advises a reboot: %q", result.NextActionMessage)
			}
		})
	}
}

// The same when the feature was installed before and the enable downloads
// nothing: a new link, or a refresh that does not succeed, needs a reboot.
func TestEnableFeature_InstalledImageRebootRequired(t *testing.T) {
	client, _, _ := refreshFailureFixture(t, false)
	runner := &catalogPathRunner{} // makes real links
	client.runner = runner
	enable := func(opts EnableFeatureOptions, want bool) {
		t.Helper()
		opts.Now = true
		result, _ := client.EnableFeature(t.Context(), "testfeature", opts)
		if result.RebootRequired != want {
			t.Errorf("%+v: RebootRequired = %v, want %v (%s)", opts, result.RebootRequired, want, result.NextActionMessage)
		}
	}
	link := filepath.Join(client.paths.sysextLinkDir, "testext.raw")

	enable(EnableFeatureOptions{}, false)
	enable(EnableFeatureOptions{NoRefresh: true}, false) // nothing changed
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	enable(EnableFeatureOptions{NoRefresh: true}, true) // the staged image is linked again
	runner.refreshErr = errors.New("exit status 1")
	enable(EnableFeatureOptions{}, true)
}

// After a failed unmerge nobody knows what is merged. The images and the links
// are all still there, so a reboot merges them again.
func TestDisableFeature_UnmergeFailureNeedsAReboot(t *testing.T) {
	client, runner, targetDir := refreshFailureFixture(t, true)
	client.runner = unmergeFails{runner}
	image := filepath.Join(targetDir, "testext_1.0.0.raw")
	if err := os.WriteFile(image, []byte("installed"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := client.DisableFeature(t.Context(), "testfeature", DisableFeatureOptions{Now: true})
	if err == nil || result.Success || result.Unmerged || !result.RebootRequired || result.DropIn == "" {
		t.Errorf("DisableFeature = %+v, %v", result, err)
	}
	if _, err := os.Stat(image); err != nil {
		t.Error(err)
	}
}

// A removal that fails half way still reports the files that are gone.
func TestDisableFeature_RemovalFailureReportsRemovedFiles(t *testing.T) {
	client, runner, targetDir := refreshFailureFixture(t, true)
	image := filepath.Join(targetDir, "testext_1.0.0.raw")
	if err := os.WriteFile(image, []byte("installed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(targetDir, "testext_2.0.0.raw", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	result, err := client.DisableFeature(t.Context(), "testfeature", DisableFeatureOptions{Now: true})
	if err == nil || runner.RefreshCalled {
		t.Fatalf("DisableFeature = %+v, %v, refresh ran: %v", result, err, runner.RefreshCalled)
	}
	if !slices.Equal(result.RemovedFiles, []string{image}) || !result.Unmerged || !result.RebootRequired {
		t.Errorf("result = %+v, want %s in RemovedFiles, Unmerged and RebootRequired", result, image)
	}
}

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
