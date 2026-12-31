// Package systemimage serves snosi's system-image operations over one accepted
// connection. It does not update extensions or decide how to stage an image.
package systemimage

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/frostyard/updex/v2/internal/varlinkpeer"
	"golang.org/x/sys/unix"
)

const (
	interfaceName  = "org.frostyard.SystemImage"
	actionUpgrade  = interfaceName + ".upgrade"
	actionRollback = interfaceName + ".roll-back"
	upgradeMethod  = interfaceName + ".Upgrade"
	rollbackMethod = interfaceName + ".RollBack"

	standardError          = "org.varlink.service."
	errPermissionDenied    = standardError + "PermissionDenied"
	errInteractionRequired = "io.systemd.InteractiveAuthenticationRequired"

	maxMessage      = 64 << 10 // includes the NUL delimiter
	messageTimeout  = 30 * time.Second
	questionTimeout = 5 * time.Minute
	progressSlots   = 4
)

type request struct {
	Method     string          `json:"method"`
	Parameters json.RawMessage `json:"parameters"`
	More       bool            `json:"more"`
	Oneway     bool            `json:"oneway"`
}

type reply struct {
	Error      string `json:"error,omitempty"`
	Continues  bool   `json:"continues,omitempty"`
	Parameters any    `json:"parameters"`
}

type progress struct {
	Step    string `json:"step"`
	Message string `json:"message"`
}

type result struct {
	Outcomes []string `json:"outcomes"`
	Message  string   `json:"message"`
}

// Serve handles at most one call on conn. The caller owns the descriptor;
// Serve shuts down the connection before returning. A started mutation runs
// independently of the connection.
func Serve(ctx context.Context, conn *net.UnixConn, journal *log.Logger) error {
	s := service{
		journal: journal, command: stagerCommand, identify: varlinkpeer.IdentifyWithPIDFD, authorize: varlinkpeer.AskPolkit,
		rollback: rollbackRunner{
			runDir:  snosiRunDir,
			command: bootcCommand,
			bootSync: bootSyncOps{
				open: unix.Open, syncfs: unix.Syncfs, fsync: unix.Fsync, close: unix.Close,
				sync: unix.Sync, readFile: os.ReadFile, stat: unix.Stat, fstat: unix.Fstat,
			},
		},
	}
	return s.serve(ctx, conn)
}

type service struct {
	rollback  rollbackRunner
	journal   *log.Logger
	command   func() *exec.Cmd
	identify  func(*net.UnixConn) (*varlinkpeer.Peer, error)
	authorize func(context.Context, *varlinkpeer.Peer, string, bool) error

	// Override only in tests.
	messageLimit, questionLimit time.Duration
}

func (s service) serve(ctx context.Context, conn *net.UnixConn) error {
	shutdown := func() {
		_ = conn.CloseRead()
		_ = conn.CloseWrite()
	}
	defer shutdown() // wakes the watcher even if the other end stays open
	stop := context.AfterFunc(ctx, shutdown)
	defer stop()

	limit := cmp.Or(s.messageLimit, messageTimeout)
	if err := conn.SetReadDeadline(time.Now().Add(limit)); err != nil {
		return err
	}
	frame, err := bufio.NewReaderSize(conn, maxMessage).ReadSlice(0)
	switch {
	case ctx.Err() != nil, errors.Is(err, io.EOF) && len(frame) == 0:
		return nil
	case errors.Is(err, bufio.ErrBufferFull):
		return errors.New("system image request exceeds 64 KiB")
	case err != nil:
		return fmt.Errorf("read system image request: %w", err)
	}
	var req request
	if err := json.Unmarshal(frame[:len(frame)-1], &req); err != nil {
		return errors.New("invalid system image request")
	}
	if req.Oneway {
		return nil
	}
	write := func(answer reply) error {
		data, err := json.Marshal(answer)
		if err != nil {
			return err
		}
		if len(data) >= maxMessage {
			return errors.New("system image reply exceeds 64 KiB")
		}
		if err := conn.SetWriteDeadline(time.Now().Add(limit)); err != nil {
			return err
		}
		_, err = conn.Write(append(data, 0))
		return err
	}
	var action string
	var interactive bool
	var invalid string
	var wanted rollbackOptions
	switch req.Method {
	case upgradeMethod:
		if !req.More {
			return write(reply{Error: standardError + "ExpectedMore", Parameters: struct{}{}})
		}
		action = actionUpgrade
		var valid bool
		interactive, valid = interactiveOption(req.Parameters)
		if !valid {
			invalid = "parameters"
		}
	case rollbackMethod:
		action = actionRollback
		wanted, invalid = parseRollbackOptions(req.Parameters)
		interactive = wanted.interactive
	default:
		name := ""
		if dot := strings.LastIndexByte(req.Method, '.'); dot >= 0 {
			name = req.Method[:dot]
		}
		if name == interfaceName {
			return write(reply{Error: standardError + "MethodNotFound", Parameters: map[string]string{"method": req.Method}})
		}
		return write(reply{Error: standardError + "InterfaceNotFound", Parameters: map[string]string{"interface": name}})
	}
	if invalid != "" {
		return write(reply{Error: standardError + "InvalidParameter", Parameters: map[string]string{"parameter": invalid}})
	}

	gone, err := varlinkpeer.WatchHangup(conn)
	if err != nil {
		return err
	}
	if err := s.permit(ctx, conn, gone, action, interactive); err != nil {
		if ctx.Err() != nil || varlinkpeer.HungUp(conn) {
			return nil
		}
		name := errPermissionDenied
		if errors.Is(err, varlinkpeer.ErrNeedsInteraction) {
			name = errInteractionRequired
		}
		return write(reply{Error: name, Parameters: struct{}{}})
	}

	mayStart := func() bool {
		// A watcher can be late when a disconnect races with authorization.
		return ctx.Err() == nil && !varlinkpeer.HungUp(conn)
	}
	if action == actionRollback {
		if answer := s.rollback.run(s.journal, wanted, mayStart); answer != nil && mayStart() {
			return write(*answer)
		}
		return nil
	}

	// Only this goroutine writes progress. A stuck or lost connection cannot
	// back up the command's output or stop the command.
	queue := make(chan progress, progressSlots)
	done := make(chan bool, 1)
	go func() {
		for {
			select {
			case <-gone:
				done <- false
				return
			case step, ok := <-queue:
				if !ok {
					done <- true
					return
				}
				if write(reply{Continues: true, Parameters: step}) != nil {
					shutdown()
					done <- false
					return
				}
			}
		}
	}()
	publish := func(step progress) {
		select {
		case queue <- step:
			return
		default:
		}
		select {
		case <-queue: // replace the oldest unread step
		default:
		}
		queue <- step // only the stager's stdout copier publishes after this call
	}
	publish(progress{"preparing", "Preparing to check for a system image update."})
	answer := s.stage(s.command(), publish, mayStart)
	close(queue)
	if <-done && answer != nil && ctx.Err() == nil {
		return write(*answer)
	}
	return nil
}

func interactiveOption(raw json.RawMessage) (interactive, valid bool) {
	var parameters map[string]json.RawMessage
	if len(raw) != 0 && json.Unmarshal(raw, &parameters) != nil {
		return false, false
	}
	for name, value := range parameters {
		if name != "allowInteractiveAuthentication" {
			return false, false
		}
		switch string(value) {
		case "true":
			interactive = true
		case "false":
		default:
			return false, false
		}
	}
	return interactive, true
}

func (s service) permit(ctx context.Context, conn *net.UnixConn, gone <-chan struct{}, action string, interactive bool) error {
	peer, err := s.identify(conn)
	if err != nil {
		s.journal.Printf("cannot identify the system image caller: %v", err)
		return err
	}
	defer peer.Close()
	s.journal.Printf("%s requested by user %d (process %d)", action, peer.UID, peer.PID)
	if peer.UID == 0 {
		return nil
	}
	question, cancel := context.WithTimeout(ctx, cmp.Or(s.questionLimit, questionTimeout))
	defer cancel()
	go func() {
		select {
		case <-gone:
			cancel()
		case <-question.Done():
		}
	}()
	err = s.authorize(question, peer, action, interactive)
	if err == nil {
		err = question.Err()
	}
	if err != nil {
		s.journal.Printf("%s not authorized: %v", action, err)
	}
	return err
}
