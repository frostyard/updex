package updex

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// disableLinkFixture is a host with the enabled feature a, whose transfer A has
// two staged images, is linked to the newer one and is merged.
func disableLinkFixture(t *testing.T) (f *reqFixture, link string) {
	t.Helper()
	f = newReqFixture(t)
	f.feature("a", true)
	f.transfer("A", []string{"a"}, nil)
	f.install("A", "2.0.0", "1.0.0", "2.0.0")
	f.merge("A", "2.0.0")
	return f, filepath.Join(f.linkDir, "A.raw")
}

// A plain disable removes the link that would merge the extension at the next
// boot, and nothing else. A second disable finds nothing to do.
func TestDisableFeature_RemovesOwnLink(t *testing.T) {
	f, link := disableLinkFixture(t)
	f.feature("other", true)
	f.transfer("O", []string{"other"}, nil)
	f.install("O", "2.0.0", "2.0.0")

	result, err := f.client.DisableFeature(t.Context(), "a", DisableFeatureOptions{DryRun: true})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if want := []string{link + " (would remove)"}; !slices.Equal(result.RemovedFiles, want) || !reflect.DeepEqual(result.Steps, FeatureSteps{}) {
		t.Errorf("dry run: RemovedFiles = %v, want %v; Steps = %+v", result.RemovedFiles, want, result.Steps)
	}
	if want := "Dry run complete. Would disable feature 'a' and remove 1 extension link(s)"; result.NextActionMessage != want {
		t.Errorf("dry run: NextActionMessage = %q, want %q", result.NextActionMessage, want)
	}
	if !f.linkExists("A") || !f.enabled("a") {
		t.Fatal("a dry run changed something")
	}

	result, err = f.client.DisableFeature(t.Context(), "a", DisableFeatureOptions{})
	if err != nil {
		t.Fatalf("DisableFeature: %v", err)
	}
	if want := []string{link}; !slices.Equal(result.RemovedFiles, want) || !slices.Equal(result.Steps.RemovedFiles, want) {
		t.Errorf("RemovedFiles = %v, Steps.RemovedFiles = %v, want %v", result.RemovedFiles, result.Steps.RemovedFiles, want)
	}
	if !strings.Contains(result.NextActionMessage, "Removed 1 extension link(s); what is merged stays merged until a restart") {
		t.Errorf("NextActionMessage = %q", result.NextActionMessage)
	}
	if f.linkExists("A") || f.enabled("a") {
		t.Error("a must be disabled and A unlinked")
	}
	if !f.staged("A", "1.0.0") || !f.staged("A", "2.0.0") || f.linked("O") != "O_2.0.0.raw" {
		t.Error("the images of A and the link of O must stay")
	}
	if f.runner.unmerges != 0 || f.runner.refreshes != 0 {
		t.Error("a plain disable must not unmerge or refresh")
	}

	result, err = f.client.DisableFeature(t.Context(), "a", DisableFeatureOptions{})
	if err != nil || len(result.RemovedFiles) != 0 || !strings.Contains(result.NextActionMessage, "No extension link was removed.") {
		t.Errorf("second disable = %+v, %v", result, err)
	}
}

// Older versions disabled a feature and left its link. Disabling it once more
// removes the link, also when it names an older staged image.
func TestDisableFeature_AlreadyDisabledRemovesLeftoverLink(t *testing.T) {
	f := newReqFixture(t)
	f.feature("a", true)
	f.transfer("A", []string{"a"}, nil)
	f.install("A", "1.0.0", "1.0.0", "2.0.0")
	// What the older versions did: only the setting.
	if err := os.Mkdir(filepath.Join(f.defDir, "a.feature.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(f.defDir, "a.feature.d", updexDropInName), "[Feature]\nEnabled=false\n")
	if f.enabled("a") {
		t.Fatal("a must be disabled before the test")
	}

	result, err := f.client.DisableFeature(t.Context(), "a", DisableFeatureOptions{})
	if err != nil || !result.Success || f.linkExists("A") {
		t.Errorf("DisableFeature = %+v, %v; link exists: %v", result, err, f.linkExists("A"))
	}
}

// Two staged files can have the same version when the transfer has more than one
// target pattern. A link to either one is updex's own.
func TestDisableFeature_RemovesLinkToEitherFileOfAVersion(t *testing.T) {
	for _, linked := range []string{"A_2.0.0.raw", "A-2.0.0.raw"} {
		t.Run(linked, func(t *testing.T) {
			f, link := disableLinkFixture(t)
			writeTestFile(t, filepath.Join(f.defDir, "A.transfer"), "[Transfer]\nFeatures=a\nVerify=false\n\n"+
				"[Source]\nType=url-file\nPath="+f.servers["A"].URL+"\nMatchPattern=A_@v.raw\n\n"+
				"[Target]\nPath="+f.targetDir+"\nMatchPattern=A_@v.raw A-@v.raw\n")
			writeTestFile(t, filepath.Join(f.targetDir, "A-2.0.0.raw"), "A image 2.0.0")
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(f.targetDir, linked), link); err != nil {
				t.Fatal(err)
			}

			result, err := f.client.DisableFeature(t.Context(), "a", DisableFeatureOptions{})
			if err != nil || f.linkExists("A") || !slices.Equal(result.RemovedFiles, []string{link}) {
				t.Errorf("DisableFeature = %+v, %v; want %s removed", result, err, link)
			}
		})
	}
}

// Whatever else is at the link's path is not known to be updex's: it stays, and
// a warning says so.
func TestDisableFeature_LeavesOtherLinks(t *testing.T) {
	symlink := func(target func(f *reqFixture) string) func(*testing.T, *reqFixture, string) {
		return func(t *testing.T, f *reqFixture, link string) {
			if err := os.Symlink(target(f), link); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, create := range map[string]func(t *testing.T, f *reqFixture, link string){
		"image elsewhere": symlink(func(f *reqFixture) string {
			path := filepath.Join(filepath.Dir(f.hierarchy), "A_2.0.0.raw")
			writeTestFile(f.t, path, "mine")
			return path
		}),
		"file that is not a version": symlink(func(f *reqFixture) string {
			writeTestFile(f.t, filepath.Join(f.targetDir, "mine.raw"), "mine")
			return filepath.Join(f.targetDir, "mine.raw")
		}),
		"image that is gone": symlink(func(f *reqFixture) string { return filepath.Join(f.targetDir, "A_9.0.0.raw") }),
		"directory named like an image": symlink(func(f *reqFixture) string {
			path := filepath.Join(f.targetDir, "A_3.0.0.raw")
			if err := os.Mkdir(path, 0o755); err != nil {
				f.t.Fatal(err)
			}
			return path
		}),
		"another spelling": symlink(func(f *reqFixture) string { return f.targetDir + "/./A_2.0.0.raw" }),
		"regular file":     func(t *testing.T, _ *reqFixture, link string) { writeTestFile(t, link, "mine") },
		"directory": func(t *testing.T, _ *reqFixture, link string) {
			if err := os.Mkdir(link, 0o755); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, link := disableLinkFixture(t)
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			create(t, f, link)

			result, err := f.client.DisableFeature(t.Context(), "a", DisableFeatureOptions{})
			if err != nil {
				t.Fatalf("DisableFeature: %v", err)
			}
			if !f.linkExists("A") || len(result.RemovedFiles) != 0 || f.enabled("a") {
				t.Errorf("result = %+v; want a disabled and %s untouched", result, link)
			}
			if !strings.Contains(f.out.String(), link+" stays") {
				t.Errorf("no warning about %s:\n%s", link, f.out)
			}
		})
	}
}

// With a relative Path=, updex writes a relative link target. It counts from the
// link's directory, not from the directory updex runs in.
func TestDisableFeature_RelativeTarget(t *testing.T) {
	for name, works := range map[string]bool{"working link": true, "dangling link": false} {
		t.Run(name, func(t *testing.T) {
			f := newReqFixture(t)
			imageRoot := f.linkDir
			if !works {
				imageRoot = t.TempDir()
			}
			f.targetDir = "images"
			f.feature("a", true)
			f.transfer("A", []string{"a"}, nil)
			t.Chdir(imageRoot)
			f.update(UpdateFeaturesOptions{NoRefresh: true})
			link := filepath.Join(f.linkDir, "A.raw")
			if target, err := os.Readlink(link); err != nil || target != "images/A_2.0.0.raw" {
				t.Fatalf("link target = %q, %v", target, err)
			}
			if _, err := os.Stat(link); (err == nil) != works {
				t.Fatalf("stat %s: %v, want a %s", link, err, name)
			}
			if works {
				t.Chdir(t.TempDir())
			}

			result, err := f.client.DisableFeature(t.Context(), "a", DisableFeatureOptions{})
			if err != nil {
				t.Fatalf("DisableFeature: %v", err)
			}
			if f.linkExists("A") == works || (len(result.RemovedFiles) == 1) != works {
				t.Errorf("link exists: %v, RemovedFiles = %v, want removed: %v", f.linkExists("A"), result.RemovedFiles, works)
			}
			if strings.Contains(f.out.String(), link+" stays") == works {
				t.Errorf("wrong output about %s:\n%s", link, f.out)
			}
		})
	}
}

// A transfer that another enabled feature activates, and one that only requires
// the feature, belong to another feature: their links stay.
func TestDisableFeature_LeavesLinksOfOtherFeatures(t *testing.T) {
	f := newReqFixture(t)
	f.feature("a", true)
	f.feature("b", true)
	f.transfer("S", []string{"a", "b"}, nil)
	f.install("S", "2.0.0", "2.0.0")
	f.transfer("R", []string{"b"}, []string{"a"})
	f.install("R", "2.0.0", "2.0.0")

	result, err := f.client.DisableFeature(t.Context(), "a", DisableFeatureOptions{})
	if err != nil {
		t.Fatalf("DisableFeature: %v", err)
	}
	if !f.linkExists("S") || !f.linkExists("R") || len(result.RemovedFiles) != 0 {
		t.Errorf("RemovedFiles = %v, want both links untouched", result.RemovedFiles)
	}
	if len(result.Kept) != 1 || result.Kept[0].Component != "S" {
		t.Errorf("Kept = %+v, want S", result.Kept)
	}
	if !strings.Contains(f.out.String(), "R only requires feature a") {
		t.Errorf("no warning about R:\n%s", f.out)
	}
}

// When updex cannot tell whose link it is, the setting is saved, the link stays
// and the disable fails.
func TestDisableFeature_LinkCheckFails(t *testing.T) {
	f, _ := disableLinkFixture(t)
	if err := os.RemoveAll(f.targetDir); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, f.targetDir, "not a directory")

	result, err := f.client.DisableFeature(t.Context(), "a", DisableFeatureOptions{})
	if err == nil || result.Success || result.Error != err.Error() || !slices.Equal(result.Steps.Failed, []string{StepUnlink}) {
		t.Errorf("DisableFeature = %+v, %v; want a failed unlink", result, err)
	}
	if f.enabled("a") || !f.linkExists("A") {
		t.Error("the setting must be saved and the link must stay")
	}
}

func TestDisableFeature_LinkRemovalFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	f, _ := disableLinkFixture(t)
	if err := os.Chmod(f.linkDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(f.linkDir, 0o755) })

	result, err := f.client.DisableFeature(t.Context(), "a", DisableFeatureOptions{})
	if err == nil || result.Success || len(result.RemovedFiles) != 0 || !slices.Equal(result.Steps.Failed, []string{StepUnlink}) {
		t.Errorf("DisableFeature = %+v, %v; want a failed unlink", result, err)
	}
}

// Enabling the feature again does not link by itself; the next update does,
// unless a rollback record still holds the feature.
func TestDisableFeature_UpdateLinksAgainAfterEnable(t *testing.T) {
	for _, held := range []bool{false, true} {
		f, _ := disableLinkFixture(t)
		if held {
			if _, err := f.client.RollbackFeature(t.Context(), "a", RollbackFeatureOptions{}); err != nil {
				t.Fatalf("RollbackFeature: %v", err)
			}
		}
		if _, err := f.client.DisableFeature(t.Context(), "a", DisableFeatureOptions{}); err != nil {
			t.Fatalf("DisableFeature: %v", err)
		}
		if _, err := f.client.EnableFeature(t.Context(), "a", EnableFeatureOptions{}); err != nil {
			t.Fatalf("EnableFeature: %v", err)
		}
		if f.linkExists("A") {
			t.Error("enable without Now must not link")
		}
		f.update(UpdateFeaturesOptions{NoRefresh: true})
		if f.linkExists("A") == held {
			t.Errorf("held %v: link exists after the update: %v", held, f.linkExists("A"))
		}
		if f.gets("A") != 0 {
			t.Error("the staged image must not be downloaded again")
		}
	}
}
