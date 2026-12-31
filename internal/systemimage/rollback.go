package systemimage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"regexp"
	"time"

	"github.com/frostyard/updex/v2/imagecompat"
	"github.com/frostyard/updex/v2/internal/dirmode"
	"golang.org/x/sys/unix"
)

const (
	snosiRunDir   = "/run/snosi"
	stageLock     = "update-stage.lock"
	statusTimeout = 30 * time.Second
	bootDir       = "/boot"
)

var imageDigest = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

type rollbackOptions struct {
	target, staged string
	interactive    bool
}

func parseRollbackOptions(raw json.RawMessage) (opts rollbackOptions, invalid string) {
	var fields map[string]json.RawMessage
	if len(raw) != 0 && json.Unmarshal(raw, &fields) != nil {
		return opts, "parameters"
	}
	for name, value := range fields {
		switch name {
		case "targetDigest":
			if json.Unmarshal(value, &opts.target) != nil || !imageDigest.MatchString(opts.target) {
				return opts, name
			}
		case "expectedStagedDigest":
			if json.Unmarshal(value, &opts.staged) != nil || !imageDigest.MatchString(opts.staged) {
				return opts, name
			}
		case "allowInteractiveAuthentication":
			switch string(value) {
			case "true":
				opts.interactive = true
			case "false":
			default:
				return opts, name
			}
		default:
			return opts, "parameters"
		}
	}
	if opts.target == "" {
		return opts, "targetDigest"
	}
	return opts, ""
}

type rollbackResult struct {
	RollbackQueued        bool `json:"rollbackQueued"`
	Changed               bool `json:"changed"`
	DiscardedStagedUpdate bool `json:"discardedStagedUpdate"`
}

type rollbackRunner struct {
	runDir   string
	command  func(context.Context, ...string) *exec.Cmd
	bootSync bootSyncOps
}

// bootSyncOps lets tests check the flush without touching the host's /boot.
type bootSyncOps struct {
	open                 func(string, int, uint32) (int, error)
	syncfs, fsync, close func(int) error
}

func (ops bootSyncOps) flush() error {
	// O_PATH would open the automount itself without triggering the mount.
	fd, err := ops.open(bootDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open /boot: %w", err)
	}

	var syncErr, flushErr, closeErr error
	if err := ops.syncfs(fd); err != nil {
		syncErr = fmt.Errorf("syncfs /boot: %w", err)
	}
	// On FAT, syncfs writes back the filesystem but does not flush the
	// device cache. Attempt fsync even if syncfs reported a writeback error.
	if err := ops.fsync(fd); err != nil {
		flushErr = fmt.Errorf("fsync /boot: %w", err)
	}
	if err := ops.close(fd); err != nil {
		closeErr = fmt.Errorf("close /boot: %w", err)
	}
	return errors.Join(syncErr, flushErr, closeErr)
}

func bootcCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/usr/bin/bootc", args...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "LC_ALL=C.UTF-8"}
	return cmd
}

func (r rollbackRunner) run(journal *log.Logger, wanted rollbackOptions, mayStart func() bool) *reply {
	if !mayStart() {
		return nil
	}
	lock, err := lockStager(r.runDir)
	switch {
	case errors.Is(err, unix.EWOULDBLOCK):
		return rollbackError("Busy", "Another system image operation is running.")
	case err != nil:
		return rollbackFailed(journal, err)
	}
	defer lock.Close() // Release by closing, never by unlinking the stager's lock.

	before, err := r.readStatus(journal)
	if err != nil {
		return rollbackFailed(journal, err)
	}
	booted, previous := before.Booted.digest(), before.Rollback.digest()
	if (wanted.target != booted && wanted.target != previous) || booted == previous {
		return rollbackError("StateChanged", "The requested image is not an unambiguous booted or previous image.")
	}
	queueRollback := wanted.target == previous
	if before.queued() == queueRollback {
		if before.Staged != nil && !before.Staged.DownloadOnly {
			return rollbackError("StateChanged", "A staged update can still apply at restart. Boot order was not changed.")
		}
		// A manual bootc command may have just set this order. This also
		// handles a replay after reboot into the requested image.
		if err := r.bootSync.flush(); err != nil {
			return rollbackFlushFailed(journal, err)
		}
		return &reply{Parameters: rollbackResult{RollbackQueued: queueRollback}}
	}
	if before.Staged != nil && before.Staged.digest() != wanted.staged {
		return rollbackError("StateChanged", "A staged update would be discarded without confirmation. Refresh system image status.")
	}

	cmd := r.command(context.Background(), "rollback")
	output := bootcJournal(journal)
	cmd.Stdout, cmd.Stderr = output, output
	if !mayStart() {
		return nil
	}
	// Once started, finish, flush and verify even if the client disconnects.
	// Never run a second toggle to try to fix a failure or an unexpected result.
	runErr := cmd.Run()
	flushBootcOutput(output)
	// A failed bootc command may still have rewritten the boot menu.
	flushErr := r.bootSync.flush()
	after, err := r.readStatus(journal)
	if flushErr != nil {
		return rollbackFlushFailed(journal, errors.Join(flushErr, runErr, err))
	}
	if runErr != nil || err != nil {
		return rollbackFailed(journal, errors.Join(runErr, err))
	}
	if after.queued() != queueRollback || after.Booted.digest() != booted || after.Rollback.digest() != previous || after.Staged != nil {
		return rollbackFailed(journal, errors.New("bootc did not report the requested boot order with no staged update"))
	}
	return &reply{Parameters: rollbackResult{
		RollbackQueued: queueRollback, Changed: true, DiscardedStagedUpdate: before.Staged != nil,
	}}
}

func rollbackError(name, message string) *reply {
	return &reply{Error: interfaceName + "." + name, Parameters: map[string]string{"message": message}}
}

func rollbackFailed(journal *log.Logger, err error) *reply {
	journal.Printf("system image rollback failed: %v", err)
	return rollbackError("Failed", "The system image rollback could not be confirmed. Refresh system image status and see the system journal.")
}

func rollbackFlushFailed(journal *log.Logger, err error) *reply {
	journal.Printf("system image rollback could not flush the boot partition: %v", err)
	return rollbackError("Failed", "The boot order change may not have been saved. Restart normally; do not force the computer off.")
}

// lockStager takes the same Linux flock as the stager and snosi-stream. Its
// parent and the file must be trusted; refuse links, special files and modes
// that would let another user replace the lock or access it for writing.
func lockStager(runDir string) (*os.File, error) {
	if err := dirmode.MkdirAll(runDir, 0o755); err != nil {
		return nil, err
	}
	dir, err := unix.Open(runDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open stager lock directory: %w", err)
	}
	defer unix.Close(dir)
	if err := checkLockNode(dir, unix.S_IFDIR); err != nil {
		return nil, err
	}
	fd, err := unix.Openat(dir, stageLock, unix.O_RDONLY|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open stager lock: %w", err)
	}
	lock := os.NewFile(uintptr(fd), stageLock)
	if err := checkLockNode(fd, unix.S_IFREG); err != nil {
		_ = lock.Close()
		return nil, err
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("take stager lock: %w", err)
	}
	return lock, nil
}

func checkLockNode(fd int, kind uint32) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("stat stager lock path: %w", err)
	}
	if st.Mode&unix.S_IFMT != kind || st.Mode&0o022 != 0 || int(st.Uid) != os.Geteuid() {
		return errors.New("unsafe stager lock path")
	}
	return nil
}

type rollbackEntry struct {
	Image *struct {
		Digest string `json:"imageDigest"`
	} `json:"image"`
	DownloadOnly bool `json:"downloadOnly"`
}

func (e *rollbackEntry) digest() string {
	if e == nil || e.Image == nil {
		return ""
	}
	return e.Image.Digest
}

type rollbackStatus struct {
	Queued   *bool          `json:"rollbackQueued"`
	Booted   *rollbackEntry `json:"booted"`
	Rollback *rollbackEntry `json:"rollback"`
	Staged   *rollbackEntry `json:"-"`
}

func (s rollbackStatus) queued() bool { return *s.Queued }

func (r rollbackRunner) readStatus(journal *log.Logger) (rollbackStatus, error) {
	ctx, cancel := context.WithTimeout(context.Background(), statusTimeout)
	defer cancel()
	cmd := r.command(ctx, "status", "--format", "json")
	cmd.WaitDelay = time.Second // Bound stderr draining even if a descendant keeps it open.
	diagnostic := bootcJournal(journal)
	cmd.Stderr = diagnostic
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return rollbackStatus{}, err
	}
	defer stdout.Close()
	stop := context.AfterFunc(ctx, func() { _ = stdout.Close() })
	defer stop()
	if err := cmd.Start(); err != nil {
		return rollbackStatus{}, err
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, imagecompat.MaxBootcOutput+1))
	_ = stdout.Close()
	waitErr := cmd.Wait()
	flushBootcOutput(diagnostic)
	if readErr != nil || waitErr != nil {
		return rollbackStatus{}, fmt.Errorf("read bootc status: %w", errors.Join(readErr, waitErr))
	}
	if len(data) > imagecompat.MaxBootcOutput {
		return rollbackStatus{}, errors.New("bootc status exceeds the output limit")
	}
	var host struct {
		Status struct {
			rollbackStatus
			Staged json.RawMessage `json:"staged"`
		} `json:"status"`
	}
	if err := json.Unmarshal(data, &host); err != nil {
		return rollbackStatus{}, errors.New("invalid bootc status JSON")
	}
	status := host.Status.rollbackStatus
	if status.Queued == nil || !imageDigest.MatchString(status.Booted.digest()) ||
		(status.Rollback != nil || status.queued()) && !imageDigest.MatchString(status.Rollback.digest()) ||
		json.Unmarshal(host.Status.Staged, &status.Staged) != nil ||
		status.Staged != nil && !imageDigest.MatchString(status.Staged.digest()) {
		return rollbackStatus{}, errors.New("bootc did not report the system image rollback state")
	}
	return status, nil
}

func bootcJournal(journal *log.Logger) *lineWriter {
	return &lineWriter{complete: func(line string) { journal.Print(sourceURL.ReplaceAllString(line, "[URL removed]")) }}
}

func flushBootcOutput(output *lineWriter) {
	if len(output.line) > 0 || output.tooLong {
		output.finish()
	}
}
