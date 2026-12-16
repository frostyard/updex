package updex

import (
	"bytes"
	"errors"
	"testing"

	"github.com/frostyard/clix"
	"github.com/frostyard/updex/v2/sysext"
	"github.com/spf13/cobra"
)

func TestSplitCatalogArg(t *testing.T) {
	tests := []struct {
		arg      string
		repoFlag string
		wantRepo string
		wantName string
		wantErr  bool
	}{
		{arg: "zoxide", wantRepo: "", wantName: "zoxide"},
		{arg: "zoxide", repoFlag: "fedora", wantRepo: "fedora", wantName: "zoxide"},
		{arg: "fedora/zoxide", wantRepo: "fedora", wantName: "zoxide"},
		{arg: "fedora/zoxide", repoFlag: "fedora", wantRepo: "fedora", wantName: "zoxide"},
		{arg: "fedora/zoxide", repoFlag: "community", wantErr: true},
		{arg: "/zoxide", wantErr: true},
		{arg: "fedora/", wantErr: true},
		{arg: "a/b/c", wantErr: true},
	}

	for _, tt := range tests {
		repo, name, err := splitCatalogArg(tt.arg, tt.repoFlag)
		if tt.wantErr {
			if err == nil {
				t.Errorf("splitCatalogArg(%q, %q): expected error", tt.arg, tt.repoFlag)
			}
			continue
		}
		if err != nil {
			t.Errorf("splitCatalogArg(%q, %q): unexpected error %v", tt.arg, tt.repoFlag, err)
			continue
		}
		if repo != tt.wantRepo || name != tt.wantName {
			t.Errorf("splitCatalogArg(%q, %q) = (%q, %q), want (%q, %q)",
				tt.arg, tt.repoFlag, repo, name, tt.wantRepo, tt.wantName)
		}
	}
}

// TestRunCatalogAdd_JSONJoinReportsSDKErrorBeforeWriterFailure is the
// runCatalogAdd sibling of TestRunFeaturesCheck_JoinsSDKAndJSONOutputErrors:
// the join needs a non-nil result alongside the SDK error, which a real add
// whose enable step fails produces (the SDK rolls the add back and still
// reports what it attempted). A failing add and a JSON stdout that cannot be
// written are both reported, the SDK error first. Each run gets its own
// fixture so the baseline never depends on the joined run's mutations.
func TestRunCatalogAdd_JSONJoinReportsSDKErrorBeforeWriterFailure(t *testing.T) {
	refreshErr := errors.New("refresh refused")

	// Baseline: the SDK error alone, on an isolated fixture with a JSON
	// writer that works.
	fxOK := newCatalogCLIFixture(t)
	fxOK.addRepo(t, "fedora")
	setCatalogCLIFlags(t, catalogCLIFlags{
		repo:       "fedora",
		jsonOutput: true,
		runner:     &sysext.MockRunner{RefreshErr: refreshErr},
	})
	oldStdout := clix.Stdout
	t.Cleanup(func() { clix.Stdout = oldStdout })
	clix.Stdout = &bytes.Buffer{}
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	sdkErr := runCatalogAdd(cmd, []string{"zoxide"})
	if sdkErr == nil {
		t.Fatal("expected a non-nil SDK error when the enable step fails")
	}

	// Joined: the same failure on a second isolated fixture, with a JSON
	// writer that refuses every write.
	fx := newCatalogCLIFixture(t)
	fx.addRepo(t, "fedora")
	setCatalogCLIFlags(t, catalogCLIFlags{
		repo:       "fedora",
		jsonOutput: true,
		runner:     &sysext.MockRunner{RefreshErr: refreshErr},
	})
	clix.Stdout = refusingJSONWriter{}
	joined := runCatalogAdd(cmd, []string{"zoxide"})
	if !errors.Is(sdkErr, refreshErr) || !errors.Is(joined, refreshErr) {
		t.Fatalf("SDK error = %v, joined = %v, want both to wrap the injected refresh failure", sdkErr, joined)
	}
	assertJSONJoinOrderIsSDKFirst(t, joined, sdkErr)
}

// TestRunCatalogRemove_JSONJoinReportsSDKErrorBeforeWriterFailure is the
// runCatalogRemove sibling of TestRunFeaturesCheck_JoinsSDKAndJSONOutputErrors:
// the join needs a non-nil result alongside the SDK error, which a real
// remove whose disable step fails produces (the SDK reports the disable
// outcome and returns its error). A failing remove and a JSON stdout that
// cannot be written are both reported, the SDK error first. Each run gets
// its own fixture so the baseline never depends on the joined run's
// mutations.
func TestRunCatalogRemove_JSONJoinReportsSDKErrorBeforeWriterFailure(t *testing.T) {
	refreshErr := errors.New("refresh refused")

	// Baseline: the SDK error alone, on an isolated fixture with a JSON
	// writer that works.
	fxOK := newCatalogCLIFixture(t)
	fxOK.addRepo(t, "fedora")
	fxOK.install(t, "fedora")
	setCatalogCLIFlags(t, catalogCLIFlags{
		repo:       "fedora",
		jsonOutput: true,
		runner:     &sysext.MockRunner{RefreshErr: refreshErr},
	})
	oldStdout := clix.Stdout
	t.Cleanup(func() { clix.Stdout = oldStdout })
	clix.Stdout = &bytes.Buffer{}
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	sdkErr := runCatalogRemove(cmd, []string{"zoxide"})
	if sdkErr == nil {
		t.Fatal("expected a non-nil SDK error when the disable step fails")
	}

	// Joined: the same failure on a second isolated fixture, with a JSON
	// writer that refuses every write.
	fx := newCatalogCLIFixture(t)
	fx.addRepo(t, "fedora")
	fx.install(t, "fedora")
	setCatalogCLIFlags(t, catalogCLIFlags{
		repo:       "fedora",
		jsonOutput: true,
		runner:     &sysext.MockRunner{RefreshErr: refreshErr},
	})
	clix.Stdout = refusingJSONWriter{}
	joined := runCatalogRemove(cmd, []string{"zoxide"})
	if !errors.Is(sdkErr, refreshErr) || !errors.Is(joined, refreshErr) {
		t.Fatalf("SDK error = %v, joined = %v, want both to wrap the injected refresh failure", sdkErr, joined)
	}
	assertJSONJoinOrderIsSDKFirst(t, joined, sdkErr)
}
