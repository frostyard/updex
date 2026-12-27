package varlinkservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/frostyard/updex/v2/internal/fault"
	"github.com/frostyard/updex/v2/sysext"
	"github.com/frostyard/updex/v2/updex"
)

const (
	updateAction = "org.frostyard.Updex.update-features"
	changeAction = "org.frostyard.Updex.change-features"
)

// changeCall is a call of EnableFeature or DisableFeature for the feature a.
func changeCall(method, options string) string {
	return `{"method":"org.frostyard.Updex.` + method + `","parameters":{"feature":"a","allowInteractiveAuthentication":true` + options + `}}`
}

// An administrator can allow updates and nothing else, or the other way round.
func TestUpdatesAndChangesAreAllowedSeparately(t *testing.T) {
	calls := map[string]string{"update": updateCall, "enable": changeCall("EnableFeature", ""), "disable": changeCall("DisableFeature", "")}
	for allowed, want := range map[string][]string{updateAction: {"update"}, changeAction: {"disable", "enable"}} {
		t.Run(allowed, func(t *testing.T) {
			var ran []string
			c := serve(t, t.Context(), &Service{
				authorize: func(_ context.Context, _ *peer, action string, interactive bool) error {
					if !interactive {
						t.Error("the call allows a question, but polkit is told not to ask")
					}
					if action == allowed {
						return nil
					}
					return errDenied
				},
				Update: func(context.Context) ([]updex.UpdateFeaturesResult, error) {
					ran = append(ran, "update")
					return nil, nil
				},
				Enable: func(context.Context, string, updex.EnableFeatureOptions) (*updex.FeatureActionResult, error) {
					ran = append(ran, "enable")
					return &updex.FeatureActionResult{}, nil
				},
				Disable: func(context.Context, string, updex.DisableFeatureOptions) (*updex.FeatureActionResult, error) {
					ran = append(ran, "disable")
					return &updex.FeatureActionResult{}, nil
				},
			})
			for name, call := range calls {
				c.send(call)
				wantError := errPermissionDenied
				if slices.Contains(want, name) {
					wantError = ""
				}
				if got, _ := c.receive(); got != wantError {
					t.Errorf("%s: error = %q, want %q", name, got, wantError)
				}
			}
			if slices.Sort(ran); !slices.Equal(ran, want) {
				t.Errorf("%v ran, want %v", ran, want)
			}
		})
	}
}

// The options reach the SDK as the caller gave them, and are off without them.
func TestChangeOptions(t *testing.T) {
	var got []string
	c := serve(t, t.Context(), &Service{
		authorize: allow,
		Enable: func(_ context.Context, feature string, opts updex.EnableFeatureOptions) (*updex.FeatureActionResult, error) {
			got = append(got, fmt.Sprintf("enable %s %+v", feature, opts))
			return &updex.FeatureActionResult{}, nil
		},
		Disable: func(_ context.Context, feature string, opts updex.DisableFeatureOptions) (*updex.FeatureActionResult, error) {
			got = append(got, fmt.Sprintf("disable %s %+v", feature, opts))
			return &updex.FeatureActionResult{}, nil
		},
	})
	want := []string{
		fmt.Sprintf("enable a %+v", updex.EnableFeatureOptions{}),
		fmt.Sprintf("enable a %+v", updex.EnableFeatureOptions{Now: true}),
		fmt.Sprintf("disable a %+v", updex.DisableFeatureOptions{}),
		fmt.Sprintf("disable a %+v", updex.DisableFeatureOptions{Now: true}),
		fmt.Sprintf("disable a %+v", updex.DisableFeatureOptions{Now: true, Force: true}),
	}
	for _, call := range []string{
		changeCall("EnableFeature", `,"now":null`), changeCall("EnableFeature", `,"now":true`),
		changeCall("DisableFeature", ""), changeCall("DisableFeature", `,"now":true`), changeCall("DisableFeature", `,"now":true,"force":true`),
	} {
		c.send(call)
		if name, parameters := c.receive(); name != "" {
			t.Errorf("%s: reply = %s %s", call, name, parameters)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the SDK got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestARefusedChangeDoesNothing(t *testing.T) {
	for answer, want := range map[error]string{
		errDenied:            errPermissionDenied,
		errNeedsInteraction:  errInteractionRequired,
		errors.New("no bus"): errPermissionDenied,
	} {
		for _, method := range []string{"EnableFeature", "DisableFeature"} {
			// serve fails the test when the change runs.
			c := serve(t, t.Context(), &Service{authorize: func(context.Context, *peer, string, bool) error { return answer }})
			c.send(changeCall(method, `,"now":true`))
			if name, parameters := c.receive(); name != want || parameters != "{}" {
				t.Errorf("%s, %v: reply = %s %s, want %s {}", method, answer, name, parameters, want)
			}
		}
	}
}

func (h *limitHost) write(path, content string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		h.t.Fatal(err)
	}
}

// setting returns what updex saved about the feature a.
func (h *limitHost) setting() string {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.definitions, "a.feature.d", "00-updex.conf"))
	if err != nil && !os.IsNotExist(err) {
		h.t.Fatal(err)
	}
	_, value, _ := strings.Cut(strings.TrimSpace(string(data)), "Enabled=")
	return value
}

// install puts version 1 of the component a on the disk and links it. With
// active, systemd-sysext has merged it.
func (h *limitHost) install(active bool) {
	h.t.Helper()
	image := filepath.Join(h.images, "a_1.raw")
	h.write(image, string(plainImage))
	if err := os.Symlink(image, filepath.Join(h.links, "a.raw")); err != nil {
		h.t.Fatal(err)
	}
	if active {
		h.write(filepath.Join(h.merged, sysext.MergedStateDirName, "origin"), `{"extensions":{"a":{"path":"`+image+`"}}}`)
	}
}

// override adds a drop-in of the administrator, which wins over the setting that
// updex saves.
func (h *limitHost) override(enabled string) {
	h.t.Helper()
	h.write(filepath.Join(h.definitions, "a.feature.d", "99-admin.conf"), "[Feature]\nEnabled="+enabled+"\n")
}

// noTransfer leaves the feature a without extensions.
func noTransfer(h *limitHost) {
	h.t.Helper()
	if err := os.Remove(filepath.Join(h.definitions, "a.transfer")); err != nil {
		h.t.Fatal(err)
	}
}

// change makes one call to a service with the real SDK. It checks that polkit
// is asked once, whatever the call does.
func (h *limitHost) change(method, options string) (errorName string, reply changeReply, raw, journal string) {
	h.t.Helper()
	questions := 0
	c := serve(h.t, h.t.Context(), &Service{
		updateLimit: testLimit,
		authorize: func(context.Context, *peer, string, bool) error {
			questions++
			return nil
		},
		Enable: func(ctx context.Context, feature string, opts updex.EnableFeatureOptions) (*updex.FeatureActionResult, error) {
			return h.client().EnableFeature(ctx, feature, opts)
		},
		Disable: func(ctx context.Context, feature string, opts updex.DisableFeatureOptions) (*updex.FeatureActionResult, error) {
			return h.client().DisableFeature(ctx, feature, opts)
		},
	})
	c.send(changeCall(method, options))
	errorName, raw = c.receive()
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		h.t.Fatal(err)
	}
	_ = c.conn.Close()
	if err := c.wait(); err != nil {
		h.t.Errorf("Serve = %v", err)
	}
	if questions != 1 {
		h.t.Errorf("polkit was asked %d times, want once", questions)
	}
	return errorName, reply, raw, c.log.String()
}

// TestEnableFeatureReportsWhatHappened runs the real SDK. The reply must match
// the disk: the setting, the images, the links and the refresh.
func TestEnableFeatureReportsWhatHappened(t *testing.T) {
	missing := func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "gone", http.StatusNotFound) }
	onDisk := func(h *limitHost) { h.write(filepath.Join(h.images, "a_1.raw"), string(plainImage)) }
	tests := []struct {
		name, options     string
		refresh, sysusers string
		source            http.HandlerFunc
		prepare           func(h *limitHost)

		wantName, wantMessage, wantCause string
		wantSaved, wantLinked            bool
		wantNoRequest                    bool
		wantDownloaded, wantRelinked     []string
		wantReboot                       bool
		wantAdvice                       string
	}{
		{name: "setting only", wantSaved: true},
		{
			name: "already on the disk", options: `,"now":true`, prepare: onDisk,
			wantSaved: true, wantLinked: true, wantRelinked: []string{"a@1"}, wantAdvice: "Feature 'a' enabled. On this system now: a: version 1 merged, version 1 linked, on disk: a_1.raw.",
		},
		{
			name: "already on the disk, refresh fails", options: `,"now":true`, prepare: onDisk, refresh: "exit 1",
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textChangeRefresh,
			wantSaved: true, wantLinked: true, wantRelinked: []string{"a@1"}, wantReboot: true,
			wantAdvice: "Feature 'a' enabled. On this system now: a: not merged, version 1 linked, on disk: a_1.raw. The systemd-sysext refresh failed",
		},
		{
			name: "already linked", options: `,"now":true`, prepare: func(h *limitHost) { h.install(false) },
			wantSaved: true, wantLinked: true, wantAdvice: "Feature 'a' enabled. On this system now: a: version 1 merged, version 1 linked, on disk: a_1.raw.",
		},
		{
			name: "no extensions", options: `,"now":true`, prepare: noTransfer,
			wantSaved: true, wantAdvice: "Feature 'a' enabled. No extensions belong to it.",
		},
		{
			name: "overridden", options: `,"now":true`, prepare: func(h *limitHost) { h.override("false") },
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textOverridden, wantSaved: true, wantNoRequest: true,
		},
		{
			name: "setting only, overridden", prepare: func(h *limitHost) { h.override("false") },
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textOverridden, wantSaved: true, wantNoRequest: true,
		},
		{name: "installed", options: `,"now":true`, wantSaved: true, wantLinked: true, wantDownloaded: []string{"a@1"}},
		{
			name: "download fails", options: `,"now":true`, source: missing,
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textInstallFailed, wantCause: "the source answered with an error", wantSaved: true,
		},
		{
			name: "download is too slow", options: `,"now":true`, source: hang,
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textInstallTimeLimit, wantCause: "the source could not be reached or did not answer in time", wantSaved: true,
		},
		{
			name: "another component fails", options: `,"now":true`,
			prepare: func(h *limitHost) {
				h.feature("b", plainImage, missing)
				transfer, err := os.ReadFile(filepath.Join(h.definitions, "b.transfer"))
				if err != nil {
					h.t.Fatal(err)
				}
				h.write(filepath.Join(h.definitions, "b.transfer"), strings.Replace(string(transfer), "Features=b", "Features=a", 1))
			},
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textInstallFailed, wantCause: "the source answered with an error",
			wantSaved: true, wantDownloaded: []string{"a@1"},
		},
		{
			name: "refresh fails", options: `,"now":true`, refresh: "exit 1",
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textChangeRefresh,
			wantSaved: true, wantLinked: true, wantDownloaded: []string{"a@1"}, wantReboot: true,
		},
		{
			name: "activation fails", options: `,"now":true`, sysusers: "exit 1",
			wantName: "org.frostyard.Updex.FeatureActivationIncomplete", wantMessage: textChangeActivation,
			wantSaved: true, wantLinked: true, wantDownloaded: []string{"a@1"}, wantReboot: true,
		},
		{
			name: "no such feature", options: `,"now":true`,
			prepare:  func(h *limitHost) { _ = os.Remove(filepath.Join(h.definitions, "a.feature")) },
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textNoFeature,
		},
		{
			name: "masked", options: `,"now":true`,
			prepare: func(h *limitHost) {
				_ = os.Remove(filepath.Join(h.definitions, "a.feature"))
				_ = os.Symlink(os.DevNull, filepath.Join(h.definitions, "a.feature"))
			},
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textMasked,
		},
		{
			name: "setting cannot be saved", options: `,"now":true`,
			prepare:  func(h *limitHost) { h.write(filepath.Join(h.definitions, "a.feature.d"), "") },
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textNotSaved,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h := newLimitHost(t, test.refresh, test.sysusers)
			if test.source == nil {
				test.source = sendImage(plainImage)
			}
			requests := h.feature("a", plainImage, test.source)
			h.write(filepath.Join(h.definitions, "a.feature"), "[Feature]\nEnabled=false\n")
			if test.prepare != nil {
				test.prepare(h)
			}
			name, reply, raw, journal := h.change("EnableFeature", test.options)
			result := reply.Result
			if name != test.wantName || reply.Message != test.wantMessage || result.Error != test.wantCause {
				t.Errorf("reply = %s %s\nwant %s %q, cause %q", name, raw, test.wantName, test.wantMessage, test.wantCause)
			}
			if result.Feature != "a" || result.Action != "enable" || result.Success != (test.wantName == "") {
				t.Errorf("result = %+v", result)
			}
			if !slices.Equal(result.DownloadedFiles, test.wantDownloaded) || result.RebootRequired != test.wantReboot {
				t.Errorf("downloaded %v, reboot %v, want %v, %v", result.DownloadedFiles, result.RebootRequired, test.wantDownloaded, test.wantReboot)
			}
			if !slices.Equal(result.LinkedFiles, test.wantRelinked) || !strings.HasPrefix(result.NextActionMessage, test.wantAdvice) {
				t.Errorf("linked_files = %v, next_action_message = %q, want %v, %q", result.LinkedFiles, result.NextActionMessage, test.wantRelinked, test.wantAdvice)
			}
			if test.name != "setting cannot be saved" {
				if saved := h.setting() == "true"; saved != test.wantSaved {
					t.Errorf("the setting is saved: %v, want %v", saved, test.wantSaved)
				}
			}
			if (result.DropIn != "") != test.wantSaved || h.linked("a") != test.wantLinked {
				t.Errorf("drop_in = %q, linked: %v, want %v, %v", result.DropIn, h.linked("a"), test.wantSaved, test.wantLinked)
			}
			if (test.options == "" || test.wantNoRequest) && requests.Load() != 0 {
				t.Errorf("the setting alone made %d requests", requests.Load())
			}
			if test.wantName == "" && test.wantLinked {
				h.wantRefresh()
			}
			if nothing := strings.Contains(journal, "Nothing was changed: "); nothing != (test.wantName != "" && !test.wantSaved) {
				t.Errorf("journal:\n%s", journal)
			}
		})
	}
}

// TestDisableFeatureReportsWhatHappened runs the real SDK.
func TestDisableFeatureReportsWhatHappened(t *testing.T) {
	const now, force = `,"now":true`, `,"now":true,"force":true`
	// A directory with a file in it, in place of an image, cannot be removed.
	keepOne := func(h *limitHost) { h.write(filepath.Join(h.images, "a_2.raw", "x"), "") }
	// The same in place of the link. systemd-sysext merges such a directory.
	keepLink := func(h *limitHost) {
		if err := os.Remove(filepath.Join(h.links, "a.raw")); err != nil {
			h.t.Fatal(err)
		}
		h.write(filepath.Join(h.links, "a.raw", "x"), "")
	}
	tests := []struct {
		name, options            string
		refresh, sysusers        string
		active                   bool
		prepare                  func(h *limitHost)
		wantName, wantMessage    string
		wantSaved, wantRemoved   bool
		wantUnmerged, wantReboot bool
		wantAdvice               string
	}{
		{name: "not active, but forced", options: force, wantSaved: true, wantRemoved: true, wantUnmerged: true, wantAdvice: "Feature 'a' disabled. On this system now: a: not merged, not linked, no image on disk."},
		{name: "no extensions", options: now, prepare: noTransfer, wantSaved: true, wantAdvice: "Feature 'a' disabled. No extensions belong to it."},
		{name: "no extensions, but forced", options: force, prepare: noTransfer, wantSaved: true, wantAdvice: "Feature 'a' disabled. No extensions belong to it."},
		{
			name: "overridden", options: now, prepare: func(h *limitHost) { h.override("true") },
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textOverridden, wantSaved: true,
		},
		{
			name: "setting only, overridden", prepare: func(h *limitHost) { h.override("true") },
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textOverridden, wantSaved: true,
		},
		{
			name: "link cannot be removed", options: now, prepare: keepLink,
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textRemoveFailed, wantSaved: true, wantRemoved: true, wantUnmerged: true,
			wantAdvice: "Feature 'a' disabled. On this system now: a: merged (version not known), something else is in place of its link, no image on disk. The link of a was not removed",
		},
		{
			name: "link cannot be removed, active", options: force, active: true, prepare: keepLink,
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textRemoveFailed, wantSaved: true, wantRemoved: true, wantUnmerged: true, wantReboot: true,
		},
		{
			name: "link cannot be removed, refresh fails", options: now, prepare: keepLink, refresh: `[ "$1" = refresh ] && exit 1`,
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textRemoveNoRefresh, wantSaved: true, wantRemoved: true, wantUnmerged: true, wantReboot: true,
		},
		{name: "setting only", active: true, wantSaved: true},
		{name: "removed", options: now, wantSaved: true, wantRemoved: true, wantUnmerged: true},
		{name: "active", options: now, active: true, wantName: "org.frostyard.Updex.ExtensionsActive"},
		{name: "active and forced", options: force, active: true, wantSaved: true, wantRemoved: true, wantUnmerged: true, wantReboot: true},
		{
			name: "refresh fails", options: force, active: true, refresh: `[ "$1" = refresh ] && exit 1`,
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textChangeRefresh, wantSaved: true, wantRemoved: true, wantUnmerged: true, wantReboot: true,
		},
		{
			name: "activation fails", options: force, active: true, sysusers: "exit 1",
			wantName: "org.frostyard.Updex.FeatureActivationIncomplete", wantMessage: textChangeActivation, wantSaved: true, wantRemoved: true, wantUnmerged: true, wantReboot: true,
		},
		{
			name: "unmerge fails", options: force, active: true, refresh: `[ "$1" = unmerge ] && exit 1`,
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textUnmergeFailed, wantSaved: true, wantReboot: true,
		},
		{
			name: "one file cannot be removed", options: force, active: true, prepare: keepOne,
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textRemoveNoRefresh, wantSaved: true, wantRemoved: true, wantUnmerged: true, wantReboot: true,
		},
		{
			name: "refresh is not safe", options: now,
			prepare: func(h *limitHost) {
				// An EROFS magic number and nothing else: updex cannot check it.
				broken := make([]byte, 4096)
				copy(broken[1024:], []byte{0xE2, 0xE1, 0xF5, 0xE0})
				h.feature("b", plainImage, sendImage(plainImage))
				h.write(filepath.Join(h.images, "b_1.raw"), string(broken))
				if err := os.Symlink(filepath.Join(h.images, "b_1.raw"), filepath.Join(h.links, "b.raw")); err != nil {
					h.t.Fatal(err)
				}
			},
			wantName: "org.frostyard.Updex.FeatureChangeFailed", wantMessage: textRefreshBlocked,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h := newLimitHost(t, test.refresh, test.sysusers)
			h.feature("a", plainImage, sendImage(plainImage))
			h.install(test.active)
			if test.prepare != nil {
				test.prepare(h)
			}
			name, reply, raw, _ := h.change("DisableFeature", test.options)
			if name != test.wantName || reply.Message != test.wantMessage {
				t.Errorf("reply = %s %s\nwant %s %q", name, raw, test.wantName, test.wantMessage)
			}
			result := reply.Result
			if name == errExtensionsActive {
				if raw != "{}" {
					t.Errorf("parameters = %s, want none", raw)
				}
			} else if result.Feature != "a" || result.Action != "disable" || result.Success != (test.wantName == "") {
				t.Errorf("result = %+v", result)
			}
			image := filepath.Join(h.images, "a_1.raw")
			if saved := h.setting() == "false"; saved != test.wantSaved || (result.DropIn != "") != test.wantSaved {
				t.Errorf("the setting is saved: %v, drop_in = %q, want %v", saved, result.DropIn, test.wantSaved)
			}
			_, err := os.Stat(image)
			if removed := os.IsNotExist(err); removed != test.wantRemoved || slices.Equal(result.RemovedFiles, []string{image}) != test.wantRemoved {
				t.Errorf("the image is removed: %v, removed_files = %v, want %v", removed, result.RemovedFiles, test.wantRemoved)
			}
			if result.Unmerged != test.wantUnmerged || result.RebootRequired != test.wantReboot {
				t.Errorf("unmerged %v, reboot %v, want %v, %v", result.Unmerged, result.RebootRequired, test.wantUnmerged, test.wantReboot)
			}
			if !strings.HasPrefix(result.NextActionMessage, test.wantAdvice) {
				t.Errorf("next_action_message = %q, want %q", result.NextActionMessage, test.wantAdvice)
			}
		})
	}
}

// One operation at a time: the holder of the lock may be the command line.
func TestAChangeDuringAnotherOperation(t *testing.T) {
	h := newLimitHost(t, "", "")
	requests := h.feature("a", plainImage, sendImage(plainImage))
	h.install(false)
	holder, err := os.Create(h.lock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"EnableFeature", "DisableFeature"} {
		if name, _, raw, _ := h.change(method, `,"now":true`); name != "org.frostyard.Updex.OperationInProgress" || raw != "{}" {
			t.Errorf("%s: reply = %s %s", method, name, raw)
		}
	}
	if h.setting() != "" || !h.linked("a") || requests.Load() != 0 {
		t.Errorf("something was changed: setting %q, linked %v, %d requests", h.setting(), h.linked("a"), requests.Load())
	}
}

// A refresh that is left out is not an error, as on the command line. The
// reply says that a restart is needed, and hides why the check failed.
func TestEnableWithoutARefreshNeedsARestart(t *testing.T) {
	const secret = "open /etc/private.conf: https://user:password@example.org/x"
	const tooOld = "refresh skipped: docker needs image >= 20261201 (running image 20261101)"
	for skipped, want := range map[string]string{
		tooOld + "; it takes effect at the next boot":                                            tooOld,
		"refresh skipped: cannot check docker: " + secret + "; it takes effect at the next boot": textRefreshSkipped,
	} {
		sdk := updex.FeatureActionResult{
			Feature: "a", Action: "enable", Success: true, DropIn: "/etc/x", RefreshSkipped: skipped, RebootRequired: true,
			NextActionMessage: "Feature 'a' enabled. " + skipped + ". Reboot to activate it.",
		}
		c := serve(t, t.Context(), &Service{authorize: allow, Enable: func(context.Context, string, updex.EnableFeatureOptions) (*updex.FeatureActionResult, error) {
			return &sdk, nil
		}})
		c.send(changeCall("EnableFeature", `,"now":true`))
		name, raw := c.receive()
		var reply changeReply
		if err := json.Unmarshal([]byte(raw), &reply); err != nil {
			t.Fatal(err)
		}
		wantAdvice := "Feature 'a' enabled. " + want + ". Reboot to activate it."
		if name != "" || reply.Result.RefreshSkipped != want || reply.Result.NextActionMessage != wantAdvice || !reply.Result.RebootRequired {
			t.Errorf("reply = %s %s", name, raw)
		}
		if strings.Contains(raw, "private.conf") || strings.Contains(raw, "password") {
			t.Errorf("the client gets the cause: %s", raw)
		}
		_ = c.conn.Close()
		_ = c.wait()
		if strings.Contains(c.log.String(), "password") {
			t.Errorf("journal:\n%s", c.log)
		}
	}
}

func TestChangeRepliesHideErrorTexts(t *testing.T) {
	const secret = "open /etc/private.conf: https://user:password@example.org/x"
	err := errors.New(secret)
	for name, sdk := range map[string]updex.FeatureActionResult{
		"not saved": {Error: secret},
		"install":   {DropIn: "/etc/x", Error: secret, ErrorClass: string(fault.Other)},
		"refresh":   {DropIn: "/etc/x", Error: secret, RefreshError: secret},
	} {
		for _, method := range []string{"EnableFeature", "DisableFeature"} {
			t.Run(name+" "+method, func(t *testing.T) {
				c := serve(t, t.Context(), &Service{
					authorize: allow,
					Enable: func(context.Context, string, updex.EnableFeatureOptions) (*updex.FeatureActionResult, error) {
						return &sdk, err
					},
					Disable: func(context.Context, string, updex.DisableFeatureOptions) (*updex.FeatureActionResult, error) {
						return &sdk, err
					},
				})
				c.send(changeCall(method, `,"now":true`))
				got, raw := c.receive()
				if got != errFeatureChangeFailed || strings.Contains(raw, "private.conf") || strings.Contains(raw, "password") {
					t.Errorf("reply = %s %s", got, raw)
				}
				_ = c.conn.Close()
				_ = c.wait()
				if journal := c.log.String(); strings.Contains(journal, "password") || !strings.Contains(journal, "open /etc/private.conf: [URL removed]") {
					t.Errorf("journal:\n%s", journal)
				}
			})
		}
	}
}

// A client that loses the connection cannot know the result. The change still
// ends as if the client were there, and is not stopped half way.
func TestAStartedChangeFinishesWithoutTheClient(t *testing.T) {
	h := newLimitHost(t, "", "")
	started := make(chan struct{})
	finish := make(chan struct{})
	h.feature("a", plainImage, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-finish
		sendImage(plainImage)(w, r)
	})
	h.write(filepath.Join(h.definitions, "a.feature"), "[Feature]\nEnabled=false\n")
	c := serve(t, t.Context(), &Service{authorize: allow, Enable: func(ctx context.Context, feature string, opts updex.EnableFeatureOptions) (*updex.FeatureActionResult, error) {
		return h.client().EnableFeature(ctx, feature, opts)
	}})
	c.send(changeCall("EnableFeature", `,"now":true`))
	<-started
	_ = c.conn.Close()
	time.Sleep(100 * time.Millisecond) // a cancellation needs a moment to arrive
	close(finish)
	if err := c.wait(); err != nil {
		t.Errorf("Serve = %v", err)
	}
	if h.setting() != "true" || !h.linked("a") {
		t.Errorf("setting %q, linked %v", h.setting(), h.linked("a"))
	}
	h.wantRefresh()
	if journal := c.log.String(); !strings.Contains(journal, "Feature 'a' enabled. On this system now: a: version 1 merged, version 1 linked") {
		t.Errorf("the journal does not say how it ended:\n%s", journal)
	}
}

// Until the question is answered, a client that leaves changes nothing.
func TestClientLeavesWhileAChangeIsNotYetAllowed(t *testing.T) {
	for _, method := range []string{"EnableFeature", "DisableFeature"} {
		asked := make(chan struct{})
		c := serve(t, t.Context(), &Service{authorize: func(ctx context.Context, _ *peer, _ string, _ bool) error {
			close(asked)
			<-ctx.Done()
			return nil // the answer comes in the same moment
		}})
		c.send(changeCall(method, `,"now":true`))
		<-asked
		_ = c.conn.Close()
		if err := c.wait(); err != nil {
			t.Errorf("Serve = %v", err)
		}
	}
}

// When systemd stops the service, the client gets no reply rather than one
// about a change that was broken off.
func TestStopOfARunningChangeGivesNoReply(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	c := serve(t, ctx, &Service{authorize: allow, Enable: func(ctx context.Context, _ string, _ updex.EnableFeatureOptions) (*updex.FeatureActionResult, error) {
		stop()
		return &updex.FeatureActionResult{DropIn: "/etc/x"}, ctx.Err()
	}})
	c.send(changeCall("EnableFeature", `,"now":true`))
	if err := c.wait(); err != nil {
		t.Errorf("Serve = %v", err)
	}
	_ = c.conn.SetReadDeadline(time.Now().Add(waitLimit))
	if reply, err := io.ReadAll(c.in); err != nil || len(reply) > 0 {
		t.Errorf("the client got %q (%v), want only the end of the connection", reply, err)
	}
}
