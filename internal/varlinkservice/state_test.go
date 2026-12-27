package varlinkservice

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/frostyard/updex/v2/internal/testutil"
	"github.com/frostyard/updex/v2/updex"
)

// component adds a second extension to the feature a.
func (h *limitHost) component(name string, image []byte) {
	h.t.Helper()
	h.feature(name, image, sendImage(image))
	path := filepath.Join(h.definitions, name+".transfer")
	transfer, err := os.ReadFile(path)
	if err != nil {
		h.t.Fatal(err)
	}
	h.write(path, strings.Replace(string(transfer), "Features="+name, "Features=a", 1))
	if err := os.Remove(filepath.Join(h.definitions, name+".feature")); err != nil {
		h.t.Fatal(err)
	}
}

// protect makes a directory read-only, or with 0 unreadable.
func (h *limitHost) protect(dir string, mode os.FileMode) {
	h.t.Helper()
	if os.Getuid() == 0 {
		h.t.Skip("root may write and read everything")
	}
	if err := os.Chmod(dir, mode); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

func wantState(t *testing.T, result updex.FeatureActionResult, want updex.FeatureState) {
	t.Helper()
	if result.State == nil || !reflect.DeepEqual(*result.State, want) {
		t.Errorf("state = %+v, want %+v", result.State, want)
	}
}

func wantTexts(t *testing.T, text string, parts, never []string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("%q is missing in:\n%s", part, text)
		}
	}
	for _, part := range never {
		if strings.Contains(text, part) {
			t.Errorf("%q is in:\n%s", part, text)
		}
	}
}

// Enabling and disabling only the setting installs nothing, so the reply must
// not say that an extension is there.
func TestSettingOnlyChangesClaimNoExtension(t *testing.T) {
	h := newLimitHost(t, "", "")
	h.feature("a", plainImage, sendImage(plainImage))
	h.write(filepath.Join(h.definitions, "a.feature"), "[Feature]\nEnabled=false\n")
	nothing := []updex.ExtensionState{{Component: "a", Link: "none", Images: []string{}}}
	for _, step := range []struct{ method, setting string }{{"EnableFeature", "enabled"}, {"DisableFeature", "disabled"}} {
		name, reply, raw, journal := h.change(step.method, "")
		if name != "" {
			t.Fatalf("%s: %s %s", step.method, name, raw)
		}
		wantState(t, reply.Result, updex.FeatureState{Setting: step.setting, Extensions: nothing})
		for _, text := range []string{reply.Result.NextActionMessage, journal} {
			wantTexts(t, text, []string{"Feature 'a' " + step.setting + ". On this system now: a: not merged, not linked, no image on disk."}, []string{"stay", "--now"})
		}
	}
}

// One image of the feature needs a newer base image, so neither is linked. The
// reply names both, and does not call them merged when the refresh of the other
// extensions ends without their accounts.
func TestImagesThatWaitForTheBaseImage(t *testing.T) {
	for _, test := range []struct{ name, sysusers, wantName, wantMessage string }{
		{name: "refresh succeeds"},
		{"activation fails", "exit 1", errFeatureActivationIncomplete, textChangeActivation},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newLimitHost(t, "", test.sysusers)
			h.feature("a", plainImage, sendImage(plainImage))
			h.write(filepath.Join(h.definitions, "a.feature"), "[Feature]\nEnabled=false\n")
			h.component("b", testutil.SysextImage(t, "b", "ID=_any\nSYSEXT_ID=b\nUPDEX_MIN_IMAGE_VERSION=20270101000000\n"))

			name, reply, raw, _ := h.change("EnableFeature", `,"now":true`)
			if name != test.wantName || reply.Message != test.wantMessage {
				t.Fatalf("reply = %s %s", name, raw)
			}
			wantState(t, reply.Result, updex.FeatureState{Setting: "enabled", Extensions: []updex.ExtensionState{
				{Component: "a", Link: "none", Images: []string{"a_1.raw"}},
				{Component: "b", Link: "none", Images: []string{"b_1.raw"}},
			}})
			if got := reply.Result.NotLinked; len(got) != 2 || !strings.HasPrefix(got[0], "a of feature a waits: b ") || !strings.HasPrefix(got[1], "b of feature a needs image >= 20270101000000") {
				t.Errorf("not_linked = %q, want both images", got)
			}
			if len(reply.Result.LinkedFiles) != 0 || len(reply.Result.DownloadedFiles) != 2 {
				t.Errorf("downloaded %v, linked %v", reply.Result.DownloadedFiles, reply.Result.LinkedFiles)
			}
			wantTexts(t, reply.Message+reply.Result.NextActionMessage,
				[]string{"a: not merged, not linked, on disk: a_1.raw", "b: not merged, not linked, on disk: b_1.raw"},
				[]string{"extensions were merged", "and merged"})
		})
	}
}

// When neither the link nor the image can be removed, the reply names both, and
// says that the extension can come back.
func TestDisableThatRemovesNothing(t *testing.T) {
	h := newLimitHost(t, "", "")
	h.feature("a", plainImage, sendImage(plainImage))
	h.install(true)
	h.protect(h.links, 0o555)
	h.protect(h.images, 0o555)
	name, reply, raw, journal := h.change("DisableFeature", `,"now":true,"force":true`)
	if name != errFeatureChangeFailed || reply.Message != textRemoveNoRefresh || !h.linked("a") {
		t.Errorf("reply = %s %s", name, raw)
	}
	wantState(t, reply.Result, updex.FeatureState{Setting: "disabled", Extensions: []updex.ExtensionState{
		{Component: "a", Link: "image", LinkedVersion: "1", Images: []string{"a_1.raw"}},
	}})
	if len(reply.Result.RemovedFiles) != 0 || !reply.Result.RebootRequired || !reply.Result.Unmerged {
		t.Errorf("result = %+v", reply.Result)
	}
	for _, text := range []string{reply.Result.NextActionMessage, journal} {
		wantTexts(t, text, []string{"version 1 linked, on disk: a_1.raw", "The link of a was not removed", "may load the extension again, also after a reboot"}, nil)
	}
	wantTexts(t, reply.Message, []string{"may become active again after a restart"}, nil)
	wantTexts(t, journal, []string{"failed to unlink a", "failed to remove files for a"}, nil)
}

// The journal does not say that a feature has a state that something overrides.
func TestJournalOfAnOverriddenSetting(t *testing.T) {
	for method, now := range map[string]string{"EnableFeature": "false", "DisableFeature": "true"} {
		h := newLimitHost(t, "", "")
		h.feature("a", plainImage, sendImage(plainImage))
		h.override(now)
		_, reply, _, journal := h.change(method, "")
		is, not := "disabled", "enabled"
		if now == "true" {
			is, not = not, is
		}
		if reply.Result.State == nil || reply.Result.State.Setting != is {
			t.Errorf("%s: state = %+v, want %s", method, reply.Result.State, is)
		}
		wantTexts(t, journal, []string{`The setting of "a" was saved, but not everything was done: `, "Feature 'a' is still " + is}, []string{`"a" is ` + not, "'a' " + not})
	}
}

// What cannot be read is not claimed, neither that it is there nor that it is
// not.
func TestWhatCannotBeReadIsNotClaimed(t *testing.T) {
	const enabled = "Feature 'a' enabled. On this system now: a: "
	for _, test := range []struct {
		name, options, refresh string
		prepare                func(h *limitHost)
		wantName, wantMessage  string
		want                   updex.FeatureState
		wantText               string
	}{
		{
			name:     "links",
			prepare:  func(h *limitHost) { h.protect(h.links, 0) },
			want:     updex.FeatureState{Setting: "enabled", Extensions: []updex.ExtensionState{{Component: "a", RunningVersion: "1", Images: []string{"a_1.raw"}, Unconfirmed: []string{"link"}}}},
			wantText: enabled + "version 1 merged, could not confirm its link, on disk: a_1.raw.",
		},
		{
			name:     "images",
			prepare:  func(h *limitHost) { h.protect(h.images, 0o111) },
			want:     updex.FeatureState{Setting: "enabled", Extensions: []updex.ExtensionState{{Component: "a", RunningVersion: "1", Link: "image", LinkedVersion: "1", Images: []string{}, Unconfirmed: []string{"images"}}}},
			wantText: enabled + "version 1 merged, version 1 linked, could not confirm its images on disk.",
		},
		{
			name: "merged state",
			prepare: func(h *limitHost) {
				h.write(filepath.Join(h.merged, ".systemd-sysext", "origin"), "{")
			},
			want:     updex.FeatureState{Setting: "enabled", Extensions: []updex.ExtensionState{{Component: "a", Link: "image", LinkedVersion: "1", Images: []string{"a_1.raw"}, Unconfirmed: []string{"running_version"}}}},
			wantText: enabled + "could not confirm whether it is merged, version 1 linked, on disk: a_1.raw.",
		},
		{
			// The setting is overridden while the refresh runs: the installation
			// is done, and the reply must not deny it.
			name: "setting that changes later", options: `,"now":true`,
			refresh:  `printf '[Feature]\nEnabled=false\n' > DEFINITIONS/a.feature.d/99-admin.conf`,
			prepare:  func(*limitHost) {},
			wantName: errFeatureChangeFailed, wantMessage: textOverridden,
			want:     updex.FeatureState{Setting: "disabled", Extensions: []updex.ExtensionState{{Component: "a", RunningVersion: "1", Link: "image", LinkedVersion: "1", Images: []string{"a_1.raw"}}}},
			wantText: "Feature 'a' is still disabled: ",
		},
		{
			name: "setting", options: `,"now":true`,
			refresh:  `chmod 0 DEFINITIONS/a.feature`,
			prepare:  func(h *limitHost) { h.protect(h.definitions, 0o755) }, // not as root
			wantName: errFeatureChangeFailed, wantMessage: textNotConfirmed,
			want:     updex.FeatureState{Setting: "unknown", Extensions: []updex.ExtensionState{{Component: "a", RunningVersion: "1", Link: "image", LinkedVersion: "1", Images: []string{"a_1.raw"}}}},
			wantText: "could not confirm that this is in effect",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newLimitHost(t, "", "")
			if test.refresh != "" {
				h.script("systemd-sysext", strings.ReplaceAll(test.refresh, "DEFINITIONS", h.definitions)+"\n"+h.mergeCode())
			}
			h.feature("a", plainImage, sendImage(plainImage))
			h.write(filepath.Join(h.definitions, "a.feature"), "[Feature]\nEnabled=false\n")
			h.install(true)
			test.prepare(h)
			name, reply, raw, _ := h.change("EnableFeature", test.options)
			if name != test.wantName || reply.Message != test.wantMessage {
				t.Errorf("reply = %s %s", name, raw)
			}
			wantState(t, reply.Result, test.want)
			wantTexts(t, reply.Result.NextActionMessage, []string{test.wantText}, []string{"No extension was"})
			if slices.Contains(test.want.Extensions[0].Unconfirmed, "link") && strings.Contains(raw, "permission denied") {
				t.Errorf("the client gets the cause: %s", raw)
			}
		})
	}
}
