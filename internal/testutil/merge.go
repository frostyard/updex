package testutil

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// MergeLinks records what is in the link directory links as merged in
// hierarchy, as "systemd-sysext refresh" does: a link to an image by the path
// of the image, and a link without a target not at all.
func MergeLinks(t *testing.T, links, hierarchy string) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(links, "*.raw"))
	if err != nil {
		t.Fatal(err)
	}
	type extension struct {
		Path string `json:"path"`
	}
	extensions := map[string]extension{}
	for _, path := range paths {
		if target, err := filepath.EvalSymlinks(path); err == nil {
			extensions[strings.TrimSuffix(filepath.Base(path), ".raw")] = extension{Path: target}
		}
	}
	data, err := json.Marshal(map[string]any{"extensions": extensions})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(hierarchy, ".systemd-sysext")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "origin"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// Unmerge removes the merged state from hierarchy.
func Unmerge(t *testing.T, hierarchy string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(hierarchy, ".systemd-sysext")); err != nil {
		t.Fatal(err)
	}
}
