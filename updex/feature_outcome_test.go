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

// merge records component as merged from image, as systemd-sysext does.
func merge(t *testing.T, c *Client, component, image string) {
	t.Helper()
	dir := filepath.Join(c.paths.sysextHierarchies[0], sysext.MergedStateDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "origin"), []byte(`{"extensions":{"`+component+`":{"path":"`+image+`"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
}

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
		{name: "disable now with force", act: disable(DisableFeatureOptions{Now: true, Force: true})}, // nothing was active
		{name: "disable now with force, merged", act: disable(DisableFeatureOptions{Now: true, Force: true}), want: true},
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
			if strings.HasSuffix(test.name, ", merged") {
				merge(t, client, "testext", filepath.Join(targetDir, "testext_1.0.0.raw"))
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

// The message of an enable names the images that it downloaded and those that it
// only linked, and why it left one as it was.
func TestEnableFeature_SaysWhatItInstalled(t *testing.T) {
	f := newRollbackFixture(t, "alpha", "beta")
	f.setup("alpha", "", "2.0.0") // on disk, not linked
	enable := func() *FeatureActionResult {
		t.Helper()
		result, err := f.client.EnableFeature(t.Context(), "grp", EnableFeatureOptions{Now: true})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	first := enable()
	if want := "Feature 'grp' enabled, 1 extension(s) downloaded and 1 linked that were already on disk"; first.NextActionMessage != want {
		t.Errorf("message = %q, want %q", first.NextActionMessage, want)
	}
	if !slices.Equal(first.DownloadedFiles, []string{"beta@2.0.0"}) || !slices.Equal(first.LinkedFiles, []string{"alpha@2.0.0"}) {
		t.Errorf("downloaded %v, linked %v", first.DownloadedFiles, first.LinkedFiles)
	}

	second := enable()
	if want := "Feature 'grp' enabled. Nothing was downloaded or linked: 2 extension(s) were already installed"; second.NextActionMessage != want {
		t.Errorf("message = %q, want %q", second.NextActionMessage, want)
	}
	if len(second.DownloadedFiles)+len(second.LinkedFiles) != 0 {
		t.Errorf("downloaded %v, linked %v", second.DownloadedFiles, second.LinkedFiles)
	}
}

func TestEnableFeature_SaysThatARollbackHoldsIt(t *testing.T) {
	f := newHeldFixture(t, "alpha")
	result, err := f.client.EnableFeature(t.Context(), "grp", EnableFeatureOptions{Now: true})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Feature 'grp' enabled. Nothing was downloaded or linked; not updated: alpha: held by rollback: rejected 3.0.0"; result.NextActionMessage != want {
		t.Errorf("message = %q, want %q", result.NextActionMessage, want)
	}
	f.wantLinks(map[string]string{"alpha": "2.0.0"})
}

// overriddenHost has a component feature with one image and a drop-in of the
// administrator with the given state.
func overriddenHost(t *testing.T, admin string) (client *Client, image string) {
	t.Helper()
	root, targetDir := t.TempDir(), t.TempDir()
	dir := filepath.Join(root, "sysupdate.demo.d")
	writeComponentFeature(t, dir, "alpha", admin == "true")
	image = filepath.Join(targetDir, "alpha_1.0.0.raw")
	for path, content := range map[string]string{
		image: "image",
		filepath.Join(dir, "alpha.transfer"): "[Transfer]\nFeatures=alpha\nVerify=false\n[Source]\nType=url-file\nPath=http://127.0.0.1:1\nMatchPattern=alpha_@v.raw\n" +
			"[Target]\nType=regular-file\nPath=" + targetDir + "\nMatchPattern=alpha_@v.raw\n",
		filepath.Join(dir, "alpha.feature.d", "99-admin.conf"): "[Feature]\nEnabled=" + admin + "\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return NewClient(ClientConfig{SysextRunner: &sysext.MockRunner{}, Paths: RuntimePaths{
		DefinitionRoots: []string{root}, SysextLinkDir: t.TempDir(), RunExtensionsDir: t.TempDir(), SysextHierarchies: []string{t.TempDir()},
	}}), image
}

// A saved setting that the administrator overrides is an error, and what
// Features says afterwards agrees with it.
func TestFeatureAction_OverriddenSetting(t *testing.T) {
	for _, component := range []string{"", "demo"} {
		for _, now := range []bool{false, true} {
			client, _ := overriddenHost(t, "false")
			enabled, enableErr := client.EnableFeature(t.Context(), "alpha", EnableFeatureOptions{Now: now, Component: component})
			if want := "feature 'alpha' is still disabled: another drop-in of the feature overrides " + enabled.DropIn; !errors.Is(enableErr, ErrSettingNotInEffect) || enableErr.Error() != want {
				t.Errorf("EnableFeature = %v, want %q", enableErr, want)
			}
			if enabled.Success || enabled.DropIn == "" || enabled.NextActionMessage != "" {
				t.Errorf("EnableFeature = %+v", enabled)
			}
			wantEnabled(t, client, false)

			enabledClient, image := overriddenHost(t, "true")
			disabled, disableErr := enabledClient.DisableFeature(t.Context(), "alpha", DisableFeatureOptions{Now: now, Force: now, Component: component})
			if !errors.Is(disableErr, ErrSettingNotInEffect) || disabled.Success || disabled.DropIn == "" || disabled.Unmerged {
				t.Errorf("DisableFeature = %+v, %v", disabled, disableErr)
			}
			wantEnabled(t, enabledClient, true)
			if _, err := os.Stat(image); err != nil {
				t.Errorf("the extension of an enabled feature is gone: %v", err)
			}
		}
	}
}

func wantEnabled(t *testing.T, c *Client, want bool) {
	t.Helper()
	features, err := c.Features(t.Context(), FeaturesOptions{})
	if err != nil || len(features) != 1 || features[0].Enabled != want {
		t.Errorf("Features = %+v, %v, want one feature with Enabled %v", features, err, want)
	}
}

// blockLink puts a directory with a file in it in place of the link of a
// component. systemd-sysext merges such a directory.
func blockLink(t *testing.T, c *Client, component string) string {
	t.Helper()
	path := filepath.Join(c.paths.sysextLinkDir, component+".raw")
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// A link that stays is an error, but the other steps still run: the unmerge has
// detached every extension of the host.
func TestDisableFeature_LinkThatStays(t *testing.T) {
	f := newRollbackFixture(t, "alpha", "beta")
	refreshes := 0
	f.client.runner = &catalogPathRunner{onRefresh: func() { refreshes++ }}
	f.setup("alpha", "1.0.0", "1.0.0")
	f.setup("beta", "1.0.0", "1.0.0")
	kept := blockLink(t, f.client, "alpha")

	result, err := f.client.DisableFeature(t.Context(), "grp", DisableFeatureOptions{Now: true, Force: true})
	if !errors.Is(err, ErrExtensionNotUnlinked) || result.Success || result.Error != err.Error() {
		t.Fatalf("DisableFeature = %+v, %v", result, err)
	}
	if len(result.RemovedFiles) != 2 || !result.Unmerged || refreshes != 1 {
		t.Errorf("result = %+v, want both images removed and a refresh", result)
	}
	if !strings.Contains(result.NextActionMessage, "link of alpha could not be removed") {
		t.Errorf("message = %q", result.NextActionMessage)
	}
	if _, err := os.Lstat(kept); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(filepath.Join(f.client.paths.sysextLinkDir, "beta.raw")); !os.IsNotExist(err) {
		t.Errorf("the link of beta: %v, want it removed", err)
	}
}

// Without the definitions nobody could remove the extension with updex.
func TestCatalogRemove_KeepsTheDefinitionsWhenALinkStays(t *testing.T) {
	roots := withComponentSearchRoots(t)
	catalogRoot := withCatalogConfigRoots(t)
	links := t.TempDir()
	server := newCatalogServer(t, "zoxide", "1.0.0", t.TempDir())
	writeCatalogRepo(t, catalogRoot, "fedora", server.URL, "")
	client := NewClient(ClientConfig{SysextRunner: &sysext.MockRunner{}, Paths: RuntimePaths{
		SysextLinkDir: links, RunExtensionsDir: t.TempDir(), SysextHierarchies: []string{t.TempDir()},
	}})
	if _, err := client.CatalogAdd(t.Context(), "zoxide", CatalogAddOptions{}); err != nil {
		t.Fatal(err)
	}
	kept := blockLink(t, client, "zoxide")
	if _, err := client.CatalogRemove(t.Context(), "zoxide", CatalogRemoveOptions{}); !errors.Is(err, ErrExtensionNotUnlinked) {
		t.Fatalf("CatalogRemove = %v, want ErrExtensionNotUnlinked", err)
	}
	transfer := filepath.Join(roots[0], "sysupdate.catalog-fedora.d", "zoxide.transfer")
	if _, err := os.Stat(transfer); err != nil {
		t.Fatal(err)
	}
	// After the obstacle is gone, the same command finishes.
	if err := os.RemoveAll(kept); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CatalogRemove(t.Context(), "zoxide", CatalogRemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(transfer); !os.IsNotExist(err) {
		t.Errorf("the definition is still there: %v", err)
	}
}

// Catalog remove deletes the definitions, so it does not matter that the
// administrator enables the feature. Catalog add cannot do what it promises when
// the administrator disables it, so it is rolled back.
func TestCatalog_OverriddenSetting(t *testing.T) {
	roots := withComponentSearchRoots(t)
	catalogRoot := withCatalogConfigRoots(t)
	server := newCatalogServer(t, "zoxide", "1.0.0", t.TempDir())
	writeCatalogRepo(t, catalogRoot, "fedora", server.URL, "")
	client := NewClient(ClientConfig{SysextRunner: &sysext.MockRunner{}, Paths: RuntimePaths{
		SysextLinkDir: t.TempDir(), RunExtensionsDir: t.TempDir(), SysextHierarchies: []string{t.TempDir()},
	}})
	if _, err := client.CatalogAdd(t.Context(), "zoxide", CatalogAddOptions{}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(roots[0], "sysupdate.catalog-fedora.d")
	admin, transfer := filepath.Join(dir, "zoxide.feature.d", "99-admin.conf"), filepath.Join(dir, "zoxide.transfer")
	if err := os.WriteFile(admin, []byte("[Feature]\nEnabled=true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CatalogRemove(t.Context(), "zoxide", CatalogRemoveOptions{}); err != nil {
		t.Errorf("CatalogRemove = %v", err)
	}
	if err := os.WriteFile(admin, []byte("[Feature]\nEnabled=false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CatalogAdd(t.Context(), "zoxide", CatalogAddOptions{}); !errors.Is(err, ErrSettingNotInEffect) {
		t.Errorf("CatalogAdd = %v, want ErrSettingNotInEffect", err)
	}
	if _, err := os.Stat(transfer); !os.IsNotExist(err) {
		t.Errorf("the definition is still there: %v", err)
	}
}
