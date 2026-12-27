package updex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/frostyard/clix"
	"github.com/frostyard/updex/v2/internal/testutil"
	"github.com/frostyard/updex/v2/sysext"
	"github.com/frostyard/updex/v2/updex"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

// inheritedSocket returns one end of a connection as a bare descriptor
// without close-on-exec, as systemd passes it, and the other end.
func inheritedSocket(t *testing.T) (int, net.Conn) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(fds[1]), "client")
	defer func() { _ = file.Close() }()
	client, err := net.FileConn(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if _, err := unix.FcntlInt(uintptr(fds[0]), unix.F_SETFD, 0); err != nil {
		t.Fatal(err)
	}
	return fds[0], client
}

// TestActivatedConnectionStaysPrivate: systemd-sysext and the other commands
// of an update must not get the caller's connection.
func TestActivatedConnectionStaysPrivate(t *testing.T) {
	fd, client := inheritedSocket(t)
	t.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("LISTEN_FDS", "1")
	t.Setenv("LISTEN_FDNAMES", "varlink")
	t.Setenv("LISTEN_PIDFDID", "1")

	conn, err := activatedConnection(fd)
	if err != nil {
		t.Fatal(err)
	}
	child, err := exec.Command("sh", "-c", "env; ls -l /proc/self/fd").CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v\n%s", err, child)
	}
	if strings.Contains(string(child), "LISTEN_") || strings.Contains(string(child), "socket:") {
		t.Errorf("a command that the update runs gets the connection:\n%s", child)
	}

	if _, err := conn.Write([]byte("reply")); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	// Another open copy of the connection would keep it from ending.
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	if data, err := io.ReadAll(client); err != nil || string(data) != "reply" {
		t.Errorf("the client read %q (%v)", data, err)
	}
}

func TestActivatedConnectionRefusesOtherStarts(t *testing.T) {
	self := strconv.Itoa(os.Getpid())
	for name, env := range map[string][2]string{
		"by hand":           {"", ""},
		"another process":   {"1", "1"},
		"several listeners": {self, "2"},
	} {
		t.Run(name, func(t *testing.T) {
			fd, _ := inheritedSocket(t)
			t.Setenv("LISTEN_PID", env[0])
			t.Setenv("LISTEN_FDS", env[1])
			if conn, err := activatedConnection(fd); err == nil {
				_ = conn.Close()
				t.Error("activatedConnection succeeded")
				return
			}
			if err := unix.Close(fd); err != nil {
				t.Errorf("a refused start touched the descriptor: %v", err)
			}
		})
	}
	t.Run("no descriptor open", func(t *testing.T) {
		t.Setenv("LISTEN_PID", self)
		t.Setenv("LISTEN_FDS", "1")
		// No process here has this many descriptors.
		if conn, err := activatedConnection(1 << 20); err == nil {
			_ = conn.Close()
			t.Error("activatedConnection succeeded")
		}
	})
}

// TestVarlinkTakesTheOperationLock uses the real client and the real
// operation lock. With the lock free, the update ends with the refresh that
// merges the extensions.
func TestVarlinkTakesTheOperationLock(t *testing.T) {
	runner := &sysext.MockRunner{}
	oldRunner := sysextRunner
	sysextRunner = runner
	t.Cleanup(func() { sysextRunner = oldRunner })
	lock := filepath.Join(t.TempDir(), "lock")
	setRuntimePaths(t, updex.RuntimePaths{LockPath: lock})
	holder, err := os.Create(lock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	service := newVarlinkService("test")
	if results, err := service.Update(t.Context()); !errors.Is(err, updex.ErrBusy) || len(results) != 0 {
		t.Errorf("Update = %v, %v, want ErrBusy", results, err)
	}
	if _, err := service.Enable(t.Context(), "x", updex.EnableFeatureOptions{Now: true}); !errors.Is(err, updex.ErrBusy) {
		t.Errorf("Enable = %v, want ErrBusy", err)
	}
	if _, err := service.Disable(t.Context(), "x", updex.DisableFeatureOptions{Now: true}); !errors.Is(err, updex.ErrBusy) {
		t.Errorf("Disable = %v, want ErrBusy", err)
	}
	if runner.RefreshCalled {
		t.Error("the refresh ran while another operation held the lock")
	}
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Update(t.Context()); err != nil || !runner.RefreshCalled {
		t.Errorf("Update with a free lock = %v, refresh ran: %v", err, runner.RefreshCalled)
	}
}

func TestVarlinkServerCommand(t *testing.T) {
	root := NewRootCmd()
	cmd, _, err := root.Find([]string{"varlink-server"})
	if err != nil || cmd.Name() != "varlink-server" || !cmd.Hidden {
		t.Fatalf("varlink-server is not a registered, hidden command (%v)", err)
	}
	t.Setenv("LISTEN_PID", "")
	if err := cmd.RunE(cmd, nil); err == nil {
		t.Error("varlink-server ran without a connection")
	}

	fd, client := inheritedSocket(t)
	t.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("LISTEN_FDS", "1")
	conn, err := activatedConnection(fd)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		defer func() { _ = conn.Close() }()
		done <- newVarlinkService("9.9").Serve(t.Context(), conn)
	}()
	if _, err := client.Write([]byte(`{"method":"org.varlink.service.GetInfo"}` + "\x00")); err != nil {
		t.Fatal(err)
	}
	data, err := bufio.NewReader(client).ReadBytes(0)
	if err != nil {
		t.Fatal(err)
	}
	var reply struct{ Parameters struct{ Version string } }
	if err := json.Unmarshal(data[:len(data)-1], &reply); err != nil || reply.Parameters.Version != "9.9" {
		t.Errorf("GetInfo = %s (%v)", data, err)
	}
	_ = client.Close()
	if err := <-done; err != nil {
		t.Errorf("Serve = %v", err)
	}
}

// TestVarlinkUpdateWritesNoSourceURL runs a failing update through the real
// client: its progress goes to the journal, and a source URL can have a
// password.
func TestVarlinkUpdateWritesNoSourceURL(t *testing.T) {
	oldRunner := sysextRunner
	sysextRunner = &sysext.MockRunner{}
	t.Cleanup(func() { sysextRunner = oldRunner })
	root := t.TempDir()
	setRuntimePaths(t, updex.RuntimePaths{LockPath: filepath.Join(t.TempDir(), "lock"), DefinitionRoots: []string{root}})
	definitions := filepath.Join(root, "sysupdate.d")
	if err := os.MkdirAll(definitions, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"tool.feature": "[Feature]\nEnabled=true\n",
		// The port is not a number, so the error names the URL at once.
		"tool.transfer": "[Transfer]\nFeatures=tool\nVerify=false\n[Source]\nType=url-file\nPath=https://user:secret#@example.org\nMatchPattern=tool_@v.raw\n[Target]\nPath=" + t.TempDir() + "\nMatchPattern=tool_@v.raw\n",
	} {
		if err := os.WriteFile(filepath.Join(definitions, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var journal bytes.Buffer
	oldStderr, oldSilent, oldJSON := clix.Stderr, clix.Silent, clix.JSONOutput
	t.Cleanup(func() { clix.Stderr, clix.Silent, clix.JSONOutput = oldStderr, oldSilent, oldJSON })
	clix.Stderr, clix.Silent, clix.JSONOutput = &journal, false, false
	_, err := newVarlinkService("test").Update(t.Context())
	if err == nil || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("Update = %v, want an error with the URL", err)
	}
	if written := journal.String(); strings.Contains(written, "secret") || !strings.Contains(written, "[URL removed]") {
		t.Errorf("journal:\n%s", written)
	}
}

// TestVarlinkUpdateNeedsADecisionAboutTheRefresh: a linked image that waits for
// a refresh belongs to a feature that is off, so the results are empty and
// cannot say that no refresh ran. An image that updex cannot read is an error,
// and so is one with a minimum image version when the version of the running
// image is not known. One that only waits for a newer base image is not.
func TestVarlinkUpdateNeedsADecisionAboutTheRefresh(t *testing.T) {
	unreadable := make([]byte, 4096)
	copy(unreadable[1024:], []byte{0xE2, 0xE1, 0xF5, 0xE0}) // EROFS, and nothing else
	bound := testutil.SysextImage(t, "beta", "ID=_any\nSYSEXT_ID=beta\nUPDEX_MIN_IMAGE_VERSION=20270101000000\n")
	const running = "IMAGE_VERSION=20261001000000\n"
	for name, test := range map[string]struct {
		image   []byte
		running string
		want    error
	}{
		"unreadable":                        {unreadable, running, updex.ErrRefreshUnchecked},
		"held":                              {bound, running, nil},
		"running image without a version":   {bound, "", updex.ErrRefreshUnchecked},
		"running image version not numeric": {bound, "IMAGE_VERSION=latest\n", updex.ErrRefreshUnchecked},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStatusHost(t)
			h.feature(t, "beta", false, "2.0.0", "1.0.0", "2.0.0")
			h.merge(t, map[string]string{"beta": "1.0.0"})
			if err := os.WriteFile(filepath.Join(h.targetDir, "beta_2.0.0.raw"), test.image, 0o644); err != nil {
				t.Fatal(err)
			}
			osRelease := filepath.Join(t.TempDir(), "os-release")
			if err := os.WriteFile(osRelease, []byte("ID=snow\n"+test.running), 0o644); err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			if err := os.Symlink(h.configDir, filepath.Join(root, "sysupdate.d")); err != nil {
				t.Fatal(err)
			}
			setRuntimePaths(t, updex.RuntimePaths{
				DefinitionRoots:   []string{root},
				OSReleasePaths:    []string{osRelease},
				SysextLinkDir:     h.linkDir,
				SysextHierarchies: []string{h.hierarchy},
				RunExtensionsDir:  filepath.Join(t.TempDir(), "run-extensions"),
				RollbackDir:       h.rollbackDir,
				LockPath:          filepath.Join(t.TempDir(), "lock"),
			})
			runner := &sysext.MockRunner{}
			oldRunner := sysextRunner
			sysextRunner = runner
			t.Cleanup(func() { sysextRunner = oldRunner })

			results, err := newVarlinkService("test").Update(t.Context())
			if len(results) != 0 || !errors.Is(err, test.want) {
				t.Errorf("Update = %+v, %v, want %v", results, err, test.want)
			}
			if runner.RefreshCalled {
				t.Error("the refresh ran")
			}
		})
	}
}

// TestVarlinkChangesAreThoseOfTheCommandLine runs "updex features enable" or
// "disable" and the service on two equal hosts. The results must be the same,
// also about the reboot, and so must the setting, the images and the refresh.
func TestVarlinkChangesAreThoseOfTheCommandLine(t *testing.T) {
	bound := testutil.SysextImage(t, "beta", "ID=_any\nSYSEXT_ID=beta\nUPDEX_MIN_IMAGE_VERSION=20270101000000\n")
	for _, test := range []struct {
		name               string
		disable            bool
		now, force         bool
		held               bool // the refresh would activate beta, which the running image cannot run
		refreshErr         error
		wantReboot, failed bool
		admin              string // what a drop-in of the administrator sets
		staged, noTransfer bool   // the image is on disk without a link; there is no transfer
		blocked            bool   // a directory with a file in it is in place of the link
	}{
		{name: "enable now, already on disk", now: true, staged: true},
		{name: "enable now, overridden", now: true, admin: "false", failed: true},
		{name: "enable now, no extensions", now: true, noTransfer: true},
		{name: "disable now, forced, no extensions", disable: true, now: true, force: true, noTransfer: true},
		{name: "disable now, overridden", disable: true, now: true, force: true, admin: "true", failed: true},
		{name: "disable now, link stays", disable: true, now: true, force: true, blocked: true, wantReboot: true, failed: true},
		{name: "enable"},
		{name: "enable now", now: true},
		{name: "enable now, refresh left out", now: true, held: true, wantReboot: true},
		{name: "enable now, refresh fails", now: true, refreshErr: errors.New("exit status 1"), wantReboot: true, failed: true},
		{name: "enable now, activation fails", now: true, refreshErr: sysext.ErrActivationIncomplete, wantReboot: true, failed: true},
		{name: "disable", disable: true},
		{name: "disable now, active", disable: true, now: true, failed: true},
		{name: "disable now, active and forced", disable: true, now: true, force: true, wantReboot: true},
		{name: "disable now, refresh not safe", disable: true, now: true, force: true, held: true, failed: true},
		{name: "disable now, refresh fails", disable: true, now: true, force: true, refreshErr: errors.New("exit status 1"), wantReboot: true, failed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := func(service bool) (outcome string, reboot bool, err error) {
				h := newStatusHost(t)
				if test.disable {
					h.feature(t, "alpha", true, "1.0.0", "1.0.0")
				} else {
					h.feature(t, "alpha", false, "")
				}
				merged := map[string]string{"alpha": "1.0.0", "beta": "1.0.0"}
				if !test.disable {
					delete(merged, "alpha")
				}
				h.merge(t, merged)
				h.feature(t, "beta", false, "1.0.0", "1.0.0")
				if test.held {
					if err := os.WriteFile(filepath.Join(h.targetDir, "beta_1.0.0.raw"), bound, 0o644); err != nil {
						t.Fatal(err)
					}
					delete(merged, "beta")
					h.merge(t, merged)
				}
				if test.staged {
					if err := os.WriteFile(filepath.Join(h.targetDir, "alpha_2.0.0.raw"), []byte("alpha image 2.0.0"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				if test.noTransfer {
					if err := os.Remove(filepath.Join(h.configDir, "alpha.transfer")); err != nil {
						t.Fatal(err)
					}
				}
				if test.admin != "" {
					dir := filepath.Join(h.configDir, "alpha.feature.d")
					if err := errors.Join(os.MkdirAll(dir, 0o755), os.WriteFile(filepath.Join(dir, "99-admin.conf"), []byte("[Feature]\nEnabled="+test.admin+"\n"), 0o644)); err != nil {
						t.Fatal(err)
					}
				}
				if test.blocked {
					link := filepath.Join(h.linkDir, "alpha.raw")
					if err := errors.Join(os.Remove(link), os.MkdirAll(filepath.Join(link, "x"), 0o755)); err != nil {
						t.Fatal(err)
					}
				}
				osRelease, root := filepath.Join(t.TempDir(), "os-release"), t.TempDir()
				if err := os.WriteFile(osRelease, []byte("ID=snow\nIMAGE_VERSION=20261001000000\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(h.configDir, filepath.Join(root, "sysupdate.d")); err != nil {
					t.Fatal(err)
				}
				setRuntimePaths(t, updex.RuntimePaths{
					DefinitionRoots:   []string{root},
					OSReleasePaths:    []string{osRelease},
					SysextLinkDir:     h.linkDir,
					SysextHierarchies: []string{h.hierarchy},
					RunExtensionsDir:  filepath.Join(t.TempDir(), "run-extensions"),
					RollbackDir:       h.rollbackDir,
					LockPath:          filepath.Join(t.TempDir(), "lock"),
				})
				runner := &hostRunner{MockRunner: &sysext.MockRunner{RefreshErr: test.refreshErr}, t: t, links: h.linkDir, hierarchy: h.hierarchy}
				flags := featureCLIFlags{now: test.now, force: test.force, jsonOutput: true, runner: runner}
				if service {
					// The flags of the command line have no effect on the service.
					flags = featureCLIFlags{now: !test.now, force: !test.force, noRefresh: true, dryRun: true, component: "other", runner: runner}
				}
				setFeatureCLIFlags(t, flags)

				var result updex.FeatureActionResult
				if service {
					var r *updex.FeatureActionResult
					if test.disable {
						r, err = newVarlinkService("test").Disable(t.Context(), "alpha", updex.DisableFeatureOptions{Now: test.now, Force: test.force})
					} else {
						r, err = newVarlinkService("test").Enable(t.Context(), "alpha", updex.EnableFeatureOptions{Now: test.now})
					}
					result = *r
				} else {
					handler := runFeaturesEnable
					if test.disable {
						handler = runFeaturesDisable
					}
					var output string
					output, err = captureStdout(t, func() error {
						cmd := &cobra.Command{}
						cmd.SetContext(t.Context())
						return handler(cmd, []string{"alpha"})
					})
					result = decodeActionResult(t, output)
				}
				setting, _ := os.ReadFile(filepath.Join(root, "sysupdate.d", "alpha.feature.d", "00-updex.conf"))
				images, err2 := filepath.Glob(filepath.Join(h.targetDir, "*"))
				if err2 != nil {
					t.Fatal(err2)
				}
				data, err2 := json.Marshal(result)
				if err2 != nil {
					t.Fatal(err2)
				}
				text := fmt.Sprintf("%s\nsetting %q\nimages %q\nunmerge %v refresh %v link %v\nerror %v",
					data, setting, images, runner.UnmergeCalled, runner.RefreshCalled, runner.LinkToSysextCalled, err)
				return strings.NewReplacer(root, "ROOT", h.targetDir, "IMAGES", h.linkDir, "LINKS").Replace(text), result.RebootRequired, err
			}

			command, reboot, err := run(false)
			service, _, _ := run(true)
			if command != service {
				t.Errorf("the command:\n%s\nthe service:\n%s", command, service)
			}
			if reboot != test.wantReboot || (err != nil) != test.failed {
				t.Errorf("reboot_required = %v, error = %v, want %v and an error: %v\n%s", reboot, err, test.wantReboot, test.failed, command)
			}
		})
	}
}
