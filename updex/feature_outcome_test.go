package updex

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/frostyard/updex/v2/config"
	"github.com/frostyard/updex/v2/internal/testutil"
	"github.com/frostyard/updex/v2/sysext"
)

// unmergeFails is a runner whose unmerge fails.
type unmergeFails struct{ *sysext.MockRunner }

func (unmergeFails) Unmerge() error { return errors.New("exit status 1") }

var _ sysext.PathSysextRunner = unmergeFails{}

// asHost gives the client a runner that does what systemd-sysext does.
func asHost(t *testing.T, c *Client, mock *sysext.MockRunner) *hostRunner {
	runner := &hostRunner{MockRunner: mock, t: t, links: c.paths.sysextLinkDir, hierarchy: c.paths.sysextHierarchies[0]}
	c.runner = runner
	return runner
}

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
			asHost(t, client, runner)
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
			if advised := strings.Contains(strings.ToLower(strings.ReplaceAll(result.NextActionMessage, result.DropIn, "")), "reboot"); advised && !test.want {
				t.Errorf("the message advises a reboot: %q", result.NextActionMessage)
			}
		})
	}
}

// The same when the feature was installed before and the enable downloads
// nothing: a new link, or a refresh that does not succeed, needs a reboot.
func TestEnableFeature_InstalledImageRebootRequired(t *testing.T) {
	client, _, _ := refreshFailureFixture(t, false)
	runner := asHost(t, client, &sysext.MockRunner{})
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
	testutil.Unmerge(t, runner.hierarchy)
	enable(EnableFeatureOptions{NoRefresh: true}, true) // the staged image is linked again
	runner.RefreshErr = errors.New("exit status 1")
	testutil.Unmerge(t, runner.hierarchy)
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
	asHost(t, f.client, &sysext.MockRunner{})
	f.setup("alpha", "", "2.0.0") // on disk, not linked
	const state = "Feature 'grp' enabled. On this system now: alpha: version 2.0.0 merged, version 2.0.0 linked, on disk: alpha_2.0.0.raw; beta: version 2.0.0 merged, version 2.0.0 linked, on disk: beta_1.0.0.raw beta_2.0.0.raw."
	enable := func() *FeatureActionResult {
		t.Helper()
		result, err := f.client.EnableFeature(t.Context(), "grp", EnableFeatureOptions{Now: true})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	first := enable()
	if want := state; first.NextActionMessage != want {
		t.Errorf("message = %q, want %q", first.NextActionMessage, want)
	}
	if !slices.Equal(first.DownloadedFiles, []string{"beta@2.0.0"}) || !slices.Equal(first.LinkedFiles, []string{"alpha@2.0.0"}) {
		t.Errorf("downloaded %v, linked %v", first.DownloadedFiles, first.LinkedFiles)
	}

	second := enable()
	if want := state; second.NextActionMessage != want {
		t.Errorf("message = %q, want %q", second.NextActionMessage, want)
	}
	if len(second.DownloadedFiles)+len(second.LinkedFiles) != 0 {
		t.Errorf("downloaded %v, linked %v", second.DownloadedFiles, second.LinkedFiles)
	}
}

func TestEnableFeature_SaysThatARollbackHoldsIt(t *testing.T) {
	f := newHeldFixture(t, "alpha")
	asHost(t, f.client, &sysext.MockRunner{})
	result, err := f.client.EnableFeature(t.Context(), "grp", EnableFeatureOptions{Now: true})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Feature 'grp' enabled. On this system now: alpha: version 2.0.0 merged, version 2.0.0 linked, on disk: alpha_1.0.0.raw alpha_2.0.0.raw alpha_3.0.0.raw. Not updated: alpha: held by rollback: rejected 3.0.0."; result.NextActionMessage != want {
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
			if enabled.Success || enabled.DropIn == "" || enabled.State.Setting != SettingDisabled || !strings.HasPrefix(enabled.NextActionMessage, "Feature 'alpha' is still disabled: ") {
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
	if !strings.Contains(result.NextActionMessage, "The link of alpha was not removed") {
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
	added, err := client.CatalogAdd(t.Context(), "zoxide", CatalogAddOptions{})
	if !errors.Is(err, ErrSettingNotInEffect) {
		t.Errorf("CatalogAdd = %v, want ErrSettingNotInEffect", err)
	}
	// What the enable read from the host is not so after the rollback.
	if e := added.Enable; e.State != nil || e.NextActionMessage != "" || e.RebootRequired || e.Error == "" {
		t.Errorf("the result of the enable = %+v", e)
	}
	if _, err := os.Stat(transfer); !os.IsNotExist(err) {
		t.Errorf("the definition is still there: %v", err)
	}
}

// When the link and the image both stay, a caller sees both errors, and the
// result names both.
func TestDisableFeature_LinkAndImageThatStay(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may write everything")
	}
	f := newRollbackFixture(t, "alpha")
	asHost(t, f.client, &sysext.MockRunner{})
	f.setup("alpha", "1.0.0", "1.0.0")
	image, err := filepath.EvalSymlinks(filepath.Join(f.client.paths.sysextLinkDir, "alpha.raw"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{f.client.paths.sysextLinkDir, filepath.Dir(image)} {
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	}
	result, err := f.client.DisableFeature(t.Context(), "grp", DisableFeatureOptions{Now: true, Force: true})
	if !errors.Is(err, ErrExtensionNotUnlinked) || !errors.Is(err, ErrImagesNotRemoved) || result.Error != err.Error() || strings.Contains(result.Error, "\n") {
		t.Errorf("DisableFeature = %v, result %+v, want both errors on one line", err, result)
	}
	if state := result.State.Extensions[0]; state.Link != LinkImage || state.LinkedVersion != "1.0.0" || !slices.Equal(state.Images, []string{"alpha_1.0.0.raw"}) {
		t.Errorf("state = %+v", state)
	}
	if !strings.Contains(result.NextActionMessage, "The link of alpha was not removed") {
		t.Errorf("message = %q", result.NextActionMessage)
	}
}

// A refresh can end without an error and still leave the extension out, for
// example when the image does not fit the system.
func TestEnableFeature_RefreshThatDoesNotMerge(t *testing.T) {
	f := newRollbackFixture(t, "alpha")
	f.client.runner = &catalogPathRunner{} // makes links, but merges nothing
	result, err := f.client.EnableFeature(t.Context(), "grp", EnableFeatureOptions{Now: true})
	if err != nil {
		t.Fatal(err)
	}
	if want := "The refresh ran without an error, but the linked version is not merged: alpha."; !strings.HasSuffix(result.NextActionMessage, want) || result.State.Extensions[0].RunningVersion != "" {
		t.Errorf("message = %q, state %+v, want %q", result.NextActionMessage, result.State, want)
	}
}

// What is at the place of a link is told apart, and an extension can be merged
// without a recorded version.
func TestFeatureState_Links(t *testing.T) {
	for _, test := range []struct {
		name          string
		prepare       func(link, image string) error
		link, version string
		text          string
	}{
		{"none", func(string, string) error { return nil }, LinkNone, "", "not linked"},
		{"image", func(link, image string) error { return os.Symlink(image, link) }, LinkImage, "1.0.0", "version 1.0.0 linked"},
		{"broken", func(link, _ string) error { return os.Symlink("gone.raw", link) }, LinkBroken, "", "its link names a missing image"},
		{"other file", func(link, _ string) error { return os.Symlink(os.DevNull, link) }, LinkOther, "", "something else is in place of its link"},
		{"directory", func(link, _ string) error { return os.Mkdir(link, 0o755) }, LinkOther, "", "something else is in place of its link"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client, _, targetDir := refreshFailureFixture(t, false)
			image := filepath.Join(targetDir, "testext_1.0.0.raw")
			if err := os.WriteFile(image, []byte("installed"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := test.prepare(filepath.Join(client.paths.sysextLinkDir, "testext.raw"), image); err != nil {
				t.Fatal(err)
			}
			// systemd before 258 records only the name.
			state := filepath.Join(client.paths.sysextHierarchies[0], sysext.MergedStateDirName)
			if err := errors.Join(os.Mkdir(state, 0o755), os.WriteFile(filepath.Join(state, "extensions"), []byte("testext\n"), 0o644)); err != nil {
				t.Fatal(err)
			}
			result, err := client.EnableFeature(t.Context(), "testfeature", EnableFeatureOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if e := result.State.Extensions[0]; e.Link != test.link || e.LinkedVersion != test.version || e.RunningVersion != sysext.UnknownVersion || len(e.Unconfirmed) != 0 {
				t.Errorf("state = %+v, want link %q %q", e, test.link, test.version)
			}
			if want := "testext: merged (version not known), " + test.text + ", on disk: testext_1.0.0.raw."; !strings.Contains(result.NextActionMessage, want) {
				t.Errorf("message = %q, want %q", result.NextActionMessage, want)
			}
		})
	}
}
