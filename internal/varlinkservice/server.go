// Package varlinkservice serves the Varlink interface org.frostyard.Updex on
// one accepted connection (ADR-0025). systemd accepts the connection and
// starts one process for it (updex-varlink.socket, updex-varlink@.service).
//
// The interface contract is docs/specs/varlink-interface.md.
package varlinkservice

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"time"

	"github.com/frostyard/updex/v2/sysext"
	"github.com/frostyard/updex/v2/updex"
)

const (
	interfaceName        = "org.frostyard.Updex"
	serviceInterfaceName = "org.varlink.service"

	errActivationIncomplete = interfaceName + ".ActivationIncomplete"
	errUpdateFailed         = interfaceName + ".UpdateFailed"
	errOperationInProgress  = interfaceName + ".OperationInProgress"

	errInterfaceNotFound = serviceInterfaceName + ".InterfaceNotFound"
	errMethodNotFound    = serviceInterfaceName + ".MethodNotFound"
	errInvalidParameter  = serviceInterfaceName + ".InvalidParameter"
	errPermissionDenied  = serviceInterfaceName + ".PermissionDenied"

	// systemd's name for "allow interactive authentication and try again".
	errInteractionRequired = "io.systemd.InteractiveAuthenticationRequired"

	// maxMessage bounds what a caller without permission can make the root
	// service keep in memory. A valid call is far smaller.
	maxMessage = 64 << 10

	// updateTimeout bounds an update. It starts when polkit has given
	// permission, so the time a person needs for the password does not count.
	updateTimeout = 5 * time.Minute
)

//go:embed org.frostyard.Updex.varlink
var updexDescription string

//go:embed org.varlink.service.varlink
var serviceDescription string

// Service answers the calls of one connection.
type Service struct {
	// Version is the updex version that GetInfo reports.
	Version string
	// Update runs the update.
	Update func(ctx context.Context) ([]updex.UpdateFeaturesResult, error)
	// Log receives one line for each step of a request.
	Log *log.Logger

	// authorize asks polkit about a peer that is not root. It returns nil
	// only when polkit allows the update. A nil field means the real polkit.
	authorize func(ctx context.Context, p *peer, interactive bool) error
	// identify returns the process at the other end. A nil field means
	// identifyPeer.
	identify func(conn *net.UnixConn) (*peer, error)
}

type call struct {
	Method     string          `json:"method"`
	Parameters json.RawMessage `json:"parameters"`
	Oneway     bool            `json:"oneway"`
}

type reply struct {
	Error      string `json:"error,omitempty"`
	Parameters any    `json:"parameters"`
}

// updateReply is the reply of UpdateFeatures and the parameters of its errors
// that carry results.
type updateReply struct {
	Features []updex.UpdateFeaturesResult `json:"features"`
	Message  string                       `json:"message,omitempty"`
}

// Serve answers calls until the client closes the connection or ctx ends.
func (s *Service) Serve(ctx context.Context, conn *net.UnixConn) error {
	// Only a pending read is interrupted: a started update gets ctx itself.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stop()

	gone, err := watchHangup(conn)
	if err != nil {
		return err
	}
	requests := bufio.NewReaderSize(conn, maxMessage)
	for {
		request, err := requests.ReadSlice(0)
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, io.EOF) && len(request) == 0:
			return nil
		case errors.Is(err, bufio.ErrBufferFull):
			return fmt.Errorf("varlink message is longer than %d bytes", maxMessage)
		case err != nil:
			return fmt.Errorf("read varlink message: %w", err)
		}

		var c call
		if err := json.Unmarshal(request[:len(request)-1], &c); err != nil {
			return fmt.Errorf("parse varlink message: %w", err)
		}
		answer := s.dispatch(ctx, conn, gone, c)
		if answer == nil {
			return nil
		}
		if c.Oneway {
			continue
		}
		data, err := json.Marshal(answer)
		if err != nil {
			return fmt.Errorf("encode varlink reply: %w", err)
		}
		if _, err := conn.Write(append(data, 0)); err != nil {
			s.Log.Printf("The client left before it got the reply")
			return nil
		}
	}
}

// dispatch returns the reply to c, or nil when nobody waits for one any more.
func (s *Service) dispatch(ctx context.Context, conn *net.UnixConn, gone <-chan struct{}, c call) *reply {
	switch c.Method {
	case serviceInterfaceName + ".GetInfo":
		return &reply{Parameters: map[string]any{
			"vendor":     "Frostyard",
			"product":    "updex",
			"version":    s.Version,
			"url":        "https://github.com/frostyard/updex",
			"interfaces": []string{interfaceName, serviceInterfaceName},
		}}
	case serviceInterfaceName + ".GetInterfaceDescription":
		return describe(c.Parameters)
	case interfaceName + ".UpdateFeatures":
		return s.updateFeatures(ctx, conn, gone, c.Parameters)
	}
	name := c.Method[:max(strings.LastIndex(c.Method, "."), 0)]
	if name != interfaceName && name != serviceInterfaceName {
		return &reply{Error: errInterfaceNotFound, Parameters: map[string]string{"interface": name}}
	}
	return &reply{Error: errMethodNotFound, Parameters: map[string]string{"method": c.Method}}
}

func describe(parameters json.RawMessage) *reply {
	var p struct {
		Interface string `json:"interface"`
	}
	if len(parameters) > 0 {
		if err := json.Unmarshal(parameters, &p); err != nil {
			return invalidParameter("interface")
		}
	}
	switch p.Interface {
	case interfaceName:
		return &reply{Parameters: map[string]string{"description": updexDescription}}
	case serviceInterfaceName:
		return &reply{Parameters: map[string]string{"description": serviceDescription}}
	case "":
		return invalidParameter("interface")
	}
	return &reply{Error: errInterfaceNotFound, Parameters: map[string]string{"interface": p.Interface}}
}

func invalidParameter(name string) *reply {
	return &reply{Error: errInvalidParameter, Parameters: map[string]string{"parameter": name}}
}

// interactiveParameter reads the only parameter of UpdateFeatures. It refuses
// any other one, so a caller never believes that an option took effect.
func interactiveParameter(parameters json.RawMessage) (bool, *reply) {
	const name = "allowInteractiveAuthentication"
	var fields map[string]json.RawMessage
	if len(parameters) > 0 {
		if err := json.Unmarshal(parameters, &fields); err != nil {
			return false, invalidParameter("parameters")
		}
	}
	var interactive bool
	for field, value := range fields {
		if field != name || json.Unmarshal(value, &interactive) != nil {
			return false, invalidParameter(field)
		}
	}
	return interactive, nil
}

// updateFeatures asks for permission and then runs the update. Until polkit
// has given permission it reads nothing from the network and writes nothing.
func (s *Service) updateFeatures(ctx context.Context, conn *net.UnixConn, gone <-chan struct{}, parameters json.RawMessage) *reply {
	interactive, invalid := interactiveParameter(parameters)
	if invalid != nil {
		return invalid
	}
	if err := s.permit(ctx, conn, gone, interactive); err != nil {
		select {
		case <-gone:
			s.Log.Printf("The client left before permission was given; nothing was changed")
			return nil
		default:
		}
		if ctx.Err() != nil {
			s.Log.Printf("Stopped before permission was given; nothing was changed")
			return nil
		}
		s.Log.Printf("Update refused, nothing was changed: %v", err)
		if errors.Is(err, errNeedsInteraction) {
			return &reply{Error: errInteractionRequired, Parameters: struct{}{}}
		}
		return &reply{Error: errPermissionDenied, Parameters: struct{}{}}
	}

	// From here the connection no longer matters: an update that has started
	// ends by itself.
	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()
	results, err := s.Update(ctx)
	if results == nil {
		results = []updex.UpdateFeaturesResult{}
	}
	switch {
	case err == nil:
		s.Log.Printf("Update finished (%d enabled features)", len(results))
		return &reply{Parameters: updateReply{Features: results}}
	case errors.Is(err, updex.ErrBusy):
		s.Log.Printf("Nothing was changed: %v", err)
		return &reply{Error: errOperationInProgress, Parameters: struct{}{}}
	case errors.Is(err, sysext.ErrActivationIncomplete):
		s.Log.Printf("Update finished, a restart completes its activation: %v", err)
		return &reply{Error: errActivationIncomplete, Parameters: updateReply{Features: results, Message: err.Error()}}
	default:
		s.Log.Printf("Update failed: %v", err)
		return &reply{Error: errUpdateFailed, Parameters: updateReply{Features: results, Message: err.Error()}}
	}
}

// permit returns nil when the peer may update: it is root, or polkit allows
// it. A client that leaves cancels the question, and so does the end of ctx.
func (s *Service) permit(ctx context.Context, conn *net.UnixConn, gone <-chan struct{}, interactive bool) error {
	identify, authorize := s.identify, s.authorize
	if identify == nil {
		identify = identifyPeer
	}
	if authorize == nil {
		authorize = askPolkit
	}
	p, err := identify(conn)
	if err != nil {
		return fmt.Errorf("cannot identify the caller: %w", err)
	}
	defer p.close()

	s.Log.Printf("Update requested by user %d (process %d)", p.uid, p.pid)
	if p.uid != 0 {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			select {
			case <-gone:
				cancel()
			case <-ctx.Done():
			}
		}()
		if err := authorize(ctx, p, interactive); err != nil {
			return err
		}
	}
	// The client can leave between the answer and this line.
	select {
	case <-gone:
		return errors.New("the client left")
	default:
	}
	s.Log.Printf("Permission given, the update starts")
	return nil
}
