package updex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoWorkflowRequestsACopilotReview pins ADR-0023: no workflow asks
// Copilot to review a pull request. It looks for the reviewer's login and for
// the @copilot name that `gh pr edit --add-reviewer` accepts. The
// ai-fix-requested workflow assigns issues to another login,
// copilot-swe-agent, and is not affected.
func TestNoWorkflowRequestsACopilotReview(t *testing.T) {
	var files []string
	for _, pattern := range []string{"../.github/workflows/*.yml", "../.github/workflows/*.yaml"} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatalf("list workflows: %v", err)
		}
		files = append(files, matches...)
	}
	if len(files) == 0 {
		t.Fatal("no workflows found under ../.github/workflows")
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", filepath.Base(file), err)
		}
		workflow := strings.ToLower(string(data))
		for _, forbidden := range []string{"copilot-pull-request-reviewer", "@copilot"} {
			if strings.Contains(workflow, forbidden) {
				t.Errorf("%s contains %q: updex requests no Copilot review (ADR-0023)", filepath.Base(file), forbidden)
			}
		}
	}
}
