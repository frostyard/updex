package varlinkservice

import (
	"errors"
	"fmt"
	"math"
	"net"

	"golang.org/x/sys/unix"
)

// peer is the process that opened the connection. pidfd is a stable reference
// to it; pid can name another process later, so it is only for the log.
type peer struct {
	pidfd int // -1 for root, which polkit is not asked about
	pid   int32
	uid   uint32
}

func (p *peer) close() {
	if p.pidfd >= 0 {
		_ = unix.Close(p.pidfd)
	}
}

// identifyPeer reads who opened conn from the kernel. It fails when the kernel
// gives no usable user id, or no pidfd for a peer that is not root.
func identifyPeer(conn *net.UnixConn) (*peer, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	p := &peer{pidfd: -1}
	var peerErr error
	err = raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err != nil {
			peerErr = fmt.Errorf("SO_PEERCRED: %w", err)
			return
		}
		p.pid, p.uid = cred.Pid, cred.Uid
		switch {
		case p.uid == 0:
			return
		case p.uid > math.MaxInt32: // polkit takes the user id as an int32
			peerErr = errors.New("SO_PEERCRED: no usable user id")
			return
		}
		if p.pidfd, err = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD); err != nil {
			p.pidfd = -1
			peerErr = fmt.Errorf("SO_PEERPIDFD: %w", err)
		}
	})
	if err := errors.Join(err, peerErr); err != nil {
		return nil, err
	}
	return p, nil
}

// hungUp reports whether the other end of conn has closed it by now, or conn
// cannot be asked. As for watchHangup, a client that only ended its own
// sending side is still there.
func hungUp(conn *net.UnixConn) bool {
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

// watchHangup returns a channel that is closed when the other end of conn has
// closed it. It reads nothing, so it never takes a byte of the next call. A
// client that only ended its own sending side still waits for the reply and
// does not count as gone.
func watchHangup(conn *net.UnixConn) (<-chan struct{}, error) {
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
