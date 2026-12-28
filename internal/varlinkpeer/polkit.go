package varlinkpeer

import (
	"context"
	"errors"
	"fmt"

	"github.com/godbus/dbus/v5"
)

const polkitAllowInteraction = uint32(1)

var (
	// ErrDenied means polkit refused the request.
	ErrDenied = errors.New("polkit denied the request")
	// ErrNeedsInteraction means polkit gave a challenge instead of permission.
	ErrNeedsInteraction = errors.New("polkit needs the user to authenticate, and the call does not allow it or no authentication agent is running")
)

type polkitSubject struct {
	Kind    string
	Details map[string]dbus.Variant
}

type polkitResult struct {
	Authorized bool
	Challenge  bool
	Details    map[string]string
}

// AskPolkit returns nil only when polkit allows the action for p. The end of
// ctx closes the bus connection, and polkit then withdraws an open question.
func AskPolkit(ctx context.Context, p *Peer, action string, interactive bool) error {
	if p.pidfd == nil {
		return errors.New("cannot ask polkit without a peer pidfd")
	}
	bus, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("cannot ask polkit: %w", err)
	}
	defer func() { _ = bus.Close() }()
	result, err := checkAuthorization(ctx, bus, p, action, interactive)
	if err != nil {
		return fmt.Errorf("cannot ask polkit: %w", err)
	}
	return result.verdict()
}

func checkAuthorization(ctx context.Context, bus *dbus.Conn, p *Peer, action string, interactive bool) (polkitResult, error) {
	var flags uint32
	if interactive {
		flags = polkitAllowInteraction
	}
	// The pidfd names the process and the uid is the one the kernel recorded
	// when it connected. A bare pid could name another process by now.
	subject := polkitSubject{Kind: "unix-process", Details: map[string]dbus.Variant{
		"pidfd": dbus.MakeVariant(dbus.UnixFD(p.pidfd.Fd())),
		"uid":   dbus.MakeVariant(int32(p.UID)),
	}}
	var result polkitResult
	err := bus.Object("org.freedesktop.PolicyKit1", "/org/freedesktop/PolicyKit1/Authority").
		CallWithContext(ctx, "org.freedesktop.PolicyKit1.Authority.CheckAuthorization", 0,
			subject, action, map[string]string{}, flags, "").
		Store(&result)
	return result, err
}

func (r polkitResult) verdict() error {
	switch {
	case r.Authorized:
		return nil
	case r.Challenge:
		return ErrNeedsInteraction
	default:
		return ErrDenied
	}
}
