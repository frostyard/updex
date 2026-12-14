package updex

import (
	"os"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestSnapshotWorkflowCancelsStaleRollingReleases pins the rolling-dev-release
// contract from frostyard/core ADR-0034 / ADR-0096 (and AGENTS.md "Release
// Automation"): snapshot.yml publishes after a successful Tests run on main
// that a push started; publishing runs share the goreleaser-nightly concurrency
// group with cancel-in-progress enabled so concurrent GoReleaser uploads to the
// singleton dev release cannot collide, while a run that will be skipped gets
// its own group so it can neither cancel nor replace a publish.
func TestSnapshotWorkflowCancelsStaleRollingReleases(t *testing.T) {
	data, err := os.ReadFile("../.github/workflows/snapshot.yml")
	if err != nil {
		t.Fatalf("read snapshot workflow: %v", err)
	}

	var workflow struct {
		On struct {
			WorkflowRun struct {
				Workflows []string `yaml:"workflows"`
				Types     []string `yaml:"types"`
				Branches  []string `yaml:"branches"`
			} `yaml:"workflow_run"`
		} `yaml:"on"`
		Concurrency *struct {
			Group            string `yaml:"group"`
			CancelInProgress any    `yaml:"cancel-in-progress"`
		} `yaml:"concurrency"`
		Permissions map[string]string `yaml:"permissions"`
		Jobs        map[string]struct {
			If          string            `yaml:"if"`
			Permissions map[string]string `yaml:"permissions"`
			Concurrency *struct {
				Group            string `yaml:"group"`
				CancelInProgress any    `yaml:"cancel-in-progress"`
			} `yaml:"concurrency"`
			Steps []struct {
				Uses string         `yaml:"uses"`
				With map[string]any `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatalf("parse snapshot workflow: %v", err)
	}

	if workflow.Concurrency == nil {
		t.Fatal("workflow-level concurrency is missing (core ADR-0096: the concurrency block must be at workflow level)")
	}
	// Parse the boolean, not the string: `cancel-in-progress: "true"` is a
	// string YAML scalar and GitHub treats it differently from the boolean.
	if got, ok := workflow.Concurrency.CancelInProgress.(bool); !ok || !got {
		t.Errorf("workflow-level concurrency.cancel-in-progress = %v (%T), want boolean true (core ADR-0034: cancel stale rolling dev releases)",
			workflow.Concurrency.CancelInProgress, workflow.Concurrency.CancelInProgress)
	}

	trigger := workflow.On.WorkflowRun
	if !slices.Contains(trigger.Workflows, "Tests") {
		t.Errorf("on.workflow_run.workflows = %v, want it to include %q (core ADR-0034: snapshot follows the Tests workflow)", trigger.Workflows, "Tests")
	}
	if !slices.Contains(trigger.Types, "completed") {
		t.Errorf("on.workflow_run.types = %v, want it to include %q (core ADR-0034)", trigger.Types, "completed")
	}
	if !slices.Contains(trigger.Branches, "main") {
		t.Errorf("on.workflow_run.branches = %v, want it to include %q (core ADR-0034: snapshot follows main)", trigger.Branches, "main")
	}

	job, ok := workflow.Jobs["snapshot"]
	if !ok {
		t.Fatal("snapshot workflow is missing the snapshot job (core ADR-0034)")
	}
	if job.Concurrency != nil {
		t.Errorf("snapshot job concurrency = %+v, want none (core ADR-0096: the concurrency block belongs at workflow level)", *job.Concurrency)
	}
	// Least privilege (frostyard/core ADR-0071 row B5): the workflow grants
	// nothing at the top, and the one job that publishes the dev release
	// holds the only write scope it needs.
	if workflow.Permissions == nil || len(workflow.Permissions) != 0 {
		t.Errorf("top-level permissions = %v, want `{}` (core ADR-0071 B5)", workflow.Permissions)
	}
	if len(job.Permissions) != 1 || job.Permissions["contents"] != "write" {
		t.Errorf("snapshot job permissions = %v, want exactly {contents: write} (core ADR-0071 B5)", job.Permissions)
	}

	const wantIf = "${{ github.event.workflow_run.conclusion == 'success' && github.event.workflow_run.event == 'push' }}"
	if job.If != wantIf {
		t.Errorf("snapshot job guard = %q, want exactly %q (core ADR-0034: only a successful Tests run started by a push publishes the dev release)", job.If, wantIf)
	}
	wantCondition := strings.TrimSuffix(strings.TrimPrefix(job.If, "${{ "), " }}")
	wantGroup := "${{ " + wantCondition + " && 'goreleaser-nightly' || format('snapshot-skipped-{0}', github.run_id) }}"
	if got := workflow.Concurrency.Group; got != wantGroup {
		t.Errorf("workflow-level concurrency.group = %q, want exactly %q (core ADR-0096: publishing runs share goreleaser-nightly and skipped runs get their own group keyed on the job's if)", got, wantGroup)
	}

	const wantRef = "${{ github.event.workflow_run.head_sha }}"
	var checkoutSteps []struct {
		Uses string
		With map[string]any
	}
	for _, step := range job.Steps {
		if strings.HasPrefix(step.Uses, "actions/checkout@") {
			checkoutSteps = append(checkoutSteps, struct {
				Uses string
				With map[string]any
			}{Uses: step.Uses, With: step.With})
		}
	}
	if len(checkoutSteps) != 1 {
		t.Fatalf("snapshot job has %d actions/checkout steps, want exactly 1 so the tested commit is unambiguous", len(checkoutSteps))
	}
	if got, ok := checkoutSteps[0].With["ref"].(string); !ok || got != wantRef {
		t.Errorf("snapshot checkout ref = %v (%T), want exactly %q so publication uses the commit whose Tests run succeeded",
			checkoutSteps[0].With["ref"], checkoutSteps[0].With["ref"], wantRef)
	}
}
