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

	"github.com/frostyard/updex/v2/internal/testutil"
	"github.com/frostyard/updex/v2/internal/varlinkpeer"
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
				authorize: func(_ context.Context, _ *varlinkpeer.Peer, action string, interactive bool) error {
					if !interactive {
						t.Error("the call allows a question, but polkit is told not to ask")
					}
					if action == allowed {
						return nil
					}
					return varlinkpeer.ErrDenied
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
		varlinkpeer.ErrDenied:           errPermissionDenied,
		varlinkpeer.ErrNeedsInteraction: errInteractionRequired,
		errors.New("no bus"):            errPermissionDenied,
	} {
		for _, method := range []string{"EnableFeature", "DisableFeature"} {
			// serve fails the test when the change runs.
			c := serve(t, t.Context(), &Service{authorize: func(context.Context, *varlinkpeer.Peer, string, bool) error { return answer }})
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

// change makes one call to a service with the real SDK. It checks that polkit
// is asked once, whatever the call does.
func (h *limitHost) change(method, options string) (errorName string, reply changeReply, raw, journal string) {
	h.t.Helper()
	questions := 0
	c := serve(h.t, h.t.Context(), &Service{
		updateLimit: testLimit,
		authorize: func(context.Context, *varlinkpeer.Peer, string, bool) error {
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

// blockLink puts a directory with a file in it in place of the link of a. It
// cannot be removed.
func blockLink(h *limitHost) {
	h.t.Helper()
	if err := os.Remove(filepath.Join(h.links, "a.raw")); err != nil {
		h.t.Fatal(err)
	}
	h.write(filepath.Join(h.links, "a.raw", "x"), "")
}

// second adds the component b to the feature a. Its source calls send.
func second(send http.HandlerFunc) func(h *limitHost) {
	return func(h *limitHost) {
		h.t.Helper()
		h.feature("b", plainImage, send)
		transfer, err := os.ReadFile(filepath.Join(h.definitions, "b.transfer"))
		if err != nil {
			h.t.Fatal(err)
		}
		h.write(filepath.Join(h.definitions, "b.transfer"), strings.Replace(string(transfer), "Features=b", "Features=a", 1))
	}
}

// TestChangeRepliesSayWhatWasDoneAndWhatFailed runs the real SDK. The parameters
// of each reply are compared as a whole, so a reply cannot say anything else.
func TestChangeRepliesSayWhatWasDoneAndWhatFailed(t *testing.T) {
	const (
		now, force = `,"now":true`, `,"now":true,"force":true`
		failed     = "org.frostyard.Updex.FeatureChangeFailed"
		saved      = `"drop_in":"DEFS/a.feature.d/00-updex.conf"`
		gone       = `"unmerged":true,"removed_files":["LINKS/a.raw","IMAGES/a_1.raw"]`

		noInstall = "Not every extension of the feature could be installed."
		noRefresh = "The refresh of the extensions failed."
		noUnlink  = "Not every link of the extensions could be removed."
		noRemove  = "Not every file of the extensions could be removed."
	)
	missing := func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "gone", http.StatusNotFound) }
	noFeature := func(h *limitHost) { _ = os.Remove(filepath.Join(h.definitions, "a.feature")) }
	onDisk := func(h *limitHost) { h.write(filepath.Join(h.images, "a_1.raw"), string(plainImage)) }
	noTransfer := func(h *limitHost) { _ = os.Remove(filepath.Join(h.definitions, "a.transfer")) }
	installed := func(h *limitHost) { h.install(false) }
	active := func(h *limitHost) { h.install(true) }
	then := func(steps ...func(h *limitHost)) func(h *limitHost) {
		return func(h *limitHost) {
			for _, step := range steps {
				step(h)
			}
		}
	}
	tests := []struct {
		name, method, options string
		refresh, sysusers     string
		source                http.HandlerFunc
		prepare               func(h *limitHost)
		wantName, want        string // the error and its parameters, or those of the reply
		wantMessage           string
	}{
		{name: "setting", method: "EnableFeature", want: saved},
		{name: "installed", method: "EnableFeature", options: now, want: saved + `,"downloaded_files":["a@1"],"linked":["a"],"refreshed":true`},
		{name: "on the disk", method: "EnableFeature", options: now, prepare: onDisk, want: saved + `,"linked":["a"],"refreshed":true`},
		{name: "already linked", method: "EnableFeature", options: now, prepare: installed, want: saved + `,"refreshed":true`},
		{name: "no extensions", method: "EnableFeature", options: now, prepare: noTransfer, want: saved},
		{
			name: "download fails", method: "EnableFeature", options: now, source: missing,
			wantName: failed, want: saved + `,"failed":["install"]`, wantMessage: noInstall,
		},
		{
			name: "download is too slow", method: "EnableFeature", options: now, source: hang,
			wantName: failed, want: saved + `,"failed":["install"]`, wantMessage: noInstall,
		},
		{
			name: "one of two downloads fails", method: "EnableFeature", options: now, prepare: second(missing),
			wantName: failed, want: saved + `,"downloaded_files":["a@1"],"failed":["install"]`, wantMessage: noInstall,
		},
		{
			name: "link fails", method: "EnableFeature", options: now, prepare: then(installed, blockLink),
			wantName: failed, want: saved + `,"failed":["install"]`, wantMessage: noInstall,
		},
		{
			name: "refresh fails", method: "EnableFeature", options: now, refresh: "exit 1",
			wantName: failed, want: saved + `,"downloaded_files":["a@1"],"linked":["a"],"failed":["refresh"]`, wantMessage: noRefresh,
		},
		{
			name: "sysusers fails", method: "EnableFeature", options: now, sysusers: "exit 1",
			wantName: failed, want: saved + `,"downloaded_files":["a@1"],"linked":["a"],"failed":["refresh"]`, wantMessage: noRefresh,
		},
		{
			name: "no such feature", method: "EnableFeature", options: now, prepare: noFeature,
			wantName: failed, wantMessage: "This system has no feature with this name. Nothing was changed.",
		},
		{
			name: "masked", method: "EnableFeature", options: now, prepare: then(noFeature, func(h *limitHost) {
				_ = os.Symlink(os.DevNull, filepath.Join(h.definitions, "a.feature"))
			}),
			wantName: failed, wantMessage: "The feature is masked on this system. Nothing was changed.",
		},
		{
			name: "definitions cannot be read", method: "EnableFeature", options: now, prepare: func(h *limitHost) { h.write(filepath.Join(h.definitions, "a.transfer"), "[x") },
			wantName: failed, wantMessage: "The change could not be started. Nothing was changed.",
		},
		{
			name: "setting cannot be saved", method: "EnableFeature", options: now, prepare: func(h *limitHost) {
				// updex does not write through a link.
				_ = os.Symlink(h.t.TempDir(), filepath.Join(h.definitions, "a.feature.d"))
			},
			wantName: failed, want: `"failed":["save"]`, wantMessage: "The setting of the feature could not be saved.",
		},

		{name: "setting", method: "DisableFeature", want: saved},
		{
			name: "setting and link for a feature discovered in a component", method: "DisableFeature",
			prepare: func(h *limitHost) {
				dir := filepath.Join(filepath.Dir(h.definitions), "sysupdate.demo.d")
				if err := os.Rename(h.definitions, dir); err != nil {
					h.t.Fatal(err)
				}
				h.definitions = dir
				active(h)
			},
			want: saved + `,"removed_files":["LINKS/a.raw"]`,
		},
		{
			name: "link cannot be checked", method: "DisableFeature",
			prepare: then(installed, func(h *limitHost) {
				if err := os.RemoveAll(h.images); err != nil {
					h.t.Fatal(err)
				}
				h.write(h.images, "not a directory")
			}),
			wantName: failed, want: saved + `,"failed":["unlink"]`, wantMessage: noUnlink,
		},
		{name: "removed", method: "DisableFeature", options: now, prepare: installed, want: saved + "," + gone + `,"refreshed":true`},
		{name: "active and forced", method: "DisableFeature", options: force, prepare: active, want: saved + "," + gone + `,"refreshed":true`},
		{
			name: "legacy symlink", method: "DisableFeature", options: force,
			prepare: func(h *limitHost) {
				path := filepath.Join(h.definitions, "a.transfer")
				transfer, err := os.ReadFile(path)
				if err != nil {
					h.t.Fatal(err)
				}
				h.write(path, string(transfer)+"CurrentSymlink=a.raw\n")
				if err := os.Symlink("a_1.raw", filepath.Join(h.images, "a.raw")); err != nil {
					h.t.Fatal(err)
				}
			},
			want: saved + `,"unmerged":true,"removed_files":["IMAGES/a.raw"],"refreshed":true`,
		},
		{name: "nothing installed", method: "DisableFeature", options: force, want: saved + `,"unmerged":true,"refreshed":true`},
		{name: "no extensions", method: "DisableFeature", options: force, prepare: noTransfer, want: saved},
		{name: "active", method: "DisableFeature", options: now, prepare: active, wantName: "org.frostyard.Updex.ExtensionsActive"},
		{
			name: "link stays", method: "DisableFeature", options: force, prepare: then(active, blockLink),
			wantName: failed, want: saved + `,"unmerged":true,"removed_files":["IMAGES/a_1.raw"],"refreshed":true,"failed":["unlink"]`, wantMessage: noUnlink,
		},
		{
			name: "link stays, refresh fails", method: "DisableFeature", options: force, prepare: then(active, blockLink), refresh: `[ "$1" = refresh ] && exit 1`,
			wantName: failed, want: saved + `,"unmerged":true,"removed_files":["IMAGES/a_1.raw"],"failed":["unlink","refresh"]`, wantMessage: noUnlink + " " + noRefresh,
		},
		{
			name: "image stays", method: "DisableFeature", options: force,
			prepare:  then(active, func(h *limitHost) { h.write(filepath.Join(h.images, "a_2.raw", "x"), "") }),
			wantName: failed, want: saved + "," + gone + `,"failed":["remove"]`, wantMessage: noRemove,
		},
		{
			name: "unmerge fails", method: "DisableFeature", options: force, prepare: active, refresh: `[ "$1" = unmerge ] && exit 1`,
			wantName: failed, want: saved + `,"failed":["unmerge"]`, wantMessage: "The extensions could not be unmerged.",
		},
		{
			name: "refresh fails", method: "DisableFeature", options: force, prepare: active, refresh: `[ "$1" = refresh ] && exit 1`,
			wantName: failed, want: saved + "," + gone + `,"failed":["refresh"]`, wantMessage: noRefresh,
		},
		{
			name: "sysusers fails", method: "DisableFeature", options: force, prepare: active, sysusers: "exit 1",
			wantName: failed, want: saved + "," + gone + `,"failed":["refresh"]`, wantMessage: noRefresh,
		},
		{
			name: "refresh is not safe", method: "DisableFeature", options: now,
			prepare: then(installed, func(h *limitHost) {
				// An EROFS magic number and nothing else: updex cannot check it.
				broken := make([]byte, 4096)
				copy(broken[1024:], []byte{0xE2, 0xE1, 0xF5, 0xE0})
				h.feature("b", plainImage, sendImage(plainImage))
				h.write(filepath.Join(h.images, "b_1.raw"), string(broken))
				if err := os.Symlink(filepath.Join(h.images, "b_1.raw"), filepath.Join(h.links, "b.raw")); err != nil {
					h.t.Fatal(err)
				}
			}),
			wantName: failed, wantMessage: "The extensions cannot be removed, because a refresh of the extensions is not safe now. Nothing was changed.",
		},
	}
	for _, test := range tests {
		t.Run(test.method+" "+test.name, func(t *testing.T) {
			h := newLimitHost(t, test.refresh, test.sysusers)
			if test.source == nil {
				test.source = sendImage(plainImage)
			}
			h.feature("a", plainImage, test.source)
			if test.prepare != nil {
				test.prepare(h)
			}
			name, reply, raw, journal := h.change(test.method, test.options)
			got := strings.NewReplacer(h.definitions, "DEFS", h.links, "LINKS", h.images, "IMAGES").Replace(raw)
			want := `{"steps":{` + test.want + `}`
			if test.wantMessage != "" {
				want += `,"message":"` + test.wantMessage + `"`
			}
			if want += "}"; test.wantName == errExtensionsActive {
				want = "{}"
			}
			if name != test.wantName || got != want {
				t.Errorf("reply = %s %s\nwant    %s %s", name, got, test.wantName, want)
			}

			// What the reply says must be so on the disk.
			value := map[string]string{"EnableFeature": "true", "DisableFeature": "false"}[test.method]
			if test.name != "setting cannot be saved" && (h.setting() == value) != (reply.Steps.DropIn != "") {
				t.Errorf("the setting is %q, the reply says %s", h.setting(), raw)
			}
			for _, component := range reply.Steps.Linked {
				if !h.linked(component) {
					t.Errorf("%s is not linked", component)
				}
			}
			for _, path := range reply.Steps.RemovedFiles {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Errorf("%s is still there (%v)", path, err)
				}
			}
			ran, _ := os.ReadFile(h.commands)
			if reply.Steps.Refreshed && !strings.Contains(string(ran), "systemd-sysext refresh") {
				t.Errorf("no refresh ended:\n%s", ran)
			}
			if reply.Steps.Unmerged && !strings.Contains(string(ran), "systemd-sysext unmerge") {
				t.Errorf("no unmerge ended:\n%s", ran)
			}
			if end := map[bool]string{true: " finished", false: " failed: "}[test.wantName == ""]; !strings.Contains(journal, `"a"`+end) {
				t.Errorf("journal:\n%s", journal)
			}
		})
	}
}

// TestAnImageThatWaitsIsNotLinked: an extension that needs a newer base image is
// downloaded, but the feature keeps its links.
func TestAnImageThatWaitsIsNotLinked(t *testing.T) {
	image := testutil.SysextImage(t, "a", "ID=_any\nSYSEXT_ID=a\nUPDEX_MIN_IMAGE_VERSION=20270101000000\n")
	h := newLimitHost(t, "", "")
	h.feature("a", image, sendImage(image))
	name, reply, raw, _ := h.change("EnableFeature", `,"now":true`)
	if name != "" || !slices.Equal(reply.Steps.DownloadedFiles, []string{"a@1"}) || reply.Steps.Linked != nil || h.linked("a") {
		t.Errorf("reply = %s %s, linked: %v", name, raw, h.linked("a"))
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

// The result of the SDK has texts with advice and with paths and URLs of this
// system. None of them gets to the client, and no password to the journal.
func TestChangeRepliesHaveNoTextOfTheSDK(t *testing.T) {
	const secret = "open /etc/private.conf: https://user:password@example.org/x"
	sdk := updex.FeatureActionResult{
		Feature: "a", DropIn: "/etc/x", Error: secret, RefreshError: secret, RefreshSkipped: secret,
		NextActionMessage: "reboot to activate " + secret, Steps: updex.FeatureSteps{DropIn: "/etc/x"},
	}
	for _, err := range []error{nil, errors.New(secret)} {
		for _, method := range []string{"EnableFeature", "DisableFeature"} {
			result := sdk
			want := `{"steps":{"drop_in":"/etc/x"}}`
			if err != nil {
				result.Steps.Failed = []string{updex.StepRefresh}
				want = `{"steps":{"drop_in":"/etc/x","failed":["refresh"]},"message":"The refresh of the extensions failed."}`
			}
			c := serve(t, t.Context(), &Service{
				authorize: allow,
				Enable: func(context.Context, string, updex.EnableFeatureOptions) (*updex.FeatureActionResult, error) {
					return &result, err
				},
				Disable: func(context.Context, string, updex.DisableFeatureOptions) (*updex.FeatureActionResult, error) {
					return &result, err
				},
			})
			c.send(changeCall(method, `,"now":true`))
			if name, raw := c.receive(); raw != want || (name != "") != (err != nil) {
				t.Errorf("%s: reply = %s %s, want %s", method, name, raw, want)
			}
			_ = c.conn.Close()
			_ = c.wait()
			journal := c.log.String()
			if strings.Contains(journal, "password") || (err != nil) != strings.Contains(journal, "open /etc/private.conf: [URL removed]") {
				t.Errorf("journal:\n%s", journal)
			}
		}
	}
}

// Every step that the SDK can name has a text.
func TestEveryStepHasAText(t *testing.T) {
	for _, step := range []string{updex.StepSave, updex.StepInstall, updex.StepUnmerge, updex.StepUnlink, updex.StepRemove, updex.StepRefresh} {
		if stepTexts[step] == "" {
			t.Errorf("no text for %s", step)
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
	if journal := c.log.String(); !strings.Contains(journal, `Enabling "a" finished`) {
		t.Errorf("the journal does not say how it ended:\n%s", journal)
	}
}

// Until the question is answered, a client that leaves changes nothing.
func TestClientLeavesWhileAChangeIsNotYetAllowed(t *testing.T) {
	for _, method := range []string{"EnableFeature", "DisableFeature"} {
		asked := make(chan struct{})
		c := serve(t, t.Context(), &Service{authorize: func(ctx context.Context, _ *varlinkpeer.Peer, _ string, _ bool) error {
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
		return &updex.FeatureActionResult{}, ctx.Err()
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
