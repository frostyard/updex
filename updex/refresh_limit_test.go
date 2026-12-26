package updex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/frostyard/updex/v2/sysext"
)

func refreshLimitClient(t *testing.T, runner sysext.SysextRunner) *Client {
	t.Helper()
	return NewClient(ClientConfig{
		SysextRunner: runner,
		Paths: RuntimePaths{
			DefinitionRoots:   []string{t.TempDir()},
			LockPath:          filepath.Join(t.TempDir(), "lock"),
			LastRunPath:       filepath.Join(t.TempDir(), "last-run.json"),
			SysextLinkDir:     t.TempDir(),
			SysextHierarchies: []string{t.TempDir()},
			RunExtensionsDir:  t.TempDir(),
			RollbackDir:       t.TempDir(),
		},
	})
}

// TestUpdateFeatures_ContextStopsTheRefresh: the end of the context stops the
// systemd-sysext process of the refresh, and the operation lock is free after
// the call.
func TestUpdateFeatures_ContextStopsTheRefresh(t *testing.T) {
	bin := t.TempDir()
	started := filepath.Join(bin, "started")
	script := "#!/bin/sh\n[ \"$1\" = --version ] && { echo 'systemd 262 (262)'; exit; }\n: > '" + started + "'\nexec sleep 60\n"
	if err := os.WriteFile(filepath.Join(bin, "systemd-sysext"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	client := refreshLimitClient(t, nil)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	begin := time.Now()
	if _, err := client.UpdateFeatures(ctx, UpdateFeaturesOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("UpdateFeatures = %v, want context.Canceled", err)
	}
	if took := time.Since(begin); took > 30*time.Second {
		t.Errorf("UpdateFeatures took %v", took)
	}
	if _, err := client.UpdateFeatures(t.Context(), UpdateFeaturesOptions{NoRefresh: true}); err != nil {
		t.Errorf("the next update = %v", err)
	}
}

// TestUpdateFeatures_NoRefreshAfterTheContextEnded covers a runner that takes
// no context.
func TestUpdateFeatures_NoRefreshAfterTheContextEnded(t *testing.T) {
	runner := &sysext.MockRunner{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := refreshLimitClient(t, runner).UpdateFeatures(ctx, UpdateFeaturesOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("UpdateFeatures = %v, want context.Canceled", err)
	}
	if runner.RefreshCalled {
		t.Error("the refresh started after the end of the context")
	}
}
