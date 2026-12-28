// Package varlinkpeer identifies and authorizes peers of local Varlink connections.
package varlinkpeer

import (
	"errors"
	"fmt"
	"math"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// Peer is the process that opened the connection. pidfd is a stable reference
// to it; pid can name another process later, so it is only for the log.
type Peer struct {
	pidfd *os.File // may be nil for a root peer
	PID   int32
	UID   uint32
}

// Close releases the pidfd, if present.
func (p *Peer) Close() {
	if p.pidfd != nil {
		_ = p.pidfd.Close()
	}
}

// Identify reads who opened conn from the kernel. It fails when the kernel
// gives no usable user id, or no pidfd for a peer that is not root.
func Identify(conn *net.UnixConn) (*Peer, error) {
	return identify(conn, false)
}

// IdentifyWithPIDFD requires a kernel pidfd even for root.
func IdentifyWithPIDFD(conn *net.UnixConn) (*Peer, error) {
	return identify(conn, true)
}

func identify(conn *net.UnixConn, requirePIDFD bool) (*Peer, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	p := &Peer{}
	var peerErr error
	err = raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err != nil {
			peerErr = fmt.Errorf("SO_PEERCRED: %w", err)
			return
		}
		p.PID, p.UID = cred.Pid, cred.Uid
		switch {
		case p.UID == 0 && !requirePIDFD:
			return
		case p.UID > math.MaxInt32: // polkit takes the user id as an int32
			peerErr = errors.New("SO_PEERCRED: no usable user id")
			return
		}
		pidfd, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
		if err != nil {
			peerErr = fmt.Errorf("SO_PEERPIDFD: %w", err)
			return
		}
		p.pidfd = os.NewFile(uintptr(pidfd), "peer pidfd")
	})
	if err := errors.Join(err, peerErr); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

// HungUp reports whether the other end of conn has closed it by now, or conn
// cannot be asked. As for WatchHangup, a client that only ended its own
// sending side is still there.
func HungUp(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return true
	}
	gone := true
	err = raw.Control(func(fd uintptr) {
		fds := []unix.PollFd{{Fd: int32(fd)}}
		for {
			n, err := unix.Poll(fds, 0)
			if errors.Is(err, unix.EINTR) {
				continue
			}
			gone = err != nil || n > 0
			return
		}
	})
	return gone || err != nil
}

// WatchHangup returns a channel that is closed when the other end of conn has
// closed it. It reads nothing, so it never takes a byte of the next call. A
// client that only ended its own sending side still waits for the reply and
// does not count as gone. Shut down both directions of conn to release the
// watcher if the peer does not close it.
func WatchHangup(conn *net.UnixConn) (<-chan struct{}, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	fd := -1
	var dupErr error
	err = raw.Control(func(connFD uintptr) {
		fd, dupErr = unix.FcntlInt(connFD, unix.F_DUPFD_CLOEXEC, 0)
	})
	if err := errors.Join(err, dupErr); err != nil {
		return nil, fmt.Errorf("watch connection: %w", err)
	}
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		defer func() { _ = unix.Close(fd) }()
		// No event is asked for: poll always reports POLLHUP and POLLERR.
		fds := []unix.PollFd{{Fd: int32(fd)}}
		for {
			if _, err := unix.Poll(fds, -1); !errors.Is(err, unix.EINTR) {
				return
			}
		}
	}()
	return gone, nil
}
