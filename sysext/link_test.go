package sysext

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frostyard/updex/v2/config"
	"github.com/frostyard/updex/v2/internal/testutil"
)

// linkTransfer returns a transfer whose staging directory is stagingDir and
// whose images match myext_@v.raw. Tests mutate the fields they need.
func linkTransfer(stagingDir string) *config.Transfer {
	return &config.Transfer{
		Component: "myext",
		Target: config.TargetSection{
			Path:         stagingDir,
			MatchPattern: "myext_@v.raw",
		},
	}
}

func stageImages(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("image "+name), 0644); err != nil {
			t.Fatalf("failed to stage %s: %v", name, err)
		}
	}
}

func readLink(t *testing.T, path string) string {
	t.Helper()
	target, err := os.Readlink(path)
	if err != nil {
		t.Fatalf("expected %s to be a symlink: %v", path, err)
	}
	return target
}

// TestLinkToSysextAt covers the lifecycle of the /var/lib/extensions link:
// it is the gate that makes a staged image visible to `systemd-sysext
// refresh`, so every branch that could leave a stale link, hide a download,
// or clobber unexpected filesystem state is pinned here. All cases run
// rootless against temporary staging and sysext directories through the
// explicit-directory entry point, never the package-global SysextDir.
func TestLinkToSysextAt(t *testing.T) {
	tests := []struct {
		name string
		// staged files are written to the staging dir before linking.
		staged []string
		// setup runs after staging and may adjust the transfer, staging
		// dir, or sysext dir (e.g. pre-create a conflicting destination).
		setup func(t *testing.T, tr *config.Transfer, stagingDir, sysextDir string)
		// wantErr is a substring the error must contain; empty means the
		// call must succeed.
		wantErr string
		// wantTarget is the expected link target basename on success.
		wantTarget string
		// check runs after the call for extra assertions.
		check func(t *testing.T, stagingDir, sysextDir string)
		// sysextSubdir, when set, links into <sysextDir>/<sysextSubdir>
		// instead of sysextDir itself (after setup has run).
		sysextSubdir string
		// keepLinkOnErr exempts a case from the "a failed link leaves no
		// symlink" invariant because a pre-existing link is expected to
		// survive.
		keepLinkOnErr bool
	}{
		{
			name:       "selects the newest staged image by version, not directory order",
			staged:     []string{"myext_1.9.0.raw", "myext_1.10.0.raw", "myext_1.2.0.raw"},
			wantTarget: "myext_1.10.0.raw",
		},
		{
			name:   "creates the sysext directory when it does not exist yet",
			staged: []string{"myext_1.0.0.raw"},
			setup: func(t *testing.T, _ *config.Transfer, _, sysextDir string) {
				if err := os.RemoveAll(sysextDir); err != nil {
					t.Fatal(err)
				}
			},
			wantTarget: "myext_1.0.0.raw",
		},
		{
			name:   "replaces an existing symlink that points at an older image",
			staged: []string{"myext_1.0.0.raw", "myext_2.0.0.raw"},
			setup: func(t *testing.T, _ *config.Transfer, stagingDir, sysextDir string) {
				if err := os.Symlink(filepath.Join(stagingDir, "myext_1.0.0.raw"), filepath.Join(sysextDir, "myext.raw")); err != nil {
					t.Fatal(err)
				}
			},
			wantTarget: "myext_2.0.0.raw",
			check: func(t *testing.T, stagingDir, _ string) {
				// Replacing the link must not touch the image it pointed at.
				if _, err := os.Stat(filepath.Join(stagingDir, "myext_1.0.0.raw")); err != nil {
					t.Errorf("old image removed while replacing link: %v", err)
				}
			},
		},
		{
			name:   "replaces a dangling symlink",
			staged: []string{"myext_1.0.0.raw"},
			setup: func(t *testing.T, _ *config.Transfer, _, sysextDir string) {
				if err := os.Symlink("/nonexistent/myext_0.1.0.raw", filepath.Join(sysextDir, "myext.raw")); err != nil {
					t.Fatal(err)
				}
			},
			wantTarget: "myext_1.0.0.raw",
		},
		{
			name:   "replaces an existing regular file at the link path",
			staged: []string{"myext_1.0.0.raw"},
			setup: func(t *testing.T, _ *config.Transfer, _, sysextDir string) {
				if err := os.WriteFile(filepath.Join(sysextDir, "myext.raw"), []byte("a real file, not a link"), 0644); err != nil {
					t.Fatal(err)
				}
			},
			wantTarget: "myext_1.0.0.raw",
		},
		{
			name:   "ignores symlinks in the staging directory when choosing the image",
			staged: []string{"myext_1.0.0.raw"},
			setup: func(t *testing.T, _ *config.Transfer, stagingDir, _ string) {
				// A legacy CurrentSymlink named like a newer version must
				// not be selected as the link target.
				if err := os.Symlink("myext_1.0.0.raw", filepath.Join(stagingDir, "myext_9.9.9.raw")); err != nil {
					t.Fatal(err)
				}
			},
			wantTarget: "myext_1.0.0.raw",
		},
		{
			name:   "falls back to the sysext directory when Target.Path is empty",
			staged: nil,
			setup: func(t *testing.T, tr *config.Transfer, _, sysextDir string) {
				tr.Target.Path = ""
				stageImages(t, sysextDir, "myext_3.0.0.raw")
			},
			wantTarget: "myext_3.0.0.raw",
		},
		{
			name:   "rejects a transfer without a component",
			staged: []string{"myext_1.0.0.raw"},
			setup: func(_ *testing.T, tr *config.Transfer, _, _ string) {
				tr.Component = ""
			},
			wantErr: "cannot determine sysext link name",
		},
		{
			name:   "rejects a transfer without target patterns",
			staged: []string{"myext_1.0.0.raw"},
			setup: func(_ *testing.T, tr *config.Transfer, _, _ string) {
				tr.Target.MatchPattern = ""
			},
			wantErr: "cannot determine sysext link name",
		},
		{
			name:   "rejects a target pattern without a version placeholder",
			staged: []string{"myext_1.0.0.raw"},
			setup: func(_ *testing.T, tr *config.Transfer, _, _ string) {
				tr.Target.MatchPattern = "myext.raw"
			},
			wantErr: "invalid target pattern",
		},
		{
			name:    "rejects an empty staging directory",
			staged:  nil,
			wantErr: "no installed versions found for myext",
		},
		{
			name:    "rejects a staging directory with no matching images",
			staged:  []string{"other_1.0.0.raw", "myext.raw", "notes.txt"},
			wantErr: "no installed versions found for myext",
		},
		{
			name:   "rejects a missing staging directory",
			staged: nil,
			setup: func(t *testing.T, tr *config.Transfer, _, _ string) {
				tr.Target.Path = filepath.Join(t.TempDir(), "never-created")
			},
			wantErr: "no installed versions found for myext",
		},
		{
			name:   "fails when the sysext directory cannot be created",
			staged: []string{"myext_1.0.0.raw"},
			setup: func(t *testing.T, _ *config.Transfer, _, sysextDir string) {
				// Turn the sysext path into a child of a regular file so
				// MkdirAll fails with ENOTDIR regardless of privileges.
				if err := os.RemoveAll(sysextDir); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(sysextDir, []byte("not a directory"), 0644); err != nil {
					t.Fatal(err)
				}
			},
			sysextSubdir: "extensions",
			wantErr:      "failed to create sysext directory",
		},
		{
			name:   "fails and keeps the old link when it cannot be removed",
			staged: []string{"myext_1.0.0.raw", "myext_2.0.0.raw"},
			setup: func(t *testing.T, _ *config.Transfer, stagingDir, sysextDir string) {
				if os.Geteuid() == 0 {
					t.Skip("root bypasses directory write permissions")
				}
				old := filepath.Join(stagingDir, "myext_1.0.0.raw")
				if err := os.Symlink(old, filepath.Join(sysextDir, "myext.raw")); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(sysextDir, 0555); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(sysextDir, 0755) })
			},
			wantErr: "failed to replace existing",
			check: func(t *testing.T, stagingDir, sysextDir string) {
				want := filepath.Join(stagingDir, "myext_1.0.0.raw")
				if got := readLink(t, filepath.Join(sysextDir, "myext.raw")); got != want {
					t.Errorf("old link must survive a failed replacement, got %q", got)
				}
			},
			keepLinkOnErr: true,
		},
		{
			name:   "preserves a conflicting destination directory and returns an error",
			staged: []string{"myext_1.0.0.raw"},
			setup: func(t *testing.T, _ *config.Transfer, _, sysextDir string) {
				conflict := filepath.Join(sysextDir, "myext.raw")
				if err := os.MkdirAll(conflict, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(conflict, "keep-me"), []byte("operator data"), 0644); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "failed to create symlink",
			check: func(t *testing.T, _, sysextDir string) {
				conflict := filepath.Join(sysextDir, "myext.raw")
				info, err := os.Lstat(conflict)
				if err != nil || !info.IsDir() {
					t.Fatalf("conflicting directory must be preserved, got info=%v err=%v", info, err)
				}
				if _, err := os.Stat(filepath.Join(conflict, "keep-me")); err != nil {
					t.Errorf("contents of conflicting directory must be preserved: %v", err)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stagingDir := t.TempDir()
			sysextDir := t.TempDir()
			tr := linkTransfer(stagingDir)
			stageImages(t, stagingDir, tc.staged...)
			if tc.setup != nil {
				tc.setup(t, tr, stagingDir, sysextDir)
			}

			if tc.sysextSubdir != "" {
				sysextDir = filepath.Join(sysextDir, tc.sysextSubdir)
			}
			err := LinkToSysextAt(tr, sysextDir)

			linkPath := filepath.Join(sysextDir, "myext.raw")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("LinkToSysextAt() error = %v, want substring %q", err, tc.wantErr)
				}
				// A failed link must never leave a new symlink behind.
				if info, statErr := os.Lstat(linkPath); !tc.keepLinkOnErr && statErr == nil && info.Mode()&os.ModeSymlink != 0 {
					t.Errorf("failed LinkToSysextAt left a symlink at %s", linkPath)
				}
			} else {
				if err != nil {
					t.Fatalf("LinkToSysextAt() error = %v", err)
				}
				stagedDir := tr.Target.Path
				if stagedDir == "" {
					stagedDir = sysextDir
				}
				want := filepath.Join(stagedDir, tc.wantTarget)
				if got := readLink(t, linkPath); got != want {
					t.Errorf("link target = %q, want %q", got, want)
				}
				// The link must resolve to an existing regular file.
				if info, err := os.Stat(linkPath); err != nil || !info.Mode().IsRegular() {
					t.Errorf("link does not resolve to a regular file: info=%v err=%v", info, err)
				}
			}
			if tc.check != nil {
				tc.check(t, stagingDir, sysextDir)
			}
		})
	}
}

// TestLinkToSysextAt_Relink pins that linking twice as newer images land
// always moves the link forward and never accumulates extra entries in the
// sysext directory.
func TestLinkToSysextAt_Relink(t *testing.T) {
	stagingDir := t.TempDir()
	sysextDir := t.TempDir()
	tr := linkTransfer(stagingDir)

	stageImages(t, stagingDir, "myext_1.0.0.raw")
	if err := LinkToSysextAt(tr, sysextDir); err != nil {
		t.Fatalf("first link: %v", err)
	}
	if got := readLink(t, filepath.Join(sysextDir, "myext.raw")); filepath.Base(got) != "myext_1.0.0.raw" {
		t.Fatalf("first link target = %q", got)
	}

	stageImages(t, stagingDir, "myext_2.0.0.raw")
	if err := LinkToSysextAt(tr, sysextDir); err != nil {
		t.Fatalf("second link: %v", err)
	}
	if got := readLink(t, filepath.Join(sysextDir, "myext.raw")); filepath.Base(got) != "myext_2.0.0.raw" {
		t.Fatalf("second link target = %q", got)
	}

	entries, err := os.ReadDir(sysextDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "myext.raw" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("sysext dir should hold exactly the one link, got %v", names)
	}
}

// TestDefaultRunnerLinksAtExplicitDir pins that the production runner
// satisfies PathSysextRunner — the interface the SDK client type-asserts to
// route links into its captured SysextLinkDir — and that it delegates to
// LinkToSysextAt rather than the package-global directory.
func TestDefaultRunnerLinksAtExplicitDir(t *testing.T) {
	stagingDir := t.TempDir()
	sysextDir := t.TempDir()
	untouched := t.TempDir()
	oldSysextDir := SysextDir
	SysextDir = untouched
	t.Cleanup(func() { SysextDir = oldSysextDir })

	stageImages(t, stagingDir, "myext_1.0.0.raw")

	var runner SysextRunner = &DefaultRunner{}
	pathRunner, ok := runner.(PathSysextRunner)
	if !ok {
		t.Fatal("DefaultRunner must implement PathSysextRunner")
	}
	if err := pathRunner.LinkToSysextAt(linkTransfer(stagingDir), sysextDir); err != nil {
		t.Fatalf("LinkToSysextAt() error = %v", err)
	}
	if got := readLink(t, filepath.Join(sysextDir, "myext.raw")); filepath.Base(got) != "myext_1.0.0.raw" {
		t.Errorf("link target = %q", got)
	}
	if entries, _ := os.ReadDir(untouched); len(entries) != 0 {
		t.Errorf("package-global SysextDir must not be written when an explicit dir is given, got %d entries", len(entries))
	}
}

// TestLinkToSysextAt_AtomicReplace pins that the link is replaced by creating
// a temp symlink beside it and renaming over it: no temp file survives a
// success, and none survives an injected rename failure — where the old link
// must also stay exactly as it was. (The absence of a missing-link moment
// between the two states is rename(2)'s guarantee and not observable
// in-process; the leftovers and the surviving old link are.)
func TestLinkToSysextAt_AtomicReplace(t *testing.T) {
	stagingDir := t.TempDir()
	sysextDir := t.TempDir()
	tr := linkTransfer(stagingDir)
	linkPath := filepath.Join(sysextDir, "myext.raw")
	stageImages(t, stagingDir, "myext_1.0.0.raw", "myext_2.0.0.raw")

	old := filepath.Join(stagingDir, "myext_1.0.0.raw")
	if err := os.Symlink(old, linkPath); err != nil {
		t.Fatal(err)
	}

	// Injected failure: the temp symlink is created, rename refuses, the temp
	// is removed and the old link survives untouched.
	restore := renameLink
	renameLink = func(oldpath, newpath string) error {
		if _, err := os.Lstat(oldpath); err != nil {
			t.Errorf("rename called before the temp symlink %s existed: %v", oldpath, err)
		}
		return os.ErrPermission
	}
	err := LinkToSysextAt(tr, sysextDir)
	renameLink = restore
	if err == nil || !strings.Contains(err.Error(), "failed to replace existing") {
		t.Fatalf("LinkToSysextAt() with failing rename: error = %v, want 'failed to replace existing'", err)
	}
	if got := readLink(t, linkPath); got != old {
		t.Errorf("old link must survive a failed replacement, got %q", got)
	}
	assertOnly(t, sysextDir, "myext.raw")

	// Success: the link now points at the newest image and nothing else is
	// left in the directory.
	if err := LinkToSysextAt(tr, sysextDir); err != nil {
		t.Fatalf("LinkToSysextAt() = %v", err)
	}
	if got := readLink(t, linkPath); filepath.Base(got) != "myext_2.0.0.raw" {
		t.Errorf("link target = %q, want myext_2.0.0.raw", got)
	}
	assertOnly(t, sysextDir, "myext.raw")
}

func assertOnly(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != len(want) || strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("%s should hold exactly %v, got %v", dir, want, names)
	}
}

// TestLinkedVersionAt pins the read side of the /var/lib/extensions link: it
// reports the version the host actually merges, and reports nothing when the
// link is absent, not a symlink, dangling, or names an image this transfer
// does not own. CheckFeatures uses it so a second updater that advances the
// staging CurrentSymlink cannot make a stale link look up to date.
func TestLinkedVersionAt(t *testing.T) {
	tests := []struct {
		name string
		// patterns overrides the transfer's target match patterns.
		patterns []string
		// link creates the systemd-sysext link; nil leaves it absent.
		link    func(t *testing.T, stagingDir, linkPath string)
		want    string
		wantErr bool
	}{
		{
			name: "absent link",
		},
		{
			name: "regular file at the link path",
			link: func(t *testing.T, _, linkPath string) {
				if err := os.WriteFile(linkPath, []byte("not a link"), 0644); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "dangling link",
			link: func(t *testing.T, stagingDir, linkPath string) {
				symlink(t, filepath.Join(stagingDir, "myext_3.0.0.raw"), linkPath)
			},
		},
		{
			name: "foreign image name",
			link: func(t *testing.T, stagingDir, linkPath string) {
				symlink(t, filepath.Join(stagingDir, "other_1.0.0.raw"), linkPath)
			},
		},
		{
			name: "relative target",
			link: func(t *testing.T, stagingDir, linkPath string) {
				rel, err := filepath.Rel(filepath.Dir(linkPath), filepath.Join(stagingDir, "myext_1.0.0.raw"))
				if err != nil {
					t.Fatal(err)
				}
				symlink(t, rel, linkPath)
			},
			want: "1.0.0",
		},
		{
			name: "absolute target",
			link: func(t *testing.T, stagingDir, linkPath string) {
				symlink(t, filepath.Join(stagingDir, "myext_2.0.0.raw"), linkPath)
			},
			want: "2.0.0",
		},
		{
			name:     "compressed target name",
			patterns: []string{"myext_@v.raw.zst", "myext_@v.raw"},
			link: func(t *testing.T, stagingDir, linkPath string) {
				symlink(t, filepath.Join(stagingDir, "myext_1.0.0.raw.zst"), linkPath)
			},
			want: "1.0.0",
		},
		{
			name:     "unusable target pattern",
			patterns: []string{"myext-latest.raw"},
			wantErr:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stagingDir := t.TempDir()
			sysextDir := t.TempDir()
			stageImages(t, stagingDir,
				"myext_1.0.0.raw",
				"myext_2.0.0.raw",
				"myext_1.0.0.raw.zst",
				"other_1.0.0.raw",
			)

			tr := linkTransfer(stagingDir)
			if len(tc.patterns) > 0 {
				tr.Target.MatchPattern = ""
				tr.Target.MatchPatterns = tc.patterns
			}
			if tc.link != nil {
				tc.link(t, stagingDir, filepath.Join(sysextDir, "myext.raw"))
			}

			got, err := LinkedVersionAt(tr, sysextDir)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("LinkedVersionAt() = %q, want an error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("LinkedVersionAt() error = %v", err)
			}
			if got != tc.want {
				t.Errorf("LinkedVersionAt() = %q, want %q", got, tc.want)
			}
		})
	}
}

// symlink creates a symlink at linkPath, failing the test on error.
func symlink(t *testing.T, target, linkPath string) {
	t.Helper()
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatalf("symlink %s -> %s: %v", linkPath, target, err)
	}
}

// TestLinkVersionAt links exactly the requested version, replaces an existing
// link atomically, and changes nothing when the version is not staged.
func TestLinkVersionAt(t *testing.T) {
	staging, linkDir := t.TempDir(), t.TempDir()
	stageImages(t, staging, "myext_1.0.0.raw", "myext_2.0.0.raw", "myext_3.0.0.raw")
	tr := linkTransfer(staging)
	link := filepath.Join(linkDir, "myext.raw")

	// No existing link: the older version is linked, not the newest.
	if err := LinkVersionAt(tr, linkDir, "2.0.0"); err != nil {
		t.Fatalf("LinkVersionAt(2.0.0): %v", err)
	}
	if got, want := readLink(t, link), filepath.Join(staging, "myext_2.0.0.raw"); got != want {
		t.Errorf("link = %s, want %s", got, want)
	}

	// Replacing an existing link.
	if err := LinkVersionAt(tr, linkDir, "1.0.0"); err != nil {
		t.Fatalf("LinkVersionAt(1.0.0): %v", err)
	}
	if got, want := readLink(t, link), filepath.Join(staging, "myext_1.0.0.raw"); got != want {
		t.Errorf("link = %s, want %s", got, want)
	}

	// A version that is not staged changes nothing.
	err := LinkVersionAt(tr, linkDir, "9.9.9")
	if err == nil || !strings.Contains(err.Error(), "version 9.9.9 of myext is not on disk") {
		t.Fatalf("error = %v", err)
	}
	if got, want := readLink(t, link), filepath.Join(staging, "myext_1.0.0.raw"); got != want {
		t.Errorf("a failed LinkVersionAt moved the link to %s", got)
	}

	// No temp symlink is left behind.
	entries, _ := os.ReadDir(linkDir)
	if len(entries) != 1 {
		t.Errorf("link dir holds %d entries, want 1", len(entries))
	}

	// A transfer with no link name is refused.
	if err := LinkVersionAt(&config.Transfer{}, linkDir, "1.0.0"); err == nil {
		t.Error("a transfer with no component must be refused")
	}
}

func TestStagedVersionsAt(t *testing.T) {
	staging := t.TempDir()
	stageImages(t, staging, "myext_1.0.0.raw", "myext_10.0.0.raw", "myext_2.0.0.raw", "other_1.raw")
	// A symlink in the staging directory is not a staged image.
	if err := os.Symlink("myext_1.0.0.raw", filepath.Join(staging, "myext_3.0.0.raw")); err != nil {
		t.Fatal(err)
	}

	got, err := StagedVersionsAt(linkTransfer(staging), staging)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"10.0.0", "2.0.0", "1.0.0"}; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("StagedVersionsAt = %v, want %v (newest first)", got, want)
	}

	if got, err := StagedVersionsAt(linkTransfer(filepath.Join(staging, "absent")), staging); err != nil || got != nil {
		t.Errorf("absent dir = %v, %v; want nil, nil", got, err)
	}
}

// DefaultRunner and MockRunner can link a given version.
func TestRunnersLinkVersion(t *testing.T) {
	var _ VersionSysextRunner = &DefaultRunner{}
	m := &MockRunner{}
	if err := m.LinkVersionAt(linkTransfer(t.TempDir()), t.TempDir(), "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if len(m.LinkVersionAtCalls) != 1 || m.LinkVersionAtCalls[0] != "1.0.0" {
		t.Errorf("calls = %v", m.LinkVersionAtCalls)
	}

	staging, linkDir := t.TempDir(), t.TempDir()
	stageImages(t, staging, "myext_1.0.0.raw", "myext_2.0.0.raw")
	if err := (&DefaultRunner{}).LinkVersionAt(linkTransfer(staging), linkDir, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if got, want := readLink(t, filepath.Join(linkDir, "myext.raw")), filepath.Join(staging, "myext_1.0.0.raw"); got != want {
		t.Errorf("link = %s, want %s", got, want)
	}
}

// TestLinkToSysextAtCreatesSysextDirectoryWithDocumentedMode pins the mode of
// the sysext directory the link path creates (/var/lib/extensions in
// production) at 0755, whatever the process umask is: a read-only command run
// by another user must be able to list it after a root-privileged run under a
// stricter umask (issue #524, follow-up of PR #525).
func TestLinkToSysextAtCreatesSysextDirectoryWithDocumentedMode(t *testing.T) {
	for _, tc := range []struct {
		name string
		mask int
	}{
		{name: "umask 0022", mask: 0o022},
		{name: "umask 0077", mask: 0o077},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testutil.Umask(t, tc.mask)
			stagingDir := t.TempDir()
			stageImages(t, stagingDir, "myext_1.0.0.raw")
			// The sysext directory does not exist yet, as systemd-sysext's
			// default directory may not on a fresh host.
			sysextDir := filepath.Join(t.TempDir(), "extensions")

			if err := LinkToSysextAt(linkTransfer(stagingDir), sysextDir); err != nil {
				t.Fatalf("LinkToSysextAt() error = %v", err)
			}
			info, err := os.Lstat(sysextDir)
			if err != nil {
				t.Fatalf("Lstat(%s) error = %v", sysextDir, err)
			}
			if !info.IsDir() || info.Mode().Perm() != 0o755 {
				t.Errorf("%s mode = %v, want a 0755 directory", sysextDir, info.Mode())
			}
			if got := readLink(t, filepath.Join(sysextDir, "myext.raw")); filepath.Base(got) != "myext_1.0.0.raw" {
				t.Errorf("link target = %q, want myext_1.0.0.raw", got)
			}
		})
	}
}

func TestLinkImageAtDoesNotSubstituteAnotherImage(t *testing.T) {
	staging, linkDir := t.TempDir(), t.TempDir()
	stageImages(t, staging, "myext_1.0.0.raw", "myext_3.0.0.raw")
	transfer := linkTransfer(staging)
	link := filepath.Join(linkDir, "myext.raw")
	current := filepath.Join(staging, "myext_1.0.0.raw")
	if err := LinkImageAt(transfer, linkDir, current); err != nil {
		t.Fatal(err)
	}

	missing := filepath.Join(staging, "myext_2.0.0.raw")
	if err := LinkImageAt(transfer, linkDir, missing); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing selected image: got %v, want not-exist error", err)
	}
	if err := os.Mkdir(missing, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := LinkImageAt(transfer, linkDir, missing); err == nil {
		t.Error("selected path is not a regular file, want an error")
	}
	if got := readLink(t, link); got != current {
		t.Errorf("link = %s, want unchanged %s", got, current)
	}
}
