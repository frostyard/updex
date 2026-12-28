package updex

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"

	"github.com/frostyard/updex/v2/internal/varlinkservice"
	"github.com/frostyard/updex/v2/updex"
	"github.com/spf13/cobra"
)

// listenFD is the first descriptor that systemd passes (sd_listen_fds(3)).
const listenFD = 3

var errNotSocketActivated = errors.New("missing systemd socket activation")

// newVarlinkServerCmd returns the hidden command that updex-varlink@.service
// runs for each connection to the Varlink socket (ADR-0025). The global flags
// have no effect on it.
func newVarlinkServerCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "varlink-server",
		Short:  "Serve one Varlink connection (run by systemd)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			conn, err := activatedConnection(listenFD)
			if errors.Is(err, errNotSocketActivated) {
				return errors.New("varlink-server is started by updex-varlink.socket, not by hand")
			}
			if err != nil {
				return err
			}
			defer func() { _ = conn.Close() }()
			return newVarlinkService(cmd.Root().Version).Serve(cmd.Context(), conn)
		},
	}
}

func newVarlinkService(version string) *varlinkservice.Service {
	// The global flags of the CLI have no effect here.
	client := func() *updex.Client {
		return updex.NewClient(updex.ClientConfig{
			Progress:        varlinkservice.NewReporter(newReporter()),
			SysextRunner:    sysextRunner,
			BootcRunner:     bootcRunner,
			ErofsDumpRunner: erofsDumpRunner,
			Paths:           runtimePaths,
		})
	}
	return &varlinkservice.Service{
		Version: version,
		Log:     log.New(os.Stderr, "", 0),
		Update: func(ctx context.Context) ([]updex.UpdateFeaturesResult, error) {
			return client().UpdateFeatures(ctx, updex.UpdateFeaturesOptions{FailUncheckedRefresh: true})
		},
		Enable: func(ctx context.Context, feature string, opts updex.EnableFeatureOptions) (*updex.FeatureActionResult, error) {
			return client().EnableFeature(ctx, feature, opts)
		},
		Disable: func(ctx context.Context, feature string, opts updex.DisableFeatureOptions) (*updex.FeatureActionResult, error) {
			return client().DisableFeature(ctx, feature, opts)
		},
	}
}

// activatedConnection takes over the connection that systemd accepted and
// passed as fd. The commands that an update runs must get neither the
// connection nor the variables that announce it: systemd passes fd without
// close-on-exec, so the connection moves to a descriptor that has it.
func activatedConnection(fd int) (*net.UnixConn, error) {
	pid, fds := os.Getenv("LISTEN_PID"), os.Getenv("LISTEN_FDS")
	for _, name := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES", "LISTEN_PIDFDID"} {
		_ = os.Unsetenv(name)
	}
	if pid != strconv.Itoa(os.Getpid()) || fds != "1" {
		return nil, errNotSocketActivated
	}
	file := os.NewFile(uintptr(fd), "varlink")
	defer func() { _ = file.Close() }()
	conn, err := net.FileConn(file)
	if err != nil {
		return nil, fmt.Errorf("use the connection from systemd: %w", err)
	}
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("the connection from systemd is not a unix socket")
	}
	return unixConn, nil
}
