package varlinkservice

import (
	"context"
	"github.com/frostyard/updex/v2/internal/testutil"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/frostyard/updex/v2/updex"
)

// hungEnv tells a copy of this test program that it is the service. It has the
// shell code of the systemd-tmpfiles there.
const hungEnv = "UPDEX_TEST_HUNG_COMMAND"

// TestStoppedServiceProcess is not a test of its own: it is the service
// process of TestStopDuringAHungCommand.
func TestStoppedServiceProcess(t *testing.T) {
	code := os.Getenv(hungEnv)
	if code == "" {
		t.Skip("only run by TestStopDuringAHungCommand")
	}
	conn, err := net.FileConn(os.NewFile(3, "varlink"))
	if err != nil {
		t.Fatal(err)
	}
	h := newLimitHost(t, "", "")
	bin, _, _ := strings.Cut(os.Getenv("PATH"), ":")
	if err := os.WriteFile(filepath.Join(bin, "systemd-tmpfiles"), []byte("#!/bin/sh\n"+code+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.feature("a", plainImage, sendImage(plainImage))
	// As fang does for the updex command.
	ctx, stop := signal.NotifyContext(t.Context(), syscall.SIGTERM)
	defer stop()
	s := &Service{authorize: allow, Log: log.New(os.Stderr, "", 0), Update: func(ctx context.Context) ([]updex.UpdateFeaturesResult, error) {
		return h.client().UpdateFeatures(ctx, updex.UpdateFeaturesOptions{FailUncheckedRefresh: true})
	}}
	if err := s.Serve(ctx, conn.(*net.UnixConn)); err != nil {
		t.Error(err)
	}
}

// TestStopDuringAHungCommand: systemd stops the service while a command of the
// refresh hangs. With KillMode=mixed only the service gets the SIGTERM. The
// client loses its connection at once and gets no reply, also when the command
// ends later.
func TestStopDuringAHungCommand(t *testing.T) {
	client, server := testutil.UnixConnection(t)
	file, err := server.File()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	hung, release := filepath.Join(dir, "hung"), filepath.Join(dir, "release")
	command := exec.Command(os.Args[0], "-test.run=^TestStoppedServiceProcess$")
	command.Env = append(os.Environ(), "TMPDIR="+t.TempDir(),
		hungEnv+"=: > '"+hung+"'; while [ ! -e '"+release+"' ]; do sleep 0.05; done")
	command.ExtraFiles = []*os.File{file}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	output := &strings.Builder{}
	command.Stdout, command.Stderr = output, output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
	_ = server.Close()
	ended := make(chan error, 1)
	go func() { ended <- command.Wait() }()
	t.Cleanup(func() { _ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL) })

	if _, err := client.Write([]byte(updateCall + "\x00")); err != nil {
		t.Fatal(err)
	}
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(hung); err == nil {
			break
		}
		if time.Since(start) > waitLimit {
			t.Fatal("the update did not reach the command")
		}
	}

	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(waitLimit))
	if reply, err := io.ReadAll(client); err != nil || len(reply) > 0 {
		t.Errorf("the client got %q (%v), want only the end of the connection", reply, err)
	}
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("the service: %v\n%s", err, output)
		}
	case <-time.After(waitLimit):
		t.Error("the service did not exit")
	}
}
