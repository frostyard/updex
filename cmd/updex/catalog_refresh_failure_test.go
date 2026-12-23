package updex

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frostyard/updex/v2/sysext"
)

// linkSabotageRunner replaces the sysext link with a non-empty directory
// during Refresh so the add's rollback cannot remove it.
type linkSabotageRunner struct {
	*sysext.MockRunner
	link string
}

func (r *linkSabotageRunner) Refresh() error {
	_ = os.Remove(r.link)
	_ = os.Mkdir(r.link, 0o755)
	_ = os.WriteFile(filepath.Join(r.link, "keep"), []byte("x"), 0o644)
	return r.MockRunner.Refresh()
}

func TestRunCatalogAdd_RefreshFailureAdvice(t *testing.T) {
	refreshErr := errors.New("refresh refused")
	badClaims := []string{"enabled", "eboot", "activate"}

	t.Run("fresh add JSON carries rollback advice and exit error", func(t *testing.T) {
		fx := newCatalogCLIFixture(t)
		fx.addRepo(t, "fedora")
		setCatalogCLIFlags(t, catalogCLIFlags{repo: "fedora", jsonOutput: true, runner: &sysext.MockRunner{RefreshErr: refreshErr}})
		out, err := runCatalogHandler(t, runCatalogAdd, "zoxide")
		if !errors.Is(err, refreshErr) {
			t.Fatalf("error = %v, want refresh failure", err)
		}
		r := decodeCatalogAddResult(t, out)
		if r.Enable == nil {
			t.Fatalf("JSON lacks enable result: %s", out)
		}
		msg := r.Enable.NextActionMessage
		for _, want := range []string{"rolled back", "retry the add", "left in place"} {
			if !strings.Contains(msg, want) {
				t.Errorf("advice %q missing %q", msg, want)
			}
		}
		for _, bad := range badClaims {
			if strings.Contains(msg, bad) {
				t.Errorf("advice %q contains %q", msg, bad)
			}
		}
		if !strings.Contains(r.Enable.RefreshError, "refresh refused") {
			t.Errorf("refresh_error = %q", r.Enable.RefreshError)
		}
		fx.assertUntouched(t, "fedora")
	})

	t.Run("fresh add text shows recovery guidance and keeps the error", func(t *testing.T) {
		fx := newCatalogCLIFixture(t)
		fx.addRepo(t, "fedora")
		setCatalogCLIFlags(t, catalogCLIFlags{repo: "fedora", runner: &sysext.MockRunner{RefreshErr: refreshErr}})
		out, err := runCatalogHandler(t, runCatalogAdd, "zoxide")
		if !errors.Is(err, refreshErr) {
			t.Fatalf("error = %v", err)
		}
		assertNotContains(t, out, "Added fedora/zoxide", "enabled", "eboot")
		text := err.Error()
		for _, want := range []string{"refresh refused", "rolled back", "retry the add", "left in place"} {
			if !strings.Contains(text, want) {
				t.Errorf("diagnostic %q missing %q", text, want)
			}
		}
		fx.assertUntouched(t, "fedora")
	})

	t.Run("incomplete rollback text is uncertain and keeps joined errors", func(t *testing.T) {
		fx := newCatalogCLIFixture(t)
		fx.addRepo(t, "fedora")
		link := filepath.Join(fx.sysextDir, "zoxide.raw")
		setCatalogCLIFlags(t, catalogCLIFlags{repo: "fedora",
			runner: &linkSabotageRunner{MockRunner: &sysext.MockRunner{RefreshErr: refreshErr}, link: link}})
		_, err := runCatalogHandler(t, runCatalogAdd, "zoxide")
		if !errors.Is(err, refreshErr) {
			t.Fatalf("error = %v", err)
		}
		text := err.Error()
		for _, want := range []string{"refresh refused", "remove newly created", link, "incomplete or uncertain", "Do not assume"} {
			if !strings.Contains(text, want) {
				t.Errorf("diagnostic %q missing %q", text, want)
			}
		}
		if strings.Contains(text, "were removed") {
			t.Errorf("diagnostic claims restoration: %q", text)
		}
	})

	t.Run("re-add JSON reports previous state restored", func(t *testing.T) {
		fx := newCatalogCLIFixture(t)
		fx.addRepo(t, "fedora")
		fx.install(t, "fedora")
		before, err := os.ReadFile(fx.transferFile("fedora"))
		if err != nil {
			t.Fatal(err)
		}
		setCatalogCLIFlags(t, catalogCLIFlags{repo: "fedora", jsonOutput: true, runner: &sysext.MockRunner{RefreshErr: refreshErr}})
		out, err := runCatalogHandler(t, runCatalogAdd, "zoxide")
		if !errors.Is(err, refreshErr) {
			t.Fatalf("error = %v", err)
		}
		msg := decodeCatalogAddResult(t, out).Enable.NextActionMessage
		if !strings.Contains(msg, "previous definitions") || !strings.Contains(msg, "retry the add") {
			t.Errorf("advice = %q", msg)
		}
		after, err := os.ReadFile(fx.transferFile("fedora"))
		if err != nil || string(after) != string(before) {
			t.Errorf("previous transfer not restored: %v", err)
		}
		fx.assertInstalled(t, "fedora")
	})

	t.Run("incomplete rollback JSON is uncertain and joins errors", func(t *testing.T) {
		fx := newCatalogCLIFixture(t)
		fx.addRepo(t, "fedora")
		link := filepath.Join(fx.sysextDir, "zoxide.raw")
		setCatalogCLIFlags(t, catalogCLIFlags{repo: "fedora", jsonOutput: true,
			runner: &linkSabotageRunner{MockRunner: &sysext.MockRunner{RefreshErr: refreshErr}, link: link}})
		out, err := runCatalogHandler(t, runCatalogAdd, "zoxide")
		if !errors.Is(err, refreshErr) || !strings.Contains(err.Error(), "remove newly created") || !strings.Contains(err.Error(), link) {
			t.Fatalf("error = %v, want refresh and rollback errors", err)
		}
		msg := decodeCatalogAddResult(t, out).Enable.NextActionMessage
		if !strings.Contains(msg, "incomplete or uncertain") || !strings.Contains(msg, fx.transferFile("fedora")) {
			t.Errorf("advice = %q", msg)
		}
		for _, bad := range badClaims {
			if strings.Contains(msg, bad) {
				t.Errorf("advice %q contains %q", msg, bad)
			}
		}
	})

	t.Run("companion transfer outside the snapshot is reported as uncertain", func(t *testing.T) {
		// enable installs every active transfer of the feature, but the add
		// snapshots only the generated one: the companion's staged image and
		// link survive the rollback, so the advice must not claim a clean one.
		fx := newCatalogCLIFixture(t)
		fx.addRepo(t, "fedora")
		if err := os.MkdirAll(fx.componentDir("fedora"), 0o755); err != nil {
			t.Fatal(err)
		}
		companion := fmt.Sprintf(`[Transfer]
Features=%[1]s
Verify=false

[Source]
Type=url-file
Path=%[2]s/%[1]s/
MatchPattern=%[1]s-@v.raw

[Target]
Type=regular-file
Path=%[3]s
MatchPattern=companion-@v.raw
CurrentSymlink=companion.raw
`, catalogTestSysext, fx.siteURL, fx.targetDir)
		if err := os.WriteFile(filepath.Join(fx.componentDir("fedora"), "companion.transfer"), []byte(companion), 0o644); err != nil {
			t.Fatal(err)
		}
		image := filepath.Join(fx.targetDir, "companion-"+catalogTestVersion+".raw")

		setCatalogCLIFlags(t, catalogCLIFlags{repo: "fedora", jsonOutput: true, runner: &sysext.MockRunner{RefreshErr: refreshErr}})
		out, err := runCatalogHandler(t, runCatalogAdd, "zoxide")
		if !errors.Is(err, refreshErr) {
			t.Fatalf("error = %v, want refresh failure", err)
		}
		msg := decodeCatalogAddResult(t, out).Enable.NextActionMessage
		for _, want := range []string{"incomplete or uncertain", "companion", "Do not assume"} {
			if !strings.Contains(msg, want) {
				t.Errorf("advice %q missing %q", msg, want)
			}
		}
		for _, bad := range append(badClaims, "were removed") {
			if strings.Contains(msg, bad) {
				t.Errorf("advice %q contains %q", msg, bad)
			}
		}
		if _, err := os.Stat(image); err != nil {
			t.Errorf("companion image should remain: %v", err)
		}
		if _, err := os.Stat(fx.image()); !os.IsNotExist(err) {
			t.Errorf("generated image left: %v", err)
		}
	})
}
