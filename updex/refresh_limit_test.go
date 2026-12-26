package updex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/frostyard/updex/v2/imagecompat"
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

// endsWhen is a context whose deadline passes when the condition holds, so a
// test can end it between two steps of an install.
type endsWhen struct {
	context.Context
	ended func() bool
}

func (c endsWhen) Err() error {
	if c.ended() {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}

// TestUpdateFeatures_NothingChangesAfterTheDeadline ends the context after
// each step of an install that would otherwise go on: a feature that is rolled
// back from 3.0.0 to 2.0.0 gets 4.0.0.
func TestUpdateFeatures_NothingChangesAfterTheDeadline(t *testing.T) {
	old := map[string]string{"alpha": "2.0.0", "beta": "2.0.0"}
	tests := []struct {
		name  string
		ended func(f *rollbackFixture) bool
		// linked reports that every link had moved before the deadline.
		linked bool
		// staged are the images of alpha afterwards, by default all four.
		staged []string
	}{
		{name: "after the source delivered the image", staged: []string{"1.0.0", "2.0.0", "3.0.0"}, ended: func(f *rollbackFixture) bool {
			return f.gets() > 0
		}},
		{name: "before the links", ended: func(f *rollbackFixture) bool {
			return f.staged("alpha", "4.0.0") && f.staged("beta", "4.0.0")
		}},
		{name: "between two links", ended: func(f *rollbackFixture) bool {
			return f.linkTarget("alpha") == "alpha_4.0.0.raw"
		}},
		{name: "after the links", linked: true, ended: func(f *rollbackFixture) bool {
			return f.linkTarget("beta") == "beta_4.0.0.raw"
		}},
		{name: "during the vacuum", linked: true, staged: []string{"1.0.0", "3.0.0", "4.0.0"}, ended: func(f *rollbackFixture) bool {
			return !f.staged("alpha", "2.0.0")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newHeldFixture(t, "alpha", "beta")
			f.servers["alpha"].publish("4.0.0")
			f.servers["beta"].publish("4.0.0")
			record := f.readRecord()
			ended := false
			ctx := endsWhen{t.Context(), func() bool {
				ended = ended || tt.ended(f)
				return ended
			}}

			results, err := f.client.UpdateFeatures(ctx, UpdateFeaturesOptions{})
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrSourcesUnreachable) {
				t.Errorf("UpdateFeatures = %v, want context.DeadlineExceeded", err)
			}
			want := old
			if tt.linked {
				want = map[string]string{"alpha": "4.0.0", "beta": "4.0.0"}
			}
			f.wantLinks(want)
			staged := tt.staged
			if staged == nil {
				staged = []string{"1.0.0", "2.0.0", "3.0.0", "4.0.0"}
			}
			if got := f.stagedVersions("alpha"); !slices.Equal(got, staged) {
				t.Errorf("staged = %v, want %v", got, staged)
			}
			if got := f.readRecord(); !reflect.DeepEqual(got, record) {
				t.Errorf("rollback record = %+v, want %+v", got, record)
			}
			if f.runner.refreshes != 0 {
				t.Error("the refresh ran after the deadline")
			}
			// A stop is not a source that does not answer.
			for component, result := range resultsByComponent(t, results) {
				if result.Installed != tt.linked || (result.ErrorClass != "" && result.ErrorClass != "other") {
					t.Errorf("%s = %+v (class %q)", component, result, result.ErrorClass)
				}
			}
			if entries, err := filepath.Glob(filepath.Join(f.linkDir, ".*")); err != nil || len(entries) != 0 {
				t.Errorf("left in the link directory: %v (%v)", entries, err)
			}
		})
	}
}

// TestDeleteFinishedRollbackRecords_AsksTheDeadlineLast: reading the links can
// outlast the deadline, so the context is asked only after it.
func TestDeleteFinishedRollbackRecords_AsksTheDeadlineLast(t *testing.T) {
	for _, overtaken := range []bool{false, true} {
		f := newHeldFixture(t, "alpha")
		if overtaken {
			f.setup("alpha", "4.0.0", "4.0.0")
		}
		_, transfers, err := f.client.loadDomain("")
		if err != nil {
			t.Fatal(err)
		}
		holds := f.client.collectRollbackHolds(transfers)
		if len(holds.records) != 1 {
			t.Fatalf("records = %v", holds.records)
		}
		record := f.readRecord()
		asked := false
		ctx := endsWhen{t.Context(), func() bool {
			asked = true
			return true
		}}
		f.client.deleteFinishedRollbackRecords(ctx, "grp", transfers, transfers, holds)
		if asked != overtaken {
			t.Errorf("overtaken %v: the context was asked: %v", overtaken, asked)
		}
		if got := f.readRecord(); !reflect.DeepEqual(got, record) {
			t.Errorf("overtaken %v: record = %+v, want %+v", overtaken, got, record)
		}
	}
}

// stoppedErofsDump is a dump.erofs that the end of the context stops.
type stoppedErofsDump struct {
	fakeErofsDump
	stopped bool
}

func (f *stoppedErofsDump) ReadFile(context.Context, string, int64, string, int) ([]byte, error) {
	f.stopped = true
	return nil, fmt.Errorf("%w: dump.erofs stopped: %w", imagecompat.ErrUnreadableRelease, context.DeadlineExceeded)
}

// TestUpdateFeatures_DeadlineInAnImageCheck: a check that the deadline stops
// is a failed run, not a skipped refresh, and not a failure of the source.
func TestUpdateFeatures_DeadlineInAnImageCheck(t *testing.T) {
	for _, before := range []string{"link", "refresh"} {
		t.Run("before the "+before, func(t *testing.T) {
			image := compressedSysextImage(t, "tool", "20260101000000")
			h := newMinImageHost(t, bootcNotInstalled(), osRelease20261001,
				minComp{name: "tool", feature: "toolfeature", versions: map[string][]byte{newVersion: image}})
			runner := &stoppedErofsDump{fakeErofsDump: fakeErofsDump{files: map[string]string{"extension-release.tool": ""}}}
			cfg := h.client.config
			cfg.ErofsDumpRunner = runner
			cfg.Paths.LastRunPath = filepath.Join(t.TempDir(), "last-run.json")
			h.client = NewClient(cfg)
			// A linked image that is not merged is read only before the refresh.
			wantOutcome, wantClass := outcomeCurrent, ""
			if before == "link" {
				wantOutcome, wantClass = outcomeFailed, "other"
			} else {
				h.preinstallImage("tool", newVersion, image, true)
			}

			ctx := endsWhen{t.Context(), func() bool { return runner.stopped }}
			results, err := h.client.UpdateFeatures(ctx, UpdateFeaturesOptions{})
			if !runner.stopped || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrSourcesUnreachable) {
				t.Errorf("UpdateFeatures = %v (image read: %v), want context.DeadlineExceeded", err, runner.stopped)
			}
			if len(results) != 1 || results[0].RefreshSkipped != "" || results[0].Results[0].ErrorClass != wantClass {
				t.Errorf("results = %+v, want the class %q", results, wantClass)
			}
			if h.runner.refreshes != 0 {
				t.Error("the refresh ran after the deadline")
			}
			rec, _ := readLastRun(t, cfg.Paths.LastRunPath)
			if rec.Outcome != runFailed || rec.Refresh != refreshFailed {
				t.Errorf("last run = %s, refresh %s", rec.Outcome, rec.Refresh)
			}
			if f := rec.Features[0]; f.Outcome != wantOutcome || f.ErrorClass != wantClass {
				t.Errorf("feature = %+v, want %s %q", f, wantOutcome, wantClass)
			}
		})
	}
}

// TestUpdateFeatures_DeadlineInTheLastStep: a runner without a context can
// outlast the deadline and still succeed.
func TestUpdateFeatures_DeadlineInTheLastStep(t *testing.T) {
	runner := &sysext.MockRunner{}
	client := refreshLimitClient(t, runner)
	ctx := endsWhen{t.Context(), func() bool { return runner.RefreshCalled }}
	if _, err := client.UpdateFeatures(ctx, UpdateFeaturesOptions{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("UpdateFeatures = %v, want context.DeadlineExceeded", err)
	}
	if rec, _ := readLastRun(t, client.config.Paths.LastRunPath); rec.Outcome != runFailed || rec.Refresh != refreshDone {
		t.Errorf("last run = %s, refresh %s", rec.Outcome, rec.Refresh)
	}
}

// TestStageTransfer_LegacySymlinkStaysAfterTheDeadline: with a cached manifest
// no request notices the end of the context.
func TestStageTransfer_LegacySymlinkStaysAfterTheDeadline(t *testing.T) {
	f := newRollbackFixture(t, "alpha")
	_, transfers, err := f.client.loadDomain("")
	if err != nil {
		t.Fatal(err)
	}
	transfer := transfers[0]
	transfer.Target.CurrentSymlink = "alpha.raw"
	legacy := filepath.Join(f.targetDir, "alpha.raw")
	if err := os.Symlink("alpha_1.0.0.raw", legacy); err != nil {
		t.Fatal(err)
	}
	_, m, _, err := f.client.getAvailableVersions(t.Context(), transfer, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.client.stageTransfer(ctx, transfer, installTransferOptions{CachedManifest: m}); !errors.Is(err, context.Canceled) {
		t.Errorf("stageTransfer = %v, want context.Canceled", err)
	}
	if _, err := os.Lstat(legacy); err != nil {
		t.Errorf("the legacy symlink is gone: %v", err)
	}
}
