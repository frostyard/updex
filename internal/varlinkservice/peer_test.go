package varlinkservice

import (
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

func TestIdentifyPeer(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("polkit is not asked about root, so root has no pidfd here")
	}
	_, server := socketPair(t)
	p, err := identifyPeer(server)
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	if int(p.uid) != os.Getuid() || int(p.pid) != os.Getpid() {
		t.Errorf("peer = user %d process %d, want %d and %d", p.uid, p.pid, os.Getuid(), os.Getpid())
	}
	info, err := os.ReadFile(fmt.Sprintf("/proc/self/fdinfo/%d", p.pidfd))
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^Pid:\s*(\d+)$`).FindSubmatch(info)
	if match == nil || string(match[1]) != strconv.Itoa(os.Getpid()) {
		t.Errorf("the descriptor is no pidfd of process %d:\n%s", os.Getpid(), info)
	}
}

// A socket that nobody connected has no peer, and the kernel says so with the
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
	if p, err := identifyPeer(conn.(*net.UnixConn)); err == nil {
		t.Errorf("identifyPeer = %+v, want an error", p)
	}
}
