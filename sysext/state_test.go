package sysext

import (
	"os"
	"path/filepath"
	"testing"
)

// CheckMergedState tells "nothing is merged" from "nobody can know".
func TestCheckMergedState(t *testing.T) {
	for content, wantErr := range map[string]bool{`{"extensions":{}}`: false, `{"extensions":`: true, "": true} {
		hierarchy := t.TempDir()
		if err := CheckMergedState([]string{hierarchy}); err != nil {
			t.Errorf("nothing merged: %v", err)
		}
		dir := filepath.Join(hierarchy, MergedStateDirName)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "origin"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := CheckMergedState([]string{t.TempDir(), hierarchy}); (err != nil) != wantErr {
			t.Errorf("%q: %v, want an error: %v", content, err, wantErr)
		}
	}
}
