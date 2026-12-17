package updex

import (
	"github.com/frostyard/clix"
	"github.com/frostyard/std/reporter"
	"github.com/spf13/cobra"
)

// componentsQuiet is `components --quiet`: print only the component names.
var componentsQuiet bool

func newComponentsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "components",
		Short: "List discovered systemd-sysupdate components",
		Long: `List the systemd-sysupdate components discovered on the system.

A component is a named grouping of .transfer/.feature files under a
sysupdate.<name>.d directory (see sysupdate.d(5) "Components"), searched
across /etc, /run, /usr/local/lib, and /usr/lib in that priority order. This
does not list the legacy default sysupdate.d directory itself; use
'updex features list' (which reads the union of the default directory and
every component below) to see everything. It refuses -C/--definitions: a
definitions override is 1 flat directory with no components.

With -q/--quiet it prints only the component names, one per line and sorted,
and no progress messages. When there are no components it prints nothing and
exits 0. Errors are still reported. With --json, stdout is the same JSON
document with or without --quiet.

OUTPUT COLUMNS:
  COMPONENT  - Component name
  SOURCE     - Highest-priority directory providing this component
  FEATURES   - Number of .feature files defined by this component`,
		Example: `  # List discovered components
  updex components

  # Print only the component names, one per line, for a script
  updex components --quiet

  # List in JSON format
  updex components --json`,
		Args: cobra.NoArgs,
		RunE: runComponents,
	}

	cmd.Flags().BoolVarP(&componentsQuiet, "quiet", "q", false, "Print only the component names, one per line, without progress messages")

	return cmd
}

func runComponents(cmd *cobra.Command, args []string) error {
	progress := newReporter()
	if componentsQuiet {
		progress = reporter.NoopReporter{}
	}
	client := newClientWithReporter(progress)

	components, err := client.Components(cmd.Context())
	if err != nil {
		return err
	}

	if clix.JSONOutput {
		_, err = clix.OutputJSON(components)
		return err
	}

	out := cmd.OutOrStdout()

	if componentsQuiet {
		for _, c := range components {
			if err := writeLine(out, c.Name); err != nil {
				return err
			}
		}
		return nil
	}

	if len(components) == 0 {
		return writeLine(out, "No components discovered.")
	}

	table := newTextTable(out)
	table.Rowf("COMPONENT\tSOURCE\tFEATURES\n")
	for _, c := range components {
		table.Rowf("%s\t%s\t%d\n", c.Name, c.SourceDir, c.FeatureCount)
	}

	return table.Flush()
}
