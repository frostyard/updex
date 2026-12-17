package updex

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/frostyard/clix"
	"github.com/frostyard/updex/v2/updex"
	"github.com/spf13/cobra"
)

// TestRunComponents_RefusesDefinitionsOverride covers #508 at the CLI:
// `updex -C <dir> components` must fail rather than print the host-wide
// component list, because a definitions override is 1 flat directory with no
// components (the SDK reports it in updex/domain.go).
func TestRunComponents_RefusesDefinitionsOverride(t *testing.T) {
	oldDefinitions := definitions
	t.Cleanup(func() { definitions = oldDefinitions })

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "local.feature"), []byte("[Feature]\nEnabled=false\n"), 0o644); err != nil {
		t.Fatalf("write feature file: %v", err)
	}
	definitions = dir

	out := &failingWriter{}
	cmd := cmdWithOut(t, out)

	err := runComponents(cmd, nil)
	if err == nil {
		t.Fatal("runComponents with -C set returned no error, want the definitions-override refusal")
	}
	want := "components cannot be combined with a definitions override (--definitions): a definitions directory has no components"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("runComponents error = %q, want it to contain %q", err.Error(), want)
	}
	if out.calls != 0 {
		t.Errorf("a failed components run wrote %d chunk(s) to stdout, want none (no table, no 'No components discovered.')", out.calls)
	}
}

// setComponentRoots gives the CLI two temporary definition roots that hold the
// named components, and restores every flag variable that runCLI can change.
// The components alternate between the roots, and the first one is in both, so
// the output order cannot come from the root order.
func setComponentRoots(t *testing.T, names ...string) {
	t.Helper()

	oldDefinitions, oldQuiet := definitions, componentsQuiet
	oldJSON, oldSilent := clix.JSONOutput, clix.Silent
	t.Cleanup(func() {
		definitions, componentsQuiet = oldDefinitions, oldQuiet
		clix.JSONOutput, clix.Silent = oldJSON, oldSilent
	})

	roots := []string{t.TempDir(), t.TempDir()}
	setRuntimePaths(t, updex.RuntimePaths{DefinitionRoots: roots})
	add := func(root, name string) {
		dir := filepath.Join(root, "sysupdate."+name+".d")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFeatureFile(t, dir, name, true)
	}
	for i, name := range names {
		add(roots[i%2], name)
		if i == 0 {
			add(roots[1], name)
		}
	}
}

func TestCLIComponentsQuiet(t *testing.T) {
	tests := []struct {
		name       string
		components []string
		args       []string
		wantStdout string
	}{
		{"long flag", []string{"zeta", "docker", "alpha"}, []string{"components", "--quiet"}, "alpha\ndocker\nzeta\n"},
		{"short flag", []string{"zeta", "docker", "alpha"}, []string{"components", "-q"}, "alpha\ndocker\nzeta\n"},
		{"no components", nil, []string{"components", "--quiet"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setComponentRoots(t, tt.components...)

			stdout, stderr, err := runCLI(t, tt.args...)
			if err != nil {
				t.Fatalf("updex %v = %v, want nil\n%s", tt.args, err, stderr)
			}
			if stdout != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout, tt.wantStdout)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want it empty", stderr)
			}
			if clix.Silent {
				t.Error("--quiet changed the process-wide clix.Silent")
			}
		})
	}
}

// TestCLIComponentsQuiet_JSONWins checks that --quiet does not change the JSON
// document on stdout, with and without components.
func TestCLIComponentsQuiet_JSONWins(t *testing.T) {
	for name, components := range map[string][]string{
		"components":    {"zeta", "alpha"},
		"no components": nil,
	} {
		t.Run(name, func(t *testing.T) {
			setComponentRoots(t, components...)

			want, stderr, err := runCLI(t, "components", "--json")
			if err != nil {
				t.Fatalf("components --json = %v, want nil\n%s", err, stderr)
			}
			var infos []updex.ComponentInfo
			if err := json.Unmarshal([]byte(want), &infos); err != nil {
				t.Fatalf("components --json returned invalid JSON: %v\n%s", err, want)
			}
			if len(infos) != len(components) {
				t.Fatalf("components --json lists %d component(s), want %d", len(infos), len(components))
			}

			got, stderr, err := runCLI(t, "components", "--quiet", "--json")
			if err != nil {
				t.Fatalf("components --quiet --json = %v, want nil\n%s", err, stderr)
			}
			if got != want {
				t.Errorf("components --quiet --json stdout = %q, want %q", got, want)
			}
			if stderr != "" {
				t.Errorf("components --quiet --json stderr = %q, want it empty", stderr)
			}
		})
	}
}

func TestCLIComponentsQuiet_ReportsErrors(t *testing.T) {
	setComponentRoots(t, "alpha")

	stdout, stderr, err := runCLI(t, "-C", t.TempDir(), "components", "--quiet")
	want := "components cannot be combined with a definitions override (--definitions)"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want it to contain %q", err, want)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want it empty", stdout)
	}
	if !strings.Contains(stderr, want) {
		t.Errorf("stderr = %q, want it to contain %q", stderr, want)
	}
}

// TestCLIComponents_DefaultOutput covers the output without --quiet, and that
// --silent removes only the progress messages.
func TestCLIComponents_DefaultOutput(t *testing.T) {
	tests := []struct {
		name         string
		components   []string
		args         []string
		wantStdout   []string
		wantProgress bool
	}{
		{"table", []string{"zeta", "alpha"}, []string{"components"}, []string{"COMPONENT", "SOURCE", "FEATURES", "alpha", "zeta"}, true},
		{"no components", nil, []string{"components"}, []string{"No components discovered.\n"}, true},
		{"silent keeps the table", []string{"zeta", "alpha"}, []string{"--silent", "components"}, []string{"COMPONENT", "SOURCE", "FEATURES", "alpha", "zeta"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setComponentRoots(t, tt.components...)

			stdout, stderr, err := runCLI(t, tt.args...)
			if err != nil {
				t.Fatalf("updex %v = %v, want nil\n%s", tt.args, err, stderr)
			}
			for _, want := range tt.wantStdout {
				if !strings.Contains(stdout, want) {
					t.Errorf("stdout = %q, want it to contain %q", stdout, want)
				}
			}
			if !tt.wantProgress {
				if stderr != "" {
					t.Errorf("stderr = %q, want it empty", stderr)
				}
				return
			}
			for _, want := range []string{"Discovering components", fmt.Sprintf("Found %d component(s)", len(tt.components))} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr = %q, want it to contain %q", stderr, want)
				}
			}
		})
	}
}

// TestComponentsQuietFlagIsLocal walks the whole command tree: only components
// has --quiet or -q, and not as a persistent flag.
func TestComponentsQuietFlagIsLocal(t *testing.T) {
	oldQuiet := componentsQuiet
	t.Cleanup(func() { componentsQuiet = oldQuiet })

	var found []string
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		if cmd.PersistentFlags().Lookup("quiet") != nil || cmd.PersistentFlags().ShorthandLookup("q") != nil {
			t.Errorf("%s has a persistent --quiet or -q flag", cmd.CommandPath())
		}
		if cmd.Flags().Lookup("quiet") != nil || cmd.Flags().ShorthandLookup("q") != nil {
			found = append(found, cmd.CommandPath())
		}
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	walk(NewRootCmd())

	if want := []string{"updex components"}; !slices.Equal(found, want) {
		t.Errorf("commands with --quiet = %v, want %v", found, want)
	}
}

func TestComponentsHelpDescribesQuiet(t *testing.T) {
	oldQuiet := componentsQuiet
	t.Cleanup(func() { componentsQuiet = oldQuiet })

	cmd := newComponentsCmd()
	if !strings.Contains(cmd.Long, "-q/--quiet") {
		t.Error("the Long help of components does not describe -q/--quiet")
	}
	if !strings.Contains(cmd.Example, "updex components --quiet") {
		t.Error("the Example help of components has no --quiet example")
	}
}
