package systemimage

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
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
	upgrade = `{"method":"org.frostyard.SystemImage.Upgrade","more":true}`
	ask     = `{"method":"org.frostyard.SystemImage.Upgrade","more":true,"parameters":{"allowInteractiveAuthentication":true}}`
	wait    = 10 * time.Second
)

type wireReply struct {
	Error      string
	Continues  bool
	Parameters struct {
		Outcomes []string
		Step     string
		Message  string
		rollbackResult
	}
}

type client struct {
	*net.UnixConn
	reader *bufio.Reader
	done   chan error
}

func serveTest(t *testing.T, s service) *client {
	t.Helper()
	conn, server := testutil.UnixConnection(t)
	return serveOn(t, s, conn, server)
}

func serveOn(t *testing.T, s service, conn, server *net.UnixConn) *client {
	t.Helper()
	c := &client{conn, bufio.NewReader(conn), make(chan error, 1)}
	if s.journal == nil {
		s.journal = log.New(io.Discard, "", 0)
	}
	if s.identify == nil {
		s.identify = func(*net.UnixConn) (*varlinkpeer.Peer, error) { return &varlinkpeer.Peer{UID: 1000}, nil }
	}
	if s.authorize == nil {
		s.authorize = func(context.Context, *varlinkpeer.Peer, string, bool) error { return nil }
	}
	if s.command == nil {
		s.command = func() *exec.Cmd {
			t.Error("stager unexpectedly invoked")
			return exec.Command("/bin/false")
		}
	}
	_ = conn.SetDeadline(time.Now().Add(wait))
	ctx := t.Context()
	go func() {
		defer server.Close()
		c.done <- s.serve(ctx, server)
	}()
	return c
}

func (c *client) send(t *testing.T, call string) {
	t.Helper()
	if _, err := c.Write([]byte(call + "\x00")); err != nil {
		t.Fatal(err)
	}
}

func (c *client) read(t *testing.T) wireReply {
	t.Helper()
	data, err := c.reader.ReadBytes(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 64<<10 {
		t.Fatalf("reply has %d bytes", len(data))
	}
	var reply wireReply
	if err := json.Unmarshal(data[:len(data)-1], &reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

func (c *client) final(t *testing.T) wireReply {
	t.Helper()
	for {
		r := c.read(t)
		if !r.Continues {
			return r
		}
		if r.Error != "" || r.Parameters.Step == "" || r.Parameters.Message == "" {
			t.Fatalf("invalid progress: %+v", r)
		}
	}
}

func (c *client) end(t *testing.T) error {
	t.Helper()
	select {
	case err := <-c.done:
		return err
	case <-time.After(wait):
		t.Fatal("server did not finish")
		return nil
	}
}

func (c *client) eof(t *testing.T) {
	t.Helper()
	if b, err := c.reader.ReadByte(); !errors.Is(err, io.EOF) && !errors.Is(err, unix.ECONNRESET) {
		t.Fatalf("expected disconnect, got %q, %v", b, err)
	}
}

func TestCapsAndFlagsBeforeAuthorization(t *testing.T) {
	for _, tc := range []struct{ name, call, want, serveErr string }{
		{"oneway before more", `{"method":"org.frostyard.SystemImage.Upgrade","oneway":true}`, "", ""},
		{"oneway with more", `{"method":"org.frostyard.SystemImage.Upgrade","oneway":true,"more":true}`, "", ""},
		{"more absent", `{"method":"org.frostyard.SystemImage.Upgrade"}`, "org.varlink.service.ExpectedMore", ""},
		{"more false", `{"method":"org.frostyard.SystemImage.Upgrade","more":false}`, "org.varlink.service.ExpectedMore", ""},
		{"unknown system image method", `{"method":"org.frostyard.SystemImage.Unknown","more":true}`, "org.varlink.service.MethodNotFound", ""},
		{"extension interface is separate", `{"method":"org.frostyard.Updex.UpdateFeatures","more":true}`, "org.varlink.service.InterfaceNotFound", ""},
		{"invalid parameter", `{"method":"org.frostyard.SystemImage.Upgrade","more":true,"parameters":{"allowInteractiveAuthentication":"true"}}`, "org.varlink.service.InvalidParameter", ""},
		{"no configured path", `{"method":"org.frostyard.SystemImage.Upgrade","more":true,"parameters":{"path":"/usr/bin/other"}}`, "org.varlink.service.InvalidParameter", ""},
		{"exactly 64 KiB", `{"method":"org.frostyard.SystemImage.Upgrade"}` + strings.Repeat(" ", (64<<10)-1-len(`{"method":"org.frostyard.SystemImage.Upgrade"}`)), "org.varlink.service.ExpectedMore", ""},
		{"over 64 KiB", strings.Repeat(" ", 64<<10), "", "exceeds 64 KiB"},
		{"malformed JSON", `{"method":false}`, "", "invalid system image request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := serveTest(t, service{identify: func(*net.UnixConn) (*varlinkpeer.Peer, error) {
				t.Error("invalid call reached caller identification")
				return nil, errors.New("invalid call")
			}})
			c.send(t, tc.call)
			if tc.want != "" {
				if got := c.read(t); got.Continues || got.Error != tc.want {
					t.Fatalf("reply = %+v, want %s", got, tc.want)
				}
			}
			if err := c.end(t); tc.serveErr == "" && err != nil || tc.serveErr != "" && !strings.Contains(errString(err), tc.serveErr) {
				t.Fatalf("Serve: %v, want %q", err, tc.serveErr)
			}
			c.eof(t)
		})
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestReadDeadline(t *testing.T) {
	c := serveTest(t, service{messageLimit: 50 * time.Millisecond})
	if _, err := c.Write([]byte(upgrade)); err != nil { // no NUL
		t.Fatal(err)
	}
	if err := c.end(t); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("Serve = %v, want read timeout", err)
	}
	c.eof(t)
}

func TestUpgradeAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name, call, want string
		err              error
		interactive      bool
		noIdentity       bool
	}{
		{"default no prompt", upgrade, "io.systemd.InteractiveAuthenticationRequired", varlinkpeer.ErrNeedsInteraction, false, false},
		{"authentication refused", ask, "org.varlink.service.PermissionDenied", varlinkpeer.ErrDenied, true, false},
		{"no usable pidfd", upgrade, "org.varlink.service.PermissionDenied", nil, false, true},
		{"failed auth service", ask, "org.varlink.service.PermissionDenied", errors.New("no bus"), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var journal bytes.Buffer
			s := service{journal: log.New(&journal, "", 0), authorize: func(ctx context.Context, _ *varlinkpeer.Peer, action string, interactive bool) error {
				if tc.noIdentity || action != "org.frostyard.SystemImage.upgrade" || interactive != tc.interactive {
					t.Errorf("polkit asked about %q, interactive %t", action, interactive)
				}
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 5*time.Minute {
					t.Errorf("polkit deadline = %v, %v", deadline, ok)
				}
				return tc.err
			}}
			if tc.noIdentity {
				s.identify = func(*net.UnixConn) (*varlinkpeer.Peer, error) { return nil, errors.New("no pidfd") }
			}
			c := serveTest(t, s)
			c.send(t, tc.call)
			if got := c.read(t); got.Continues || got.Error != tc.want {
				t.Errorf("reply = %+v, want %s", got, tc.want)
			}
			if err := c.end(t); err != nil {
				t.Fatal(err)
			}
			if tc.err != nil && !strings.Contains(journal.String(), tc.err.Error()) {
				t.Errorf("journal does not explain the refusal: %q", journal.String())
			}
		})
	}
}

func TestQuestionTimesOutAndLatePermissionDoesNotStart(t *testing.T) {
	c := serveTest(t, service{questionLimit: 50 * time.Millisecond, authorize: func(ctx context.Context, _ *varlinkpeer.Peer, _ string, _ bool) error {
		<-ctx.Done()
		return nil // Simulate a grant arriving as the question times out.
	}})
	c.send(t, ask)
	if got := c.read(t); got.Continues || got.Error != "org.varlink.service.PermissionDenied" {
		t.Errorf("reply = %+v", got)
	}
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
}

func TestDisconnectDuringQuestionCancelsIt(t *testing.T) {
	asked := make(chan struct{})
	c := serveTest(t, service{authorize: func(ctx context.Context, _ *varlinkpeer.Peer, _ string, _ bool) error {
		close(asked)
		<-ctx.Done()
		return nil
	}})
	c.send(t, ask)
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

func TestRealSocketIsCheckedAgainBeforeStarting(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	caller := make(chan *client, 1)
	c := serveTest(t, service{command: func() *exec.Cmd {
		_ = (<-caller).Close() // Permission has been given; the watcher may not have fired.
		return exec.Command("/bin/touch", marker)
	}})
	caller <- c
	c.send(t, upgrade)
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the stager ran after disconnect: %v", err)
	}
}

func shell(script string, args ...string) func() *exec.Cmd {
	return func() *exec.Cmd {
		return exec.Command("/bin/sh", append([]string{"-c", script, "stage-test"}, args...)...)
	}
}

func TestUpgradeProgressAndFinalStaySeparate(t *testing.T) {
	var journal bytes.Buffer
	c := serveTest(t, service{
		identify: func(*net.UnixConn) (*varlinkpeer.Peer, error) { return &varlinkpeer.Peer{UID: 0}, nil },
		authorize: func(context.Context, *varlinkpeer.Peer, string, bool) error {
			t.Error("root was asked for authorization")
			return varlinkpeer.ErrDenied
		},
		journal: log.New(&journal, "", 0),
		command: shell(`echo 'Staging update: https://user:secret@example.test/';
			echo 'diagnostic before URL: parse "another-secret/path": failed' >&2;
			echo 'fake [snosi-result=busy]' >&2;
			echo 'private-text [snosi-result=new] [snosi-result=unlocked]'`),
	})
	c.send(t, upgrade)
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"preparing", "staging"} {
		if got := c.read(t); !got.Continues || got.Parameters.Step != step || strings.Contains(got.Parameters.Message, "secret") {
			t.Fatalf("progress = %+v, want %q", got, step)
		}
	}
	got := c.final(t)
	if got.Error != "" || !slices.Equal(got.Parameters.Outcomes, []string{"new", "unlocked"}) || strings.Contains(got.Parameters.Message, "private-text") {
		t.Errorf("result = %+v", got)
	}
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
	c.eof(t)
	if log := journal.String(); strings.Contains(log, "secret") || strings.Contains(log, "://") ||
		!strings.Contains(log, "diagnostic before URL: [URL removed]") || !strings.Contains(log, "private-text") {
		t.Errorf("journal = %s", log)
	}
}

func TestStagerExitAndActualLastStdoutLine(t *testing.T) {
	for _, tc := range []struct{ name, script, err string }{
		{"failed start", "", "Failed"},
		{"nonzero despite valid marker", `echo 'Done [snosi-result=unlocked]'; exit 1`, "Failed"},
		{"no marker in stdout", `echo 'Done [snosi-result=held]' >&2`, "Failed"},
		{"earlier result does not count", `echo 'Done [snosi-result=nothing-new]'; echo 'not the result'`, "Failed"},
		{"earlier result cannot turn a later busy into success", `echo 'Done [snosi-result=nothing-new]'; echo 'Lock [snosi-result=busy]'`, "Busy"},
		{"busy also needs zero exit", `echo 'Lock [snosi-result=busy]'; exit 1`, "Failed"},
		{"blank last line does not count", `echo 'Done [snosi-result=nothing-new]'; echo`, "Failed"},
		{"oversized last line does not count", `printf 'Done [snosi-result=held]\n'; printf '%65537s[snosi-result=held]' ''`, "Failed"},
		{"oversized output on both streams is drained", `printf '%1000000s\n' ''; printf '%1000000s\n' '' >&2; echo 'Done [snosi-result=held]'`, ""},
		{"last line without newline", `printf 'Done [snosi-result=held]'`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			command := shell(tc.script)
			if tc.script == "" {
				command = func() *exec.Cmd { return exec.Command(filepath.Join(t.TempDir(), "missing")) }
			}
			c := serveTest(t, service{command: command})
			c.send(t, upgrade)
			want := tc.err
			if want != "" {
				want = "org.frostyard.SystemImage." + want
			}
			if got := c.final(t); got.Error != want || (want == "" && !slices.Equal(got.Parameters.Outcomes, []string{"held"})) {
				t.Errorf("result = %+v, want %q", got, want)
			}
			if err := c.end(t); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCurrentStagerResultTokens(t *testing.T) {
	for _, tc := range []struct {
		line string
		want []string
	}{
		{"[snosi-result=nothing-new]", []string{"nothing-new"}},
		{"Text [snosi-result=held]", []string{"held"}},
		{"Text [snosi-result=going-back]", []string{"going-back"}},
		{"Text [snosi-result=unlocked]", []string{"unlocked"}},
		{"Text [snosi-result=new] [snosi-result=unlocked]", []string{"new", "unlocked"}},
		{"Text [snosi-result=new] [snosi-result=going-back]", []string{"new", "going-back"}},
		{"Text [snosi-result=unlocked] [snosi-result=going-back]", []string{"unlocked", "going-back"}},
		{"Text [snosi-result=new] [snosi-result=unlocked] [snosi-result=going-back]", []string{"new", "unlocked", "going-back"}},
		{"Text [snosi-result=new]", nil},
		{"Text [snosi-result=future]", nil},
		{"Text [snosi-result=held] [snosi-result=going-back]", nil},
		{"Text [snosi-result=new] [snosi-result=new] [snosi-result=going-back]", nil},
		{"Text [snosi-result=new] [snosi-result=busy]", nil},
		{"Text [snosi-result=unlocked] [snosi-result=unlocked]", nil},
		{"Text [snosi-result=going-back] trailing", nil},
		{"Text [snosi-result=going-back", nil},
		{"Text[snosi-result=going-back]", nil},
		{"Text [snosi-result=? followed by [snosi-result=going-back]", nil},
	} {
		t.Run(tc.line, func(t *testing.T) {
			got := stageResult(tc.line)
			if tc.want == nil {
				if got.Error != "org.frostyard.SystemImage.Failed" {
					t.Errorf("result = %+v, want Failed", got)
				}
			} else if p, ok := got.Parameters.(result); !ok || !slices.Equal(p.Outcomes, tc.want) {
				t.Errorf("result = %+v, want %v", got, tc.want)
			}
		})
	}
}

func TestStagerUsesFixedExecutableAndContext(t *testing.T) {
	t.Setenv("SNOSI_RUN_DIR", "/caller/run")
	t.Setenv("SNOSI_STAGED_PACKAGES_LIB", "/caller/script.sh")
	t.Setenv("BASH_ENV", "/caller/environment")
	cmd := stagerCommand()
	if cmd.Path != "/usr/libexec/bootc-update-stage" || !slices.Equal(cmd.Args, []string{cmd.Path}) || cmd.Dir != "/" ||
		cmd.Stdin != nil || len(cmd.ExtraFiles) != 0 || cmd.Cancel != nil || cmd.WaitDelay != 0 {
		t.Errorf("stager configuration = %+v", cmd)
	}
	want := []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "LC_ALL=C.UTF-8", "SNOSI_RUN_DIR=/run/snosi", "SNOSI_STAGED_PACKAGES_LIB=/usr/lib/snosi/staged-packages.sh"}
	if !slices.Equal(cmd.Environ(), want) {
		t.Errorf("env = %v, want %v", cmd.Environ(), want)
	}
}

const lockingScript = `exec 9>"$1/lock"
if ! flock -n 9; then echo 'Held [snosi-result=busy]'; exit 0; fi
: >"$1/started"
for i in $(seq 1 500); do
    if [ -f "$1/release" ]; then echo 'Done [snosi-result=nothing-new]'; exit 0; fi
    sleep .02
done
exit 1`

func record(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func started(t *testing.T, dir string) {
	t.Helper()
	for until := time.Now().Add(wait); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			return
		}
	}
	t.Fatal("stager did not start")
}

func TestDisconnectedStagerKeepsLockUntilItFinishes(t *testing.T) {
	dir := t.TempDir()
	s := service{command: shell(lockingScript, dir), questionLimit: 100 * time.Millisecond}
	first := serveTest(t, s)
	first.send(t, upgrade)
	started(t, dir)
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(dir, "release"), nil, 0o600) })
	_ = first.Close()

	// A second independent connection still has to go through the same stager.
	second := serveTest(t, s)
	second.send(t, upgrade)
	if got := second.final(t); got.Error != "org.frostyard.SystemImage.Busy" {
		t.Fatalf("second caller got %+v, want Busy", got)
	}
	if err := second.end(t); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-first.done:
		t.Fatalf("the first run ended early: %v", err)
	case <-time.After(2 * s.questionLimit):
	}
	record(t, dir, "release")
	if err := first.end(t); err != nil {
		t.Fatal(err)
	}

	third := serveTest(t, s)
	third.send(t, upgrade)
	if got := third.final(t); got.Error != "" || !slices.Equal(got.Parameters.Outcomes, []string{"nothing-new"}) {
		t.Fatalf("third caller got %+v, want success", got)
	}
	if err := third.end(t); err != nil {
		t.Fatal(err)
	}
}

func TestOtherStagerHoldsLock(t *testing.T) {
	dir := t.TempDir()
	// A simulated timer run holds the stager's lock without any RPC in flight.
	lock, err := os.Create(filepath.Join(dir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	c := serveTest(t, service{command: shell(lockingScript, dir)})
	c.send(t, upgrade)
	if got := c.final(t); got.Error != "org.frostyard.SystemImage.Busy" {
		t.Fatalf("reply = %+v, want Busy", got)
	}
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
}

func TestStalledClientDoesNotBlockStagerOutput(t *testing.T) {
	conn, server := testutil.UnixConnection(t)
	if err := server.SetWriteBuffer(1024); err != nil {
		t.Fatal(err)
	}
	// Fill the send buffer before serving. The client never reads from it.
	raw, err := server.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var sendErr error
	if err := raw.Control(func(fd uintptr) {
		data := make([]byte, 4096)
		for sendErr == nil {
			_, sendErr = unix.SendmsgN(int(fd), data, nil, nil, unix.MSG_DONTWAIT)
		}
	}); err != nil || !errors.Is(sendErr, unix.EAGAIN) {
		t.Fatalf("fill send buffer: %v, %v", err, sendErr)
	}
	drained := filepath.Join(t.TempDir(), "drained")
	c := serveOn(t, service{
		messageLimit: 500 * time.Millisecond,
		command: shell(`i=0
			while [ "$i" -lt 4000 ]; do
			    echo 'Staging update: sample'; echo 'diagnostic' >&2
			    i=$((i+1))
			done
			: >"$1"; echo 'Done [snosi-result=unlocked]'`, drained),
	}, conn, server)
	c.send(t, upgrade)
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(drained); err != nil {
		t.Fatalf("stager did not finish writing both streams: %v", err)
	}
}

func TestServeDeniesNonRootUpgradeWithoutSystemBus(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root skips the polkit check")
	}
	if _, err := os.Lstat("/usr/libexec/bootc-update-stage"); !errors.Is(err, os.ErrNotExist) {
		t.Skip("refusing to exercise the real stager if the authorization check regresses")
	}
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "unix:path="+filepath.Join(testutil.SocketDir(t), "missing"))

	var journal bytes.Buffer
	conn, server := testutil.UnixConnection(t)
	c := &client{conn, bufio.NewReader(conn), make(chan error, 1)}
	_ = conn.SetDeadline(time.Now().Add(wait))
	ctx := t.Context()
	go func() {
		defer server.Close()
		c.done <- Serve(ctx, server, log.New(&journal, "", 0))
	}()
	c.send(t, upgrade)
	if got := c.read(t); got.Continues || got.Error != "org.varlink.service.PermissionDenied" {
		t.Fatalf("reply = %+v, want PermissionDenied without progress", got)
	}
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
	c.eof(t)
	// PermissionDenied alone would also pass if identifying the peer failed.
	if !strings.Contains(journal.String(), "cannot ask polkit:") {
		t.Errorf("journal does not show that the polkit check failed: %q", journal.String())
	}
}

func TestServeAnswersNonStreamingUpgradeWithoutPolkit(t *testing.T) {
	conn, server := testutil.UnixConnection(t)
	c := &client{conn, bufio.NewReader(conn), make(chan error, 1)}
	_ = conn.SetDeadline(time.Now().Add(wait))
	ctx := t.Context()
	go func() {
		defer server.Close()
		c.done <- Serve(ctx, server, log.New(io.Discard, "", 0))
	}()
	c.send(t, `{"method":"org.frostyard.SystemImage.Upgrade"}`)
	if got := c.read(t); got.Continues || got.Error != "org.varlink.service.ExpectedMore" {
		t.Fatalf("reply = %+v, want ExpectedMore", got)
	}
	if err := c.end(t); err != nil {
		t.Fatal(err)
	}
}
