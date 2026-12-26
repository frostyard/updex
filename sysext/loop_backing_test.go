package sysext

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func writeLoopBacking(t *testing.T, root, device, path string) {
	t.Helper()
	dir := filepath.Join(root, device, "loop")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "backing_file"), []byte(path+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestVacuumNamesOnlyLoopBackings(t *testing.T) {
	for _, tt := range []struct {
		name  string
		paths []string
		kept  []string
	}{
		{"prefix and file identity", []string{"/lib/extensions.d/foo_1.0_14_x86-64.raw", "alias"}, []string{"7.0", "6.0", "5.0", "2.0", "1.0"}},
		{"unrelated readable loop", []string{"/unrelated.raw"}, []string{"7.0", "6.0", "5.0"}},
		{"no readable backing path", nil, []string{"7.0", "6.0", "5.0", "3.0"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir, links, hierarchy, sysBlock := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
			writeImages(t, dir, "foo_1.0_14_x86-64.raw", "foo_2.0_14_x86-64.raw", "foo_3.0_14_x86-64.raw", "foo_4.0_14_x86-64.raw", "foo_5.0_14_x86-64.raw", "foo_6.0_14_x86-64.raw", "foo_7.0_14_x86-64.raw")
			writeMergedStateFile(t, hierarchy, "extensions", "foo\n")
			if err := os.Symlink(filepath.Join(dir, "foo_5.0_14_x86-64.raw"), filepath.Join(links, "foo.raw")); err != nil {
				t.Fatal(err)
			}
			// An alias with a different name resolves to the same inode.
			alias := filepath.Join(links, "merge-time-target.raw")
			if err := os.Link(filepath.Join(dir, "foo_2.0_14_x86-64.raw"), alias); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(sysBlock, "loop0", "loop", "backing_file"), 0o755); err != nil {
				t.Fatal(err) // an unreadable attribute (a directory), even as root
			}
			for i, path := range tt.paths {
				if path == "alias" {
					path = alias
				}
				writeLoopBacking(t, sysBlock, []string{"loop1", "loop2"}[i], path)
			}
			tr := suiteTransfer(dir, "14")
			paths := VacuumPaths{LinkDir: links, Hierarchies: []string{hierarchy}, SysBlockDir: sysBlock, PreviousLinkTarget: "foo_3.0_14_x86-64.raw"}
			plan, err := PlanVacuumWithReport(tr, "", paths)
			if err != nil || !slices.Equal(plan.Kept, tt.kept) || len(listDir(t, dir)) != 7 {
				t.Fatalf("plan = %+v, %v; want kept %v without deleting", plan, err, tt.kept)
			}
			report, err := VacuumWithReport(tr, paths)
			if err != nil || !slices.Equal(report.Kept, tt.kept) || !slices.Equal(report.Removed, plan.Removed) || len(listDir(t, dir)) != len(tt.kept) {
				t.Fatalf("vacuum = %+v, %v; want kept %v and plan removals %v", report, err, tt.kept, plan.Removed)
			}
		})
	}
}
