package varlinkpeer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"github.com/frostyard/updex/v2/internal/testutil"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// polkitAnswers holds recorded answers of a real polkit.
type polkitAnswers struct {
	Answers map[string]struct {
		Authorized bool              `json:"authorized"`
		Challenge  bool              `json:"challenge"`
		Details    map[string]string `json:"details"`
	} `json:"answers"`
	Errors map[string]struct{ Name, Message string } `json:"errors"`
}

func readPolkitAnswers(t *testing.T) polkitAnswers {
	t.Helper()
	data, err := os.ReadFile("testdata/polkit-answers.json")
	if err != nil {
		t.Fatal(err)
	}
	var answers polkitAnswers
	if err := json.Unmarshal(data, &answers); err != nil {
		t.Fatal(err)
	}
	return answers
}

// authority stands in for polkit on a private bus and replays its answers.
type authority struct {
	bus      *dbus.Conn
	answer   polkitResult
	err      *dbus.Error
	hold     bool // keep the question open
	requests chan polkitRequest
}

type polkitRequest struct {
	subject polkitSubject
	action  string
	flags   uint32
	sender  dbus.Sender
}

func (a *authority) CheckAuthorization(sender dbus.Sender, subject polkitSubject, action string, _ map[string]string, flags uint32, _ string) (polkitResult, *dbus.Error) {
	a.requests <- polkitRequest{subject, action, flags, sender}
	if a.hold {
		<-a.bus.Context().Done()
	}
	return a.answer, a.err
}

// startAuthority starts a private message bus, makes it the system bus of this
// test and puts a on it.
func startAuthority(t *testing.T, a *authority) {
	t.Helper()
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon is not installed")
	}
	address := "unix:path=" + filepath.Join(testutil.SocketDir(t), "bus")
	cmd := exec.Command(daemon, "--session", "--nofork", "--nopidfile", "--address="+address, "--print-address")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
		t.Fatalf("dbus-daemon did not start: %v", err)
	}
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", address)
	if a == nil {
		return
	}
	a.requests = make(chan polkitRequest, 1)
	if a.bus, err = dbus.Connect(address); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.bus.Close() })
	if err := a.bus.Export(a, "/org/freedesktop/PolicyKit1/Authority", "org.freedesktop.PolicyKit1.Authority"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.bus.RequestName("org.freedesktop.PolicyKit1", dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
}

// testPeer is a caller whose pidfd slot holds some open descriptor.
func testPeer(t *testing.T) *Peer {
	t.Helper()
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return &Peer{pidfd: file, PID: 42, UID: 1000}
}

func TestPolkitAnswers(t *testing.T) {
	recorded := readPolkitAnswers(t)
	want := map[string]error{
		"allowed":           nil,
		"refused by policy": ErrDenied,
		"password needed, interaction not allowed": ErrNeedsInteraction,
		"password needed, no agent":                ErrNeedsInteraction,
		"dismissed":                                ErrDenied,
		"authentication failed":                    ErrDenied,
	}
	if len(recorded.Answers) != len(want) {
		t.Errorf("%d recorded answers, %d expectations", len(recorded.Answers), len(want))
	}
	for name, answer := range recorded.Answers {
		t.Run(name, func(t *testing.T) {
			startAuthority(t, &authority{answer: polkitResult{answer.Authorized, answer.Challenge, answer.Details}})
			wantErr, ok := want[name]
			if err := AskPolkit(t.Context(), testPeer(t), "org.example.Upgrade", true); !ok || !errors.Is(err, wantErr) || (err == nil) != (wantErr == nil) {
				t.Errorf("AskPolkit = %v, want %v", err, wantErr)
			}
		})
	}
	for name, answer := range recorded.Errors {
		t.Run(name, func(t *testing.T) {
			startAuthority(t, &authority{
				answer: polkitResult{Authorized: true},
				err:    dbus.NewError(answer.Name, []any{answer.Message}),
			})
			if err := AskPolkit(t.Context(), testPeer(t), "org.example.Upgrade", true); err == nil || !strings.Contains(err.Error(), answer.Message) {
				t.Errorf("AskPolkit = %v, want an error with %q", err, answer.Message)
			}
		})
	}
}

func TestPolkitMissing(t *testing.T) {
	t.Run("no polkit on the bus", func(t *testing.T) {
		startAuthority(t, nil)
		if err := AskPolkit(t.Context(), testPeer(t), "org.example.Upgrade", true); err == nil {
			t.Error("AskPolkit = nil, want an error")
		}
	})
	t.Run("no bus", func(t *testing.T) {
		t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "unix:path="+filepath.Join(testutil.SocketDir(t), "none"))
		if err := AskPolkit(t.Context(), testPeer(t), "org.example.Upgrade", true); err == nil {
			t.Error("AskPolkit = nil, want an error")
		}
	})
}

// polkit must get the pidfd and the user id, and never a bare process id.
func TestPolkitQuestion(t *testing.T) {
	for interactive, wantFlags := range map[bool]uint32{false: 0, true: 1} {
		a := &authority{}
		startAuthority(t, a)
		_ = AskPolkit(t.Context(), testPeer(t), "org.example.action", interactive)
		request := <-a.requests
		if request.action != "org.example.action" || request.flags != wantFlags {
			t.Errorf("action %s flags %d, want flags %d", request.action, request.flags, wantFlags)
		}
		details := request.subject.Details
		if request.subject.Kind != "unix-process" || len(details) != 2 ||
			details["pidfd"].Signature().String() != "h" ||
			details["uid"].Signature().String() != "i" || details["uid"].Value() != int32(1000) {
			t.Errorf("subject = %v, want a unix-process with exactly pidfd (h) and uid (i) 1000", request.subject)
		}
	}
}

// polkit withdraws an open question when the bus connection that asked it is
// closed.
func TestCancelledQuestionClosesTheBusConnection(t *testing.T) {
	a := &authority{hold: true}
	startAuthority(t, a)
	gone := make(chan *dbus.Signal, 10)
	a.bus.Signal(gone)
	if err := a.bus.AddMatchSignal(dbus.WithMatchMember("NameOwnerChanged")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	p := testPeer(t)
	go func() { result <- AskPolkit(ctx, p, "org.example.Upgrade", true) }()
	request := <-a.requests
	cancel()
	if err := <-result; err == nil {
		t.Error("AskPolkit = nil after a cancellation")
	}
	timeout := time.After(20 * time.Second)
	for {
		select {
		case signal := <-gone:
			if signal.Name == "org.freedesktop.DBus.NameOwnerChanged" && signal.Body[0] == string(request.sender) && signal.Body[2] == "" {
				return
			}
		case <-timeout:
			t.Fatal("the bus connection of the question stayed open")
		}
	}
}
