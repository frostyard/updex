package systemimage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frostyard/updex/v2/internal/testutil"
	"github.com/frostyard/updex/v2/internal/varlinkpeer"
	"golang.org/x/sys/unix"
)

const (
	imageA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	imageB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	imageC = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	imageD = "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
)

func rollbackCall(target, staged string, interactive bool) string {
	params := map[string]any{"targetDigest": target, "allowInteractiveAuthentication": interactive}
	if staged != "" {
		params["expectedStagedDigest"] = staged
	}
	data, _ := json.Marshal(params)
	return `{"method":"org.frostyard.SystemImage.RollBack","parameters":` + string(data) + `}`
}

func testStatus(booted, rollback, staged string, queued, downloadOnly bool) string {
	entry := func(digest string, locked bool) string {
		if digest == "" {
			return "null"
		}
		return fmt.Sprintf(`{"image":{"imageDigest":%q},"downloadOnly":%t}`, digest, locked)
	}
	return fmt.Sprintf(`{"status":{"booted":%s,"rollback":%s,"staged":%s,"rollbackQueued":%t}}`,
		entry(booted, false), entry(rollback, false), entry(staged, downloadOnly), queued)
}

func TestRejectInvalidRollbackBeforeAuthorization(t *testing.T) {
	for _, params := range []string{
		`null`, `[]`, `{}`, `{"targetDigest":null}`, `{"targetDigest":42}`, `{"targetDigest":"--apply"}`,
		`{"targetDigest":"` + imageB + `","expectedStagedDigest":null}`,
		`{"targetDigest":"` + imageB + `","allowInteractiveAuthentication":"true"}`,
		`{"targetDigest":"` + imageB + `","bootc":"/tmp/bootc"}`,
	} {
		t.Run(params, func(t *testing.T) {
			c := serveTest(t, service{identify: func(*net.UnixConn) (*varlinkpeer.Peer, error) {
				t.Error("invalid rollback reached caller identification")
				return nil, errors.New("invalid call")
			}})
			c.send(t, `{"method":"org.frostyard.SystemImage.RollBack","parameters":`+params+`}`)
			if got := c.read(t); got.Continues || got.Error != standardError+"InvalidParameter" {
				t.Errorf("reply = %+v", got)
			}
			if err := c.end(t); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRollbackAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name, want            string
		err                   error
		interactive, noPeerID bool
	}{
		{"default no prompt", errInteractionRequired, varlinkpeer.ErrNeedsInteraction, false, false},
		{"cancel at password", errPermissionDenied, varlinkpeer.ErrDenied, true, false},
		{"no usable peer identity", errPermissionDenied, nil, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := service{authorize: func(_ context.Context, _ *varlinkpeer.Peer, action string, interactive bool) error {
				if tc.noPeerID || action != "org.frostyard.SystemImage.roll-back" || interactive != tc.interactive {
					t.Errorf("polkit asked about %q, interactive %t", action, interactive)
				}
				return tc.err
			}}
			if tc.noPeerID {
				s.identify = func(*net.UnixConn) (*varlinkpeer.Peer, error) { return nil, errors.New("no pidfd") }
			}
			c := serveTest(t, s)
			call := rollbackCall(imageB, "", tc.interactive)
			if !tc.interactive {
				call = strings.Replace(call, `"allowInteractiveAuthentication":false,`, "", 1)
			}
			c.send(t, call)
			if got := c.read(t); got.Error != tc.want || got.Continues {
				t.Errorf("reply = %+v, want %s", got, tc.want)
			}
			if err := c.end(t); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRollbackDisconnectDuringQuestion(t *testing.T) {
	asked := make(chan struct{})
	c := serveTest(t, service{authorize: func(ctx context.Context, _ *varlinkpeer.Peer, action string, interactive bool) error {
		if action != actionRollback || !interactive {
			t.Errorf("polkit asked about %q, interactive %t", action, interactive)
		}
		close(asked)
		<-ctx.Done()
		return nil // A late grant on this connection cannot run rollback.
	}})
	c.send(t, rollbackCall(imageB, "", true))
	select {
	case <-asked:
	case <-time.After(wait):
		t.Fatal("polkit was not asked")
	}
	_ = c.Close()
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
}

// Simulate bootc, recording every invocation and asserting the stager lock
// stays held at all three steps: status, toggle, status.
func fakeRollback(t *testing.T, runDir string, responses []string, toggle func(context.Context) *exec.Cmd) rollbackRunner {
	t.Helper()
	r := rollbackRunner{runDir: runDir, command: func(ctx context.Context, args ...string) *exec.Cmd {
		t.Helper()
		lock, err := lockStager(runDir)
		if lock != nil {
			_ = lock.Close()
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			t.Errorf("stager lock not held during bootc %v: %v", args, err)
		}
		switch {
		case slices.Equal(args, []string{"status", "--format", "json"}):
			if len(responses) > 0 {
				script := responses[0]
				responses = responses[1:]
				return exec.CommandContext(ctx, "/bin/sh", "-c", script)
			}
		case slices.Equal(args, []string{"rollback"}):
			if toggle != nil {
				return toggle(ctx)
			}
		}
		t.Errorf("unexpected bootc invocation: %v", args)
		return exec.CommandContext(ctx, "/bin/false")
	}}
	noop := func(int) error { return nil }
	r.bootSync = bootSyncOps{
		open:   func(string, int, uint32) (int, error) { return 0, nil },
		syncfs: noop, fsync: noop, close: noop,
		sync:     func() {},
		readFile: func(string) ([]byte, error) { return nil, unix.ENOENT },
	}
	return r
}

func statusScript(status string) string { return "printf '%s' '" + status + "'" }

func TestRollbackStateAndStageConsent(t *testing.T) {
	old := testStatus(imageA, imageB, "", false, false)
	queued := testStatus(imageA, imageB, "", true, false)
	withStage := testStatus(imageA, imageB, imageC, false, false)
	queuedWithStage := testStatus(imageA, imageB, imageC, true, false)
	for _, tc := range []struct {
		name, target, consent, before, after, toggle, err string
		flushFailure, deviceFailure                       string
		result                                            rollbackResult
	}{
		{name: "schedule rollback", target: imageB, before: old, after: queued, toggle: ":", result: rollbackResult{RollbackQueued: true, Changed: true}},
		{name: "already queued", target: imageB, before: queued, result: rollbackResult{RollbackQueued: true}},
		{name: "already booted into target", target: imageB, before: testStatus(imageB, imageA, "", false, false)},
		{name: "explicitly cancel rollback", target: imageA, before: queued, after: old, toggle: ":", result: rollbackResult{Changed: true}},
		{name: "already not queued", target: imageA, before: old},
		{name: "target no longer around", target: imageD, before: old, err: "StateChanged"},
		{name: "ambiguous target", target: imageA, before: testStatus(imageA, imageA, "", false, false), err: "StateChanged"},
		{name: "no previous image", target: imageB, before: testStatus(imageA, "", "", false, false), err: "StateChanged"},
		{name: "warning needed for either direction", target: imageA, before: queuedWithStage, err: "StateChanged"},
		{name: "satisfied order but an unlocked stage would apply", target: imageB, before: queuedWithStage, consent: imageC, err: "StateChanged"},
		{name: "already queued with a download-only stage", target: imageB, before: testStatus(imageA, imageB, imageC, true, true), result: rollbackResult{RollbackQueued: true}},
		{name: "a stage arrived after the client read status", target: imageB, before: withStage, err: "StateChanged"},
		{name: "stage changed after warning", target: imageB, before: withStage, consent: imageD, err: "StateChanged"},
		{name: "confirmed stage is discarded", target: imageB, before: withStage, consent: imageC, after: queued, toggle: ":", result: rollbackResult{RollbackQueued: true, Changed: true, DiscardedStagedUpdate: true}},
		{name: "confirmed stage went away", target: imageB, before: old, consent: imageC, after: queued, toggle: ":", result: rollbackResult{RollbackQueued: true, Changed: true}},
		{name: "failed toggle still reads back, never retries", target: imageB, before: old, after: queued, toggle: "exit 1", err: "Failed"},
		{name: "open failure after toggle", target: imageB, before: old, after: queued, toggle: ":", err: "Failed", flushFailure: "open"},
		{name: "syncfs failure after toggle", target: imageB, before: old, after: queued, toggle: ":", err: "Failed", flushFailure: "syncfs"},
		{name: "fsync failure after toggle", target: imageB, before: old, after: queued, toggle: ":", err: "Failed", flushFailure: "fsync"},
		{name: "close failure after toggle", target: imageB, before: old, after: queued, toggle: ":", err: "Failed", flushFailure: "close"},
		{name: "failed toggle and flush", target: imageB, before: old, after: queued, toggle: "exit 1", err: "Failed", flushFailure: "fsync"},
		{name: "already queued but flush failed", target: imageB, before: queued, err: "Failed", flushFailure: "fsync"},
		{name: "missing boot device identity keeps compatibility", target: imageB, before: old, after: queued, toggle: ":", deviceFailure: "read", result: rollbackResult{RollbackQueued: true, Changed: true}},
		{name: "missing PARTUUID link keeps compatibility", target: imageB, before: queued, deviceFailure: "resolve", result: rollbackResult{RollbackQueued: true}},
		{name: "PARTUUID for non-block file is not opened", target: imageB, before: queued, deviceFailure: "not a device", result: rollbackResult{RollbackQueued: true}},
		{name: "located device cannot be opened", target: imageB, before: old, after: queued, toggle: ":", err: "Failed", deviceFailure: "open"},
		{name: "device inspection failure closes descriptor", target: imageB, before: queued, err: "Failed", deviceFailure: "inspect"},
		{name: "device identity changes after lookup", target: imageB, before: queued, err: "Failed", deviceFailure: "changed"},
		{name: "block device fsync failure after toggle", target: imageB, before: old, after: queued, toggle: ":", err: "Failed", deviceFailure: "fsync"},
		{name: "already queued but block device fsync failed", target: imageB, before: queued, err: "Failed", deviceFailure: "fsync"},
		{name: "block device close failure", target: imageB, before: queued, err: "Failed", deviceFailure: "close"},
		{name: "zero exit but order unchanged", target: imageB, before: old, after: old, toggle: ":", err: "Failed"},
		{name: "zero exit but target changed", target: imageB, before: old, after: testStatus(imageA, imageD, "", true, false), toggle: ":", err: "Failed"},
		{name: "zero exit but stage still present", target: imageB, before: withStage, consent: imageC, after: queuedWithStage, toggle: ":", err: "Failed"},
		{name: "zero exit but post status malformed", target: imageB, before: old, after: `{"status":null}`, toggle: ":", err: "Failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := []string{statusScript(tc.before)}
			if tc.after != "" {
				reads = append(reads, statusScript(tc.after))
			}
			var calls []string
			var toggleCmd *exec.Cmd
			toggle := func(ctx context.Context) *exec.Cmd {
				if tc.toggle == "" {
					t.Error("unexpected bootc rollback")
				}
				toggleCmd = exec.CommandContext(ctx, "/bin/sh", "-c", tc.toggle)
				return toggleCmd
			}
			r := fakeRollback(t, testutil.TrustedTempDir(t), reads, toggle)
			command := r.command
			r.command = func(ctx context.Context, args ...string) *exec.Cmd {
				calls = append(calls, args[0])
				return command(ctx, args...)
			}
			const (
				bootFD   = 42
				deviceFD = 43
				dev      = 2049
			)
			devicePath := partUUIDDir + testPartUUID
			deviceOp := func(name string, fd int) error {
				calls = append(calls, "device "+name)
				if fd != deviceFD {
					t.Errorf("device %s used fd %d, want %d", name, fd, deviceFD)
				}
				if name == tc.deviceFailure {
					return unix.EIO
				}
				return nil
			}
			recordSync := func(name string, fd int) error {
				calls = append(calls, name)
				if fd != bootFD {
					t.Errorf("%s used fd %d, want the /boot fd %d", name, fd, bootFD)
				}
				if name == tc.flushFailure {
					return unix.EIO
				}
				return nil
			}
			r.bootSync = bootSyncOps{
				open: func(path string, flags int, _ uint32) (int, error) {
					if path == devicePath {
						if flags != unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC {
							t.Errorf("boot device opened with unexpected flags %#x", flags)
						}
						return deviceFD, deviceOp("open", deviceFD)
					}
					if path != "/boot" || flags != unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC {
						t.Errorf("opened %s with flags %#x, want /boot with an automount-triggering directory open", path, flags)
					}
					if tc.toggle != "" && (toggleCmd == nil || toggleCmd.ProcessState == nil) {
						t.Error("flush began before bootc rollback finished")
					}
					lock, err := lockStager(r.runDir)
					if lock != nil {
						_ = lock.Close()
					}
					if !errors.Is(err, unix.EWOULDBLOCK) {
						t.Errorf("stager lock not held during /boot open: %v", err)
					}
					return bootFD, recordSync("open", bootFD)
				},
				syncfs: func(fd int) error { return recordSync("syncfs", fd) },
				fsync: func(fd int) error {
					if fd == deviceFD {
						return deviceOp("fsync", fd)
					}
					return recordSync("fsync", fd)
				},
				close: func(fd int) error {
					if fd == deviceFD {
						return deviceOp("close", fd)
					}
					return recordSync("close", fd)
				},
				sync: func() { calls = append(calls, "sync") },
				readFile: func(path string) ([]byte, error) {
					calls = append(calls, "read EFI")
					if path != loaderDevicePartUUID {
						t.Errorf("read unexpected EFI variable: %s", path)
					}
					if tc.deviceFailure == "read" {
						return nil, unix.ENOENT
					}
					return testEFIVar(testPartUUID), nil
				},
				stat: func(path string, st *unix.Stat_t) error {
					calls = append(calls, "stat PARTUUID")
					if path != devicePath {
						t.Errorf("looked up %s, want %s", path, devicePath)
					}
					if tc.deviceFailure == "resolve" {
						return unix.ENOENT
					}
					st.Mode, st.Rdev = unix.S_IFBLK, dev
					if tc.deviceFailure == "not a device" {
						st.Mode = unix.S_IFREG
					}
					return nil
				},
				fstat: func(fd int, st *unix.Stat_t) error {
					st.Mode, st.Rdev = unix.S_IFBLK, dev
					if tc.deviceFailure == "changed" {
						st.Rdev++
					}
					return deviceOp("inspect", fd)
				},
			}
			var journal bytes.Buffer
			c := serveTest(t, service{rollback: r, journal: log.New(&journal, "", 0)})
			c.send(t, rollbackCall(tc.target, tc.consent, false))
			got := c.read(t)
			wantErr := tc.err
			if wantErr != "" {
				wantErr = interfaceName + "." + wantErr
			}
			if got.Continues || got.Error != wantErr || got.Parameters.rollbackResult != tc.result {
				t.Errorf("reply = %+v, want %q and %+v", got, wantErr, tc.result)
			}
			if err := c.end(t); err != nil {
				t.Fatal(err)
			}
			wantCalls := []string{"status"}
			if tc.toggle != "" {
				wantCalls = append(wantCalls, "rollback")
			}
			if tc.toggle != "" || tc.err == "" || tc.flushFailure != "" || tc.deviceFailure != "" {
				wantCalls = append(wantCalls, "open")
				if tc.flushFailure != "open" {
					wantCalls = append(wantCalls, "syncfs", "fsync", "close")
				}
				if tc.toggle != "" {
					wantCalls = append(wantCalls, "status")
				}
				wantCalls = append(wantCalls, "sync", "read EFI")
				if tc.deviceFailure != "read" {
					wantCalls = append(wantCalls, "stat PARTUUID")
					if tc.deviceFailure != "resolve" && tc.deviceFailure != "not a device" {
						wantCalls = append(wantCalls, "device open")
						if tc.deviceFailure != "open" {
							wantCalls = append(wantCalls, "device inspect")
							if tc.deviceFailure != "inspect" && tc.deviceFailure != "changed" {
								wantCalls = append(wantCalls, "device fsync")
							}
							wantCalls = append(wantCalls, "device close")
						}
					}
				}
			}
			if !slices.Equal(calls, wantCalls) {
				t.Errorf("calls = %v, want %v", calls, wantCalls)
			}
			skipped := tc.deviceFailure == "read" || tc.deviceFailure == "resolve" || tc.deviceFailure == "not a device"
			if strings.Contains(journal.String(), "boot device cache flush skipped") != skipped {
				t.Errorf("unexpected discovery diagnostic (want skipped: %t): %s", skipped, journal.String())
			}
			if tc.flushFailure != "" || (tc.deviceFailure != "" && !skipped) {
				if msg := got.Parameters.Message; !strings.Contains(msg, "may not have been saved") ||
					!strings.Contains(msg, "Restart normally") || strings.Contains(msg, "/boot") || strings.Contains(msg, devicePath) {
					t.Errorf("flush failure did not give restart advice without leaking diagnostics: %q", msg)
				}
			}
			if tc.flushFailure != "" {
				if !strings.Contains(journal.String(), tc.flushFailure+" /boot: "+unix.EIO.Error()) {
					t.Errorf("journal missing flush failure diagnostic: %s", journal.String())
				}
			}
			c.eof(t)
		})
	}
}

func TestRollbackFailsClosedOnUnreadableStatus(t *testing.T) {
	for _, script := range []string{
		`exit 1`, `printf '%1048577s' ''`, statusScript(`{"status":{"rollbackQueued":"false"}}`),
		statusScript(`{"status":{"rollbackQueued":null}}`),
		statusScript(fmt.Sprintf(`{"status":{"booted":{"image":{"imageDigest":%q}},"rollbackQueued":false}}`, imageA)),
		statusScript(fmt.Sprintf(`{"status":{"booted":{"image":{"imageDigest":%q}},"staged":{},"rollbackQueued":false}}`, imageA)),
	} {
		t.Run(script, func(t *testing.T) {
			c := serveTest(t, service{rollback: fakeRollback(t, testutil.TrustedTempDir(t), []string{script}, nil)})
			c.send(t, rollbackCall(imageB, "", false))
			if got := c.read(t); got.Error != interfaceName+".Failed" {
				t.Errorf("reply = %+v, want Failed", got)
			}
			if err := c.end(t); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRollbackSurvivesDisconnectAndReplayDoesNotToggle(t *testing.T) {
	dir := testutil.TrustedTempDir(t)
	startedFile := filepath.Join(dir, "started")
	releaseFile := filepath.Join(dir, "release")
	t.Cleanup(func() { _ = os.WriteFile(releaseFile, nil, 0o600) })
	before := statusScript(testStatus(imageA, imageB, imageC, false, true))
	after := statusScript(testStatus(imageA, imageB, "", true, false))
	r := fakeRollback(t, dir, []string{before, after}, func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", `touch "$1"; for i in $(seq 1 500); do
			if [ -f "$2" ]; then exit 0; fi; sleep .02; done; exit 1`, "rollback-test", startedFile, releaseFile)
	})
	var firstCalls []string
	command := r.command
	r.command = func(ctx context.Context, args ...string) *exec.Cmd {
		firstCalls = append(firstCalls, args[0])
		return command(ctx, args...)
	}
	call := rollbackCall(imageB, imageC, true)
	first := serveTest(t, service{rollback: r})
	first.send(t, call)
	started(t, dir)
	_ = first.Close()

	// While the authorized toggle runs, neither another user nor the timer can
	// take the lock. The second call cannot read status, let alone run bootc.
	second := serveTest(t, service{rollback: fakeRollback(t, dir, nil, nil)})
	second.send(t, call)
	if got := second.read(t); got.Error != interfaceName+".Busy" {
		t.Errorf("concurrent call got %+v, want Busy", got)
	}
	if err := second.end(t); err != nil {
		t.Fatal(err)
	}
	record(t, dir, "release")
	if err := first.end(t); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(firstCalls, []string{"status", "rollback", "status"}) {
		t.Errorf("first call ran bootc %v, want toggle plus both checks", firstCalls)
	}
	// The completed toggle was checked despite the lost connection. A replay
	// sees the same queued image under the lock, not a fresh toggle request.
	r.command = fakeRollback(t, dir, []string{after}, nil).command
	third := serveTest(t, service{rollback: r})
	third.send(t, call)
	if got := third.read(t); got.Error != "" || got.Parameters.rollbackResult != (rollbackResult{RollbackQueued: true}) {
		t.Errorf("replay got %+v, want unchanged queued rollback", got)
	}
	if err := third.end(t); err != nil {
		t.Fatal(err)
	}
}

func TestRollbackDoesNotStartToggleAfterDisconnectDuringStatus(t *testing.T) {
	dir := testutil.TrustedTempDir(t)
	caller := make(chan *client, 1)
	r := fakeRollback(t, dir, []string{statusScript(testStatus(imageA, imageB, "", false, false))}, func(ctx context.Context) *exec.Cmd {
		_ = (<-caller).Close()
		return exec.CommandContext(ctx, "/bin/touch", filepath.Join(dir, "toggled"))
	})
	c := serveTest(t, service{rollback: r})
	caller <- c
	c.send(t, rollbackCall(imageB, "", false))
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "toggled")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("bootc rollback started after disconnect: %v", err)
	}
}

func TestRollbackBusyWithShellFlock(t *testing.T) {
	dir := testutil.TrustedTempDir(t)
	// The timer and snosi-stream open the lock the same way as this shell.
	lock := shell(`exec 9>"$1/update-stage.lock"; flock -n 9 || exit 1; : >"$1/started"; read -r _`, dir)()
	stdin, err := lock.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close(); _ = lock.Wait() }()
	started(t, dir)
	c := serveTest(t, service{rollback: fakeRollback(t, dir, nil, nil)})
	c.send(t, rollbackCall(imageB, "", false))
	if got := c.read(t); got.Error != interfaceName+".Busy" {
		t.Errorf("reply = %+v, want Busy", got)
	}
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
}

func TestStagerLockRefusesUnsafePaths(t *testing.T) {
	for name, setup := range map[string]func(string) error{
		"symlink directory": func(dir string) error { return os.Symlink(filepath.Dir(dir), dir) },
		"writable directory": func(dir string) error {
			if err := os.Mkdir(dir, 0o755); err != nil {
				return err
			}
			return os.Chmod(dir, 0o777)
		},
		"symlink lock": func(dir string) error {
			if err := os.Mkdir(dir, 0o755); err != nil {
				return err
			}
			return os.Symlink("missing", filepath.Join(dir, stageLock))
		},
		"pipe lock": func(dir string) error {
			if err := os.Mkdir(dir, 0o755); err != nil {
				return err
			}
			return unix.Mkfifo(filepath.Join(dir, stageLock), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "snosi")
			if err := setup(dir); err != nil {
				t.Fatal(err)
			}
			c := serveTest(t, service{rollback: fakeRollback(t, dir, nil, nil)})
			c.send(t, rollbackCall(imageB, "", false))
			if got := c.read(t); got.Error != interfaceName+".Failed" {
				t.Errorf("reply = %+v, want Failed", got)
			}
			if err := c.end(t); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBootcCommandUsesFixedExecutableAndEnvironment(t *testing.T) {
	t.Setenv("PATH", "/caller/bin")
	t.Setenv("BOOTC_LOG", "/caller/log")
	for _, args := range [][]string{{"status", "--format", "json"}, {"rollback"}} {
		cmd := bootcCommand(t.Context(), args...)
		if cmd.Path != "/usr/bin/bootc" || !slices.Equal(cmd.Args, append([]string{cmd.Path}, args...)) || cmd.Dir != "/" ||
			cmd.Stdin != nil || len(cmd.ExtraFiles) != 0 || !slices.Equal(cmd.Env, []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "LC_ALL=C.UTF-8"}) {
			t.Errorf("bootc command = %+v", cmd)
		}
	}
}

func TestRollbackErrorsKeepRawOutputOffWire(t *testing.T) {
	var journal bytes.Buffer
	c := serveTest(t, service{
		journal: log.New(&journal, "", 0),
		rollback: fakeRollback(t, testutil.TrustedTempDir(t), []string{
			`echo 'diagnostic https://user:secret@example.test/' >&2; echo bad-json`,
		}, nil),
	})
	c.send(t, rollbackCall(imageB, "", false))
	got := c.read(t)
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
	if got.Error != interfaceName+".Failed" || strings.Contains(got.Parameters.Message, "bad-json") ||
		strings.Contains(journal.String(), "secret") || !strings.Contains(journal.String(), "diagnostic [URL removed]") {
		t.Errorf("reply = %+v, journal = %q", got, journal.String())
	}
}
