package varlinkpeer

import (
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/frostyard/updex/v2/internal/testutil"
	"golang.org/x/sys/unix"
)

func TestIdentifyPeer(t *testing.T) {
	_, server := testutil.UnixConnection(t)
	p, err := IdentifyWithPIDFD(server)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if int(p.UID) != os.Getuid() || int(p.PID) != os.Getpid() {
		t.Errorf("Peer = user %d process %d, want %d and %d", p.UID, p.PID, os.Getuid(), os.Getpid())
	}
	info, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", p.pidfd.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^Pid:\s*(\d+)$`).FindSubmatch(info)
	if match == nil || string(match[1]) != strconv.Itoa(os.Getpid()) {
		t.Errorf("the descriptor is no pidfd of process %d:\n%s", os.Getpid(), info)
	}
}

// A socket that nobody connected has no Peer, and the kernel says so with the
// user id -1.
func TestIdentifyPeerRefusesAnUnknownPeer(t *testing.T) {
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(fd), "socket")
	defer func() { _ = file.Close() }()
	conn, err := net.FileConn(file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if p, err := Identify(conn.(*net.UnixConn)); err == nil {
		t.Errorf("Identify = %+v, want an error", p)
	}
}

func TestHangupKeepsHalfClosedClientAndNoticesDisconnect(t *testing.T) {
	client, server := testutil.UnixConnection(t)
	gone, err := WatchHangup(server)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if HungUp(server) {
		t.Fatal("a client that can still read was treated as gone")
	}
	select {
	case <-gone:
		t.Fatal("the watcher left when the client could still read")
	default:
	}
	_ = client.Close()
	if !HungUp(server) {
		t.Error("immediate check missed a closed connection")
	}
	waitForHangup(t, gone)
}

func TestLocalShutdownReleasesWatcher(t *testing.T) {
	_, server := testutil.UnixConnection(t)
	gone, err := WatchHangup(server)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.CloseRead(); err != nil {
		t.Fatal(err)
	}
	if err := server.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	waitForHangup(t, gone)
}

func TestHangupWithoutSocketRefusesToProceed(t *testing.T) {
	_, server := testutil.UnixConnection(t)
	_ = server.Close()
	if !HungUp(server) {
		t.Error("closed descriptor was treated as a live peer")
	}
	if _, err := WatchHangup(server); err == nil {
		t.Error("watcher accepted a closed descriptor")
	}
}

func waitForHangup(t *testing.T, gone <-chan struct{}) {
	t.Helper()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the hang-up watcher did not finish")
	}
}
