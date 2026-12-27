package updex

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frostyard/updex/v2/sysext"
)

// advice fixtures use the temp-host + catalogPathRunner pattern: no real
// sysext, root or network beyond the httptest catalog server.
func newAdviceClient(t *testing.T, name string, runner *catalogPathRunner) (*Client, string, string, string) {
	t.Helper()
	definitionRoot, catalogRoot, targetDir, linkDir := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	server := newCatalogServer(t, name, "1.0.0", targetDir)
	writeCatalogRepo(t, catalogRoot, "fedora", server.URL, "")
	client := NewClient(ClientConfig{
		Paths: RuntimePaths{
			DefinitionRoots:    []string{definitionRoot},
			CatalogConfigRoots: []string{catalogRoot},
			CatalogCacheDir:    DisableCatalogCache,
			CatalogTargetPath:  targetDir,
			SysextLinkDir:      linkDir,
			RunExtensionsDir:   t.TempDir(),
			SysextHierarchies:  []string{t.TempDir()},
		},
		SysextRunner: runner,
	})
	return client, definitionRoot, targetDir, linkDir
}

func assertNoActivationClaim(t *testing.T, msg string) {
	t.Helper()
	for _, bad := range []string{"enabled", "reboot", "Reboot", "downloaded"} {
		if strings.Contains(msg, bad) {
			t.Errorf("advice %q must not contain %q", msg, bad)
		}
	}
}

func TestCatalogAdd_RefreshFailureAdvice(t *testing.T) {
	const name = "zoxide"

	t.Run("fresh add tells operator to fix refresh and retry", func(t *testing.T) {
		refreshErr := errors.New("injected refresh failure")
		client, defRoot, targetDir, linkDir := newAdviceClient(t, name, &catalogPathRunner{refreshErr: refreshErr})
		result, err := client.CatalogAdd(t.Context(), name, CatalogAddOptions{})
		if !errors.Is(err, refreshErr) {
			t.Fatalf("error = %v, want refresh failure", err)
		}
		if result == nil || result.Enable == nil {
			t.Fatalf("result = %+v, want enable result", result)
		}
		msg := result.Enable.NextActionMessage
		assertNoActivationClaim(t, msg)
		for _, want := range []string{"rolled back", "removed", "left in place", "retry the add"} {
			if !strings.Contains(msg, want) {
				t.Errorf("advice %q missing %q", msg, want)
			}
		}
		if result.Enable.Error == "" || result.Enable.RefreshError == "" {
			t.Errorf("enable error fields must be preserved: %+v", result.Enable)
		}
		if result.Enable.RebootRequired {
			t.Error("RebootRequired is set, but a reboot does not finish an add that was rolled back")
		}
		if _, err := os.Stat(filepath.Join(defRoot, "sysupdate.catalog-fedora.d")); !os.IsNotExist(err) {
			t.Errorf("definitions left on disk: %v", err)
		}
		if _, err := os.Stat(filepath.Join(targetDir, name+"-1.0.0.raw")); !os.IsNotExist(err) {
			t.Errorf("staged image left: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(linkDir, name+".raw")); !os.IsNotExist(err) {
			t.Errorf("link left: %v", err)
		}
	})

	t.Run("re-add says previous state restored", func(t *testing.T) {
		client, defRoot, _, _ := newAdviceClient(t, name, &catalogPathRunner{})
		if _, err := client.CatalogAdd(t.Context(), name, CatalogAddOptions{}); err != nil {
			t.Fatal(err)
		}
		runner := client.runner.(*catalogPathRunner)
		refreshErr := errors.New("injected refresh failure")
		runner.refreshErr = refreshErr
		result, err := client.CatalogAdd(t.Context(), name, CatalogAddOptions{})
		if !errors.Is(err, refreshErr) {
			t.Fatalf("error = %v", err)
		}
		msg := result.Enable.NextActionMessage
		assertNoActivationClaim(t, msg)
		if !strings.Contains(msg, "previous definitions") || !strings.Contains(msg, "restored") || !strings.Contains(msg, "retry the add") {
			t.Errorf("re-add advice = %q", msg)
		}
		if _, err := os.Stat(filepath.Join(defRoot, "sysupdate.catalog-fedora.d", name+".transfer")); err != nil {
			t.Errorf("previous transfer not kept: %v", err)
		}
	})

	t.Run("incomplete rollback is reported as uncertain", func(t *testing.T) {
		refreshErr := errors.New("injected refresh failure")
		runner := &catalogPathRunner{refreshErr: refreshErr}
		client, _, _, linkDir := newAdviceClient(t, name, runner)
		linkPath := filepath.Join(linkDir, name+".raw")
		runner.onRefresh = func() {
			_ = os.Remove(linkPath)
			_ = os.Mkdir(linkPath, 0755)
			_ = os.WriteFile(filepath.Join(linkPath, "keep"), []byte("x"), 0644)
		}
		result, err := client.CatalogAdd(t.Context(), name, CatalogAddOptions{})
		if !errors.Is(err, refreshErr) || !strings.Contains(err.Error(), "remove newly created") {
			t.Fatalf("error = %v, want refresh and rollback errors joined", err)
		}
		msg := result.Enable.NextActionMessage
		assertNoActivationClaim(t, msg)
		for _, want := range []string{"incomplete or uncertain", result.TransferFile, result.FeatureFile, "Do not assume"} {
			if !strings.Contains(msg, want) {
				t.Errorf("advice %q missing %q", msg, want)
			}
		}
		if strings.Contains(msg, "removed, so") {
			t.Errorf("must not claim restoration: %q", msg)
		}
	})

	t.Run("activation incomplete keeps distinct evidence", func(t *testing.T) {
		refreshErr := fmt.Errorf("sysusers: %w", sysext.ErrActivationIncomplete)
		client, _, _, _ := newAdviceClient(t, name, &catalogPathRunner{refreshErr: refreshErr})
		result, err := client.CatalogAdd(t.Context(), name, CatalogAddOptions{})
		if !errors.Is(err, sysext.ErrActivationIncomplete) {
			t.Fatalf("error identity lost: %v", err)
		}
		msg := result.Enable.NextActionMessage
		assertNoActivationClaim(t, msg)
		if !strings.Contains(msg, "merged before activation failed") || !strings.Contains(msg, "not known to match") {
			t.Errorf("advice = %q", msg)
		}
	})

	t.Run("no-refresh success keeps standalone advice", func(t *testing.T) {
		client, _, _, _ := newAdviceClient(t, name, &catalogPathRunner{})
		result, err := client.CatalogAdd(t.Context(), name, CatalogAddOptions{NoRefresh: true})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(result.Enable.NextActionMessage, "enabled") {
			t.Errorf("success advice changed: %q", result.Enable.NextActionMessage)
		}
	})
}

// A first catalog add can start with staged images or a sysext link already
// on disk; rollback restores them, so the advice must not say they were removed.
func TestCatalogAdd_RefreshFailureKeepsPreExistingStagedState(t *testing.T) {
	const name = "zoxide"
	refreshErr := errors.New("injected refresh failure")
	client, defRoot, targetDir, linkDir := newAdviceClient(t, name, &catalogPathRunner{refreshErr: refreshErr})
	oldImage := filepath.Join(targetDir, name+"-0.9.0.raw")
	if err := os.WriteFile(oldImage, []byte("old image"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(linkDir, name+".raw")
	if err := os.Symlink(oldImage, link); err != nil {
		t.Fatal(err)
	}

	result, err := client.CatalogAdd(t.Context(), name, CatalogAddOptions{})
	if !errors.Is(err, refreshErr) {
		t.Fatalf("error = %v, want refresh failure", err)
	}
	msg := result.Enable.NextActionMessage
	assertNoActivationClaim(t, msg)
	for _, want := range []string{"rolled back", "existed before the add were left in place", "retry the add"} {
		if !strings.Contains(msg, want) {
			t.Errorf("advice %q missing %q", msg, want)
		}
	}
	if data, err := os.ReadFile(oldImage); err != nil || string(data) != "old image" {
		t.Errorf("pre-existing staged image not preserved: %q, %v", data, err)
	}
	if got, err := os.Readlink(link); err != nil || got != oldImage {
		t.Errorf("pre-existing link = %q, %v; want %q", got, err, oldImage)
	}
	if _, err := os.Stat(filepath.Join(targetDir, name+"-1.0.0.raw")); !os.IsNotExist(err) {
		t.Errorf("newly staged image left: %v", err)
	}
	if _, err := os.Stat(filepath.Join(defRoot, "sysupdate.catalog-fedora.d")); !os.IsNotExist(err) {
		t.Errorf("definitions left on disk: %v", err)
	}
}

// enable installs every active transfer of the feature, but the add only
// snapshots the generated one. A companion transfer's staged image and link
// survive the rollback, so the advice must say the rollback is incomplete.
func TestCatalogAdd_RefreshFailureWithCompanionTransferIsUncertain(t *testing.T) {
	const name = "zoxide"
	refreshErr := errors.New("injected refresh failure")
	client, defRoot, targetDir, linkDir := newAdviceClient(t, name, &catalogPathRunner{refreshErr: refreshErr})

	// A url-file source the offline httptest server can serve.
	manifest := []byte(fmt.Sprintf("%s  companion-1.0.0.raw\n", hashContent([]byte("companion image"))))
	companionServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/companion/SHA256SUMS":
			_, _ = w.Write(manifest)
		case "/companion/companion-1.0.0.raw":
			_, _ = w.Write([]byte("companion image"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(companionServer.Close)
	compDir := filepath.Join(defRoot, "sysupdate.catalog-fedora.d")
	if err := os.MkdirAll(compDir, 0o755); err != nil {
		t.Fatal(err)
	}
	companion := fmt.Sprintf(`[Transfer]
Features=%s
Verify=false

[Source]
Type=url-file
Path=%s/companion/
MatchPattern=companion-@v.raw

[Target]
Type=regular-file
Path=%s
MatchPattern=companion-@v.raw
CurrentSymlink=companion.raw
`, name, companionServer.URL, targetDir)
	if err := os.WriteFile(filepath.Join(compDir, "companion.transfer"), []byte(companion), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := client.CatalogAdd(t.Context(), name, CatalogAddOptions{})
	if !errors.Is(err, refreshErr) {
		t.Fatalf("error = %v, want refresh failure", err)
	}
	if result == nil || result.Enable == nil {
		t.Fatalf("result = %+v, want enable result", result)
	}
	msg := result.Enable.NextActionMessage
	assertNoActivationClaim(t, msg)
	for _, want := range []string{"incomplete or uncertain", "companion", "Do not assume"} {
		if !strings.Contains(msg, want) {
			t.Errorf("advice %q missing %q", msg, want)
		}
	}
	if strings.Contains(msg, "were removed") {
		t.Errorf("must not claim a clean rollback: %q", msg)
	}
	// The mutation behaviour is unchanged: the companion's artifacts remain.
	if _, err := os.Stat(filepath.Join(targetDir, "companion-1.0.0.raw")); err != nil {
		t.Errorf("companion image should remain staged: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(linkDir, "companion.raw")); err != nil {
		t.Errorf("companion link should remain: %v", err)
	}
	if _, err := os.Stat(filepath.Join(targetDir, name+"-1.0.0.raw")); !os.IsNotExist(err) {
		t.Errorf("generated image left: %v", err)
	}
}
