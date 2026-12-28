// Package varlinkservice serves the Varlink interface org.frostyard.Updex on
// one accepted connection (ADR-0025). systemd accepts the connection and
// starts one process for it (updex-varlink.socket, updex-varlink@.service).
//
// The interface contract is docs/specs/varlink-interface.md.
package varlinkservice

import (
	"bufio"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/frostyard/updex/v2/internal/varlinkpeer"
	"github.com/frostyard/updex/v2/updex"
)

const (
	// These separate polkit actions are defined in packaging/org.frostyard.Updex.policy.
	actionUpdate = "org.frostyard.Updex.update-features"
	actionChange = "org.frostyard.Updex.change-features"

	interfaceName        = "org.frostyard.Updex"
	serviceInterfaceName = "org.varlink.service"

	errActivationIncomplete = interfaceName + ".ActivationIncomplete"
	errUpdateFailed         = interfaceName + ".UpdateFailed"
	errOperationInProgress  = interfaceName + ".OperationInProgress"

	errExtensionsActive    = interfaceName + ".ExtensionsActive"
	errFeatureChangeFailed = interfaceName + ".FeatureChangeFailed"

	errInterfaceNotFound = serviceInterfaceName + ".InterfaceNotFound"
	errMethodNotFound    = serviceInterfaceName + ".MethodNotFound"
	errInvalidParameter  = serviceInterfaceName + ".InvalidParameter"
	errPermissionDenied  = serviceInterfaceName + ".PermissionDenied"

	// systemd's name for "allow interactive authentication and try again".
	errInteractionRequired = "io.systemd.InteractiveAuthenticationRequired"

	// maxMessage bounds what a caller without permission can make the root
	// service keep in memory. A valid call is far smaller.
	maxMessage = 64 << 10

	// updateTimeout stops the downloads of an update or of an enabled feature.
	// Links and the refresh do not get it: they run to their end. It starts
	// when polkit has given permission, so the time a person needs for the
	// password does not count.
	updateTimeout = 5 * time.Minute

	// messageTimeout bounds the wait for a complete call and for the client
	// to take a reply. Without it, any user could keep root processes.
	messageTimeout = 30 * time.Second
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
	// Enable and Disable change one feature. Their result is never nil.
	Enable  func(ctx context.Context, feature string, opts updex.EnableFeatureOptions) (*updex.FeatureActionResult, error)
	Disable func(ctx context.Context, feature string, opts updex.DisableFeatureOptions) (*updex.FeatureActionResult, error)
	// Log receives one line for each step of a request.
	Log *log.Logger

	// authorize asks polkit about a peer that is not root. It returns nil
	// only when polkit allows the action. A nil field means the real polkit.
	authorize func(ctx context.Context, p *varlinkpeer.Peer, action string, interactive bool) error
	// identify returns the process at the other end. A nil field means
	// varlinkpeer.Identify.
	identify func(conn *net.UnixConn) (*varlinkpeer.Peer, error)
	// updateLimit and messageLimit replace updateTimeout and messageTimeout
	// in tests.
	updateLimit, messageLimit time.Duration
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

// changeReply is the reply of EnableFeature and DisableFeature and the
// parameters of their error that says which steps failed.
type changeReply struct {
	Steps   updex.FeatureSteps `json:"steps"`
	Message string             `json:"message,omitempty"`
}

// Serve answers calls until the client closes the connection or ctx ends. At
// the end of ctx the client loses its connection and gets no reply. Serve
// gives up on a client that does not send a complete call, or does not take
// its reply, within messageTimeout.
func (s *Service) Serve(ctx context.Context, conn *net.UnixConn) error {
	gone, err := varlinkpeer.WatchHangup(conn)
	if err != nil {
		return err
	}
	// systemd stops the service. The connection ends now, also when the
	// operation waits for a command that hangs. A Close would not reach the client,
	// because varlinkpeer.WatchHangup holds a second descriptor.
	hangUp := func() {
		_ = conn.CloseRead()
		_ = conn.CloseWrite()
	}
	stop := context.AfterFunc(ctx, hangUp)
	defer stop()
	limit := cmp.Or(s.messageLimit, messageTimeout)
	requests := bufio.NewReaderSize(conn, maxMessage)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(limit))
		request, err := requests.ReadSlice(0)
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, io.EOF) && len(request) == 0:
			return nil
		case errors.Is(err, bufio.ErrBufferFull):
			return fmt.Errorf("varlink message is longer than %d bytes", maxMessage)
		case errors.Is(err, os.ErrDeadlineExceeded):
			return fmt.Errorf("the client sent no complete varlink message for %v", limit)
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
		if ctx.Err() != nil {
			// What the operation reports now is the work of the stop.
			s.Log.Printf("The service was stopped; the client gets no reply")
			hangUp() // the AfterFunc may not have run yet
			return nil
		}
		if c.Oneway {
			continue
		}
		data, err := json.Marshal(answer)
		if err != nil {
			return fmt.Errorf("encode varlink reply: %w", err)
		}
		_ = conn.SetWriteDeadline(time.Now().Add(limit))
		_, err = conn.Write(append(data, 0))
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return fmt.Errorf("the client did not take the reply for %v", limit)
		}
		if err != nil {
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
	case interfaceName + ".EnableFeature":
		return s.enableFeature(ctx, conn, gone, c.Parameters)
	case interfaceName + ".DisableFeature":
		return s.disableFeature(ctx, conn, gone, c.Parameters)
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

// interactiveParameter is the parameter that every method has.
const interactiveParameter = "allowInteractiveAuthentication"

// featureName is what the methods accept as the name of a feature: something
// that can be a file name and that is one line in the journal.
var featureName = regexp.MustCompile(`^[^/[:cntrl:]]{1,255}$`)

// readParameters stores the parameters of a call in fields. It refuses any
// other parameter, so a caller never believes that an option took effect.
func readParameters(parameters json.RawMessage, fields map[string]any) *reply {
	var given map[string]json.RawMessage
	if len(parameters) > 0 {
		if err := json.Unmarshal(parameters, &given); err != nil {
			return invalidParameter("parameters")
		}
	}
	for name, value := range given {
		field, ok := fields[name]
		if !ok || json.Unmarshal(value, field) != nil {
			return invalidParameter(name)
		}
	}
	return nil
}

// operation is one call that polkit must allow.
type operation struct {
	// name says in the journal what the call does.
	name string
	// action is the polkit action.
	action      string
	interactive bool
	// run does the work and returns the reply. Its context has the time limit.
	run func(ctx context.Context) *reply
}

// perform asks for permission and then runs the operation. Until polkit has
// given permission it reads nothing from the network and writes nothing. It
// returns nil when the client left before the start.
func (s *Service) perform(ctx context.Context, conn *net.UnixConn, gone <-chan struct{}, op operation) *reply {
	err := s.permit(ctx, conn, gone, op)
	// The client can leave while its permission arrives. Ask the socket: the
	// watcher that closes gone can be late.
	if ctx.Err() == nil && varlinkpeer.HungUp(conn) {
		s.Log.Printf("The client left before the start; nothing was changed")
		return nil
	}
	if err != nil {
		if ctx.Err() != nil {
			s.Log.Printf("Stopped before permission was given; nothing was changed")
			return nil
		}
		s.Log.Printf("%s refused, nothing was changed: %v", op.name, err)
		if errors.Is(err, varlinkpeer.ErrNeedsInteraction) {
			return &reply{Error: errInteractionRequired, Parameters: struct{}{}}
		}
		return &reply{Error: errPermissionDenied, Parameters: struct{}{}}
	}

	// From here the connection no longer matters: an operation that has
	// started ends by itself.
	s.Log.Printf("%s: permission given, it starts", op.name)
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(s.updateLimit, updateTimeout))
	defer cancel()
	return op.run(ctx)
}

func (s *Service) updateFeatures(ctx context.Context, conn *net.UnixConn, gone <-chan struct{}, parameters json.RawMessage) *reply {
	op := operation{name: "Update", action: actionUpdate, run: s.runUpdate}
	if invalid := readParameters(parameters, map[string]any{interactiveParameter: &op.interactive}); invalid != nil {
		return invalid
	}
	return s.perform(ctx, conn, gone, op)
}

func (s *Service) enableFeature(ctx context.Context, conn *net.UnixConn, gone <-chan struct{}, parameters json.RawMessage) *reply {
	var feature string
	var opts updex.EnableFeatureOptions
	op := operation{action: actionChange}
	if invalid := readParameters(parameters, map[string]any{
		"feature": &feature, "now": &opts.Now, interactiveParameter: &op.interactive,
	}); invalid != nil {
		return invalid
	}
	if !featureName.MatchString(feature) {
		return invalidParameter("feature")
	}
	op.name = fmt.Sprintf("Enabling %q", feature)
	op.run = func(ctx context.Context) *reply {
		result, err := s.Enable(ctx, feature, opts)
		return s.changed(op.name, result, err)
	}
	return s.perform(ctx, conn, gone, op)
}

func (s *Service) disableFeature(ctx context.Context, conn *net.UnixConn, gone <-chan struct{}, parameters json.RawMessage) *reply {
	var feature string
	var opts updex.DisableFeatureOptions
	op := operation{action: actionChange}
	if invalid := readParameters(parameters, map[string]any{
		"feature": &feature, "now": &opts.Now, "force": &opts.Force, interactiveParameter: &op.interactive,
	}); invalid != nil {
		return invalid
	}
	if !featureName.MatchString(feature) {
		return invalidParameter("feature")
	}
	op.name = fmt.Sprintf("Disabling %q", feature)
	op.run = func(ctx context.Context) *reply {
		result, err := s.Disable(ctx, feature, opts)
		return s.changed(op.name, result, err)
	}
	return s.perform(ctx, conn, gone, op)
}

// runUpdate runs the update and makes the reply.
func (s *Service) runUpdate(ctx context.Context) *reply {
	results, err := s.Update(ctx)
	features := publicResults(results, err)
	cause := "no error"
	if err != nil {
		cause = redact(err.Error())
	}
	for _, feature := range features {
		for _, component := range feature.Results {
			if component.Error != "" {
				s.Log.Printf("%s/%s: %s", feature.Feature, component.Component, component.Error)
			}
		}
	}
	switch {
	case errors.Is(err, updex.ErrBusy):
		s.Log.Printf("Nothing was changed: %s", cause)
		return &reply{Error: errOperationInProgress, Parameters: struct{}{}}
	case err == nil:
		s.Log.Printf("Update finished (%d features)", len(results))
		return &reply{Parameters: updateReply{Features: features}}
	}
	name, message := failure(results, err, ctx.Err())
	if name == errActivationIncomplete {
		s.Log.Printf("Update finished, but its activation did not: %s", cause)
	} else {
		s.Log.Printf("Update failed: %s", cause)
	}
	return &reply{Error: name, Parameters: updateReply{Features: features, Message: message}}
}

// changed makes the reply about op, which was to enable or disable a feature. A
// failed step is an error, also when the SDK only warns about it. The reply has
// the steps and nothing of the other fields of result, which advise a person at
// a command line.
func (s *Service) changed(op string, result *updex.FeatureActionResult, err error) *reply {
	steps := result.Steps
	if err == nil && len(steps.Failed) == 0 {
		s.Log.Printf("%s finished", op)
		return &reply{Parameters: changeReply{Steps: steps}}
	}
	if err != nil {
		s.Log.Printf("%s failed: %s", op, redact(err.Error()))
	} else {
		s.Log.Printf("%s failed: %s", op, strings.Join(steps.Failed, ", "))
	}
	name, message := changeFailure(steps, err)
	if message == "" {
		return &reply{Error: name, Parameters: struct{}{}}
	}
	return &reply{Error: name, Parameters: changeReply{Steps: steps, Message: message}}
}

// permit returns nil when the peer may start op: it is root, or polkit allows
// it. A client that leaves cancels the question, and so does the end of ctx.
func (s *Service) permit(ctx context.Context, conn *net.UnixConn, gone <-chan struct{}, op operation) error {
	identify, authorize := s.identify, s.authorize
	if identify == nil {
		identify = varlinkpeer.Identify
	}
	if authorize == nil {
		authorize = varlinkpeer.AskPolkit
	}
	p, err := identify(conn)
	if err != nil {
		return fmt.Errorf("cannot identify the caller: %w", err)
	}
	defer p.Close()

	s.Log.Printf("%s requested by user %d (process %d)", op.name, p.UID, p.PID)
	if p.UID != 0 {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			select {
			case <-gone:
				cancel()
			case <-ctx.Done():
			}
		}()
		if err := authorize(ctx, p, op.action, op.interactive); err != nil {
			return err
		}
	}
	return nil
}
