package updex

import (
	"errors"
	"log"
	"os"

	"github.com/frostyard/updex/v2/internal/systemimage"
	"github.com/spf13/cobra"
)

func newSystemImageServerCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "system-image-server",
		Short:  "Serve one system image Varlink connection (run by systemd)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			conn, err := activatedConnection(listenFD)
			if errors.Is(err, errNotSocketActivated) {
				return errors.New("system-image-server requires systemd socket activation")
			}
			if err != nil {
				return err
			}
			defer func() { _ = conn.Close() }()
			if err := requireRoot(); err != nil {
				return err
			}
			return systemimage.Serve(cmd.Context(), conn, log.New(os.Stderr, "", 0))
		},
	}
}
