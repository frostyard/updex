package updex

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frostyard/clix"
	"github.com/frostyard/updex/v2/internal/testutil"
	"github.com/frostyard/updex/v2/sysext"
	"github.com/frostyard/updex/v2/updex"
	"github.com/spf13/cobra"
)

func writeFeatureFile(t *testing.T, configDir, name string, enabled bool) {
	t.Helper()
	enabledStr := "false"
	if enabled {
		enabledStr = "true"
	}
	content := "[Feature]\nDescription=Test feature\nEnabled=" + enabledStr + "\n"
	if err := os.WriteFile(filepath.Join(configDir, name+".feature"), []byte(content), 0644); err != nil {
		t.Fatalf("failed to write feature file: %v", err)
	}
}

func writeFeatureTransferFile(t *testing.T, configDir, targetDir, component, feature, baseURL string) {
	t.Helper()
	writeTransferFile(t, configDir, targetDir, component, feature, baseURL, component+".raw")
}

// writeTransferFile writes a transfer for component, optionally with a
// CurrentSymlink. An empty currentSymlink omits the line, which is the layout
// of an image merged straight out of its staging directory (as on snosi).
func writeTransferFile(t *testing.T, configDir, targetDir, component, feature, baseURL, currentSymlink string) {
	t.Helper()
	currentSymlinkLine := ""
	if currentSymlink != "" {
		currentSymlinkLine = "CurrentSymlink=" + currentSymlink + "\n"
	}
	content := `[Transfer]
Features=` + feature + `
Verify=false

[Source]
Type=url-file
Path=` + baseURL + `
MatchPattern=` + component + `_@v.raw

[Target]
Path=` + targetDir + `
MatchPattern=` + component + `_@v.raw
` + currentSymlinkLine
	if err := os.WriteFile(filepath.Join(configDir, component+".transfer"), []byte(content), 0644); err != nil {
		t.Fatalf("failed to write transfer file: %v", err)
	}
}

func sha256Hex(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	original := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create stdout pipe: %v", err)
	}
	os.Stdout = w
	defer func() {
		os.Stdout = original
	}()

	runErr := fn()
	if err := w.Close(); err != nil {
		t.Fatalf("failed to close stdout pipe: %v", err)
	}

	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatalf("failed to read stdout: %v", err)
	}

	return buf.String(), runErr
}

func TestRunFeaturesUpdate_ThreadsDryRun(t *testing.T) {
	configDir := t.TempDir()
	targetDir := t.TempDir()

	extContent := []byte("fake extension content")
	server := testutil.NewTestServer(t, testutil.TestServerFiles{
		Files: map[string]string{
			"testext_1.0.0.raw": sha256Hex(extContent),
		},
		Content: map[string][]byte{
			"testext_1.0.0.raw": extContent,
		},
	})
	defer server.Close()

	writeFeatureFile(t, configDir, "testfeature", true)
	writeFeatureTransferFile(t, configDir, targetDir, "testext", "testfeature", server.URL)

	oldDefinitions, oldNoRefresh, oldFeatureUpdateNoVac := definitions, noRefresh, featureUpdateNoVac
	oldDryRun, oldJSONOutput := clix.DryRun, clix.JSONOutput
	oldGetEUID := getEUID
	t.Cleanup(func() {
		definitions = oldDefinitions
		noRefresh = oldNoRefresh
		featureUpdateNoVac = oldFeatureUpdateNoVac
		clix.DryRun = oldDryRun
		clix.JSONOutput = oldJSONOutput
		getEUID = oldGetEUID
	})

	definitions = configDir
	noRefresh = false
	featureUpdateNoVac = false
	clix.DryRun = true
	clix.JSONOutput = false
	getEUID = func() int { return 0 }

	output, err := captureStdout(t, func() error {
		cmd := &cobra.Command{}
		cmd.SetContext(t.Context())
		return runFeaturesUpdate(cmd, nil)
	})
	if err != nil {
		t.Fatalf("runFeaturesUpdate failed: %v", err)
	}
	if !strings.Contains(output, "[DRY RUN]") {
		t.Fatalf("expected dry-run header in output, got:\n%s", output)
	}
	if !strings.Contains(output, "would download") {
		t.Fatalf("expected would-download status in output, got:\n%s", output)
	}
	if _, err := os.Stat(filepath.Join(targetDir, "testext_1.0.0.raw")); !os.IsNotExist(err) {
		t.Error("expected CLI dry-run to avoid downloading the extension file")
	}
	if _, err := os.Lstat(filepath.Join(targetDir, "testext.raw")); !os.IsNotExist(err) {
		t.Error("expected CLI dry-run to avoid creating the current symlink")
	}
}

// TestRunFeaturesCheck_JSONErrorPathEmitsArray verifies that on the error path
// (here: --definitions combined with --component, which fails loadDomain), the
// --json output on stdout is `[]`, never `null`. The command still returns
// an error.
func TestRunFeaturesCheck_JSONErrorPathEmitsArray(t *testing.T) {
	oldDefinitions, oldComponent, oldJSONOutput := definitions, featureComponent, clix.JSONOutput
	t.Cleanup(func() {
		definitions = oldDefinitions
		featureComponent = oldComponent
		clix.JSONOutput = oldJSONOutput
	})

	definitions = t.TempDir()
	featureComponent = "somecomponent" // combining the two makes loadDomain fail
	clix.JSONOutput = true

	output, err := captureStdout(t, func() error {
		cmd := &cobra.Command{}
		cmd.SetContext(t.Context())
		return runFeaturesCheck(cmd, nil)
	})
	if err == nil {
		t.Fatal("expected an error on the --definitions + --component path")
	}
	if strings.TrimSpace(output) != "[]" {
		t.Errorf("expected stdout []; got %q", output)
	}
}

// TestRunFeaturesCheck_TextMarksFailedComponent verifies that a component
// whose manifest cannot be fetched is rendered as UPDATE=error in the text
// table (never as "no") and that the command returns the SDK's aggregate
// error so the process exits non-zero.
func TestRunFeaturesCheck_TextMarksFailedComponent(t *testing.T) {
	oldDefinitions, oldComponent, oldJSONOutput := definitions, featureComponent, clix.JSONOutput
	t.Cleanup(func() {
		definitions = oldDefinitions
		featureComponent = oldComponent
		clix.JSONOutput = oldJSONOutput
	})

	configDir := t.TempDir()
	targetDir := t.TempDir()
	server := testutil.NewErrorServer(t, 404)
	defer server.Close()
	writeFeatureFile(t, configDir, "testfeature", true)
	writeFeatureTransferFile(t, configDir, targetDir, "testext", "testfeature", server.URL)

	definitions = configDir
	featureComponent = ""
	clix.JSONOutput = false

	output, err := captureStdout(t, func() error {
		cmd := &cobra.Command{}
		cmd.SetContext(t.Context())
		return runFeaturesCheck(cmd, nil)
	})
	if err == nil {
		t.Fatal("expected a non-nil error when a component cannot be checked")
	}
	if !strings.Contains(output, "testext") {
		t.Fatalf("expected the failed component in the table, got %q", output)
	}
	var row string
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "testext") {
			row = line
		}
	}
	fields := strings.Fields(row)
	if len(fields) != 7 || fields[6] != "error" {
		t.Errorf("expected UPDATE column 'error' for the failed component, got row %q", row)
	}
}

func TestRunFeaturesUpdate_JSONRebootAdvice(t *testing.T) {
	const image = "testext_1.0.0.raw"
	const rebootAdvice = "Reboot required to activate changes"
	content := []byte("fake extension content")
	server := testutil.NewTestServer(t, testutil.TestServerFiles{
		Files:   map[string]string{image: sha256Hex(content)},
		Content: map[string][]byte{image: content},
	})
	defer server.Close()

	oldDefinitions, oldNoRefresh, oldNoVac := definitions, noRefresh, featureUpdateNoVac
	oldDryRun, oldJSONOutput, oldSilent := clix.DryRun, clix.JSONOutput, clix.Silent
	oldGetEUID, oldRunner := getEUID, sysextRunner
	t.Cleanup(func() {
		definitions, noRefresh, featureUpdateNoVac = oldDefinitions, oldNoRefresh, oldNoVac
		clix.DryRun, clix.JSONOutput, clix.Silent = oldDryRun, oldJSONOutput, oldSilent
		getEUID, sysextRunner = oldGetEUID, oldRunner
	})
	featureUpdateNoVac = true
	clix.DryRun, clix.JSONOutput, clix.Silent = false, true, true
	getEUID = func() int { return 0 }

	for _, tc := range []struct {
		name       string
		staged     bool
		noRefresh  bool
		refreshErr error
		wantAdvice string
	}{
		{name: "download then refresh"},
		{name: "relink then refresh", staged: true},
		{name: "no refresh", noRefresh: true, wantAdvice: rebootAdvice},
		{name: "failed refresh", refreshErr: errors.New("systemd-sysext refresh: exit status 1"), wantAdvice: rebootAdvice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			definitions = t.TempDir()
			targetDir := t.TempDir()
			writeFeatureFile(t, definitions, "testfeature", true)
			writeFeatureTransferFile(t, definitions, targetDir, "testext", "testfeature", server.URL)
			if tc.staged {
				if err := os.WriteFile(filepath.Join(targetDir, image), content, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			noRefresh = tc.noRefresh
			runner := &sysext.MockRunner{RefreshErr: tc.refreshErr}
			sysextRunner = runner
			out, err := captureStdout(t, func() error {
				cmd := &cobra.Command{}
				cmd.SetContext(t.Context())
				return runFeaturesUpdate(cmd, nil)
			})
			if tc.refreshErr != nil {
				if !errors.Is(err, updex.ErrRefreshFailed) {
					t.Fatalf("runFeaturesUpdate: %v, want ErrRefreshFailed", err)
				}
			} else if err != nil {
				t.Fatalf("runFeaturesUpdate: %v", err)
			}
			if runner.RefreshCalled == tc.noRefresh {
				t.Errorf("Refresh called = %t, want %t", runner.RefreshCalled, !tc.noRefresh)
			}
			var results []updex.UpdateFeaturesResult
			if err := json.Unmarshal([]byte(out), &results); err != nil || len(results) != 1 || len(results[0].Results) != 1 {
				t.Fatalf("expected one JSON transfer result: %v\n%s", err, out)
			}
			r := results[0].Results[0]
			if !r.Installed || !r.Linked || r.Downloaded == tc.staged || r.Error != "" {
				t.Errorf("unexpected transfer result: %+v", r)
			}
			if r.NextActionMessage != tc.wantAdvice || (tc.wantAdvice == "" && strings.Contains(out, `"next_action_message"`)) {
				t.Errorf("next_action_message = %q, want %q (omitted when empty)", r.NextActionMessage, tc.wantAdvice)
			}
		})
	}
}

// TestRunFeaturesUpdate_JSONStdoutCarriesOnlyTheResult verifies that a
// --json run whose SDK call reports progress puts exactly one JSON document
// (the result array) on stdout, and the progress events on stderr as JSON
// Lines. Before this contract the clix reporter wrote them to stdout, in front
// of the result, so no consumer could parse stdout as one document.
func TestRunFeaturesUpdate_JSONStdoutCarriesOnlyTheResult(t *testing.T) {
	configDir := t.TempDir()
	targetDir := t.TempDir()

	extContent := []byte("fake extension content")
	server := testutil.NewTestServer(t, testutil.TestServerFiles{
		Files:   map[string]string{"testext_1.0.0.raw": sha256Hex(extContent)},
		Content: map[string][]byte{"testext_1.0.0.raw": extContent},
	})
	defer server.Close()
	writeFeatureFile(t, configDir, "testfeature", true)
	writeFeatureTransferFile(t, configDir, targetDir, "testext", "testfeature", server.URL)

	oldDefinitions, oldNoRefresh, oldNoVac := definitions, noRefresh, featureUpdateNoVac
	oldJSONOutput, oldSilent := clix.JSONOutput, clix.Silent
	oldGetEUID, oldRunner, oldStderr := getEUID, sysextRunner, clix.Stderr
	t.Cleanup(func() {
		definitions, noRefresh, featureUpdateNoVac = oldDefinitions, oldNoRefresh, oldNoVac
		clix.JSONOutput, clix.Silent = oldJSONOutput, oldSilent
		getEUID, sysextRunner, clix.Stderr = oldGetEUID, oldRunner, oldStderr
	})
	definitions = configDir
	noRefresh = true
	featureUpdateNoVac = true
	clix.JSONOutput = true
	clix.Silent = false
	getEUID = func() int { return 0 }
	sysextRunner = &sysext.MockRunner{}
	var errBuf bytes.Buffer
	clix.Stderr = &errBuf

	output, err := captureStdout(t, func() error {
		cmd := &cobra.Command{}
		cmd.SetContext(t.Context())
		return runFeaturesUpdate(cmd, nil)
	})
	if err != nil {
		t.Fatalf("runFeaturesUpdate failed: %v", err)
	}

	var results []updex.UpdateFeaturesResult
	if jsonErr := json.Unmarshal([]byte(output), &results); jsonErr != nil {
		t.Fatalf("stdout is not exactly one JSON document: %v\n%s", jsonErr, output)
	}
	if len(results) != 1 || len(results[0].Results) != 1 || !results[0].Results[0].Downloaded {
		t.Errorf("unexpected update results: %+v", results)
	}
	if strings.Contains(output, `"type"`) {
		t.Errorf("stdout carries a progress event:\n%s", output)
	}
	if !strings.Contains(errBuf.String(), `"type":"message"`) {
		t.Errorf("stderr does not carry the JSON progress event: %q", errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "Installed version") {
		t.Errorf("stderr does not carry the install message: %q", errBuf.String())
	}
}

// A newer staged image needs no download, but isn't up to date if the link
// still points to an older version. Test the preview and the actual update.
func TestRunFeaturesUpdate_TextShowsStagedRelink(t *testing.T) {
	configDir := t.TempDir()
	targetDir := t.TempDir()

	extContent := []byte("fake extension content")
	server := testutil.NewTestServer(t, testutil.TestServerFiles{
		Files:   map[string]string{"testext_1.0.0.raw": sha256Hex(extContent)},
		Content: map[string][]byte{"testext_1.0.0.raw": extContent},
	})
	defer server.Close()
	writeFeatureFile(t, configDir, "testfeature", true)
	writeFeatureTransferFile(t, configDir, targetDir, "testext", "testfeature", server.URL)
	linkDir := t.TempDir()
	setRuntimePaths(t, updex.RuntimePaths{SysextLinkDir: linkDir})
	oldPath := filepath.Join(targetDir, "testext_1.0.0.raw")
	newPath := filepath.Join(targetDir, "testext_2.0.0.raw")
	for _, path := range []string{oldPath, newPath} {
		if err := os.WriteFile(path, extContent, 0o644); err != nil {
			t.Fatalf("stage the image: %v", err)
		}
	}
	linkPath := filepath.Join(linkDir, "testext.raw")
	if err := os.Symlink(oldPath, linkPath); err != nil {
		t.Fatal(err)
	}

	oldDefinitions, oldNoRefresh, oldNoVac := definitions, noRefresh, featureUpdateNoVac
	oldJSONOutput, oldSilent, oldDryRun := clix.JSONOutput, clix.Silent, clix.DryRun
	oldGetEUID := getEUID
	t.Cleanup(func() {
		definitions, noRefresh, featureUpdateNoVac = oldDefinitions, oldNoRefresh, oldNoVac
		clix.JSONOutput, clix.Silent, clix.DryRun = oldJSONOutput, oldSilent, oldDryRun
		getEUID = oldGetEUID
	})
	definitions = configDir
	noRefresh = true
	featureUpdateNoVac = true
	clix.JSONOutput = false
	clix.Silent = true
	getEUID = func() int { return 0 }

	for _, tc := range []struct {
		name       string
		dryRun     bool
		wantStatus string
		wantTarget string
	}{
		{name: "preview", dryRun: true, wantStatus: "would link", wantTarget: oldPath},
		{name: "apply", wantStatus: "linked", wantTarget: newPath},
		{name: "preview already linked", dryRun: true, wantStatus: "up to date", wantTarget: newPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clix.DryRun = tc.dryRun
			cmd := &cobra.Command{}
			cmd.SetContext(t.Context())
			var out bytes.Buffer
			cmd.SetOut(&out)
			if err := runFeaturesUpdate(cmd, nil); err != nil {
				t.Fatalf("runFeaturesUpdate failed: %v", err)
			}
			var row string
			for _, line := range strings.Split(out.String(), "\n") {
				if strings.Contains(line, "testext") {
					row = strings.Join(strings.Fields(line), " ")
				}
			}
			if want := "testfeature testext 2.0.0 " + tc.wantStatus; row != want {
				t.Errorf("row = %q, want %q", row, want)
			}
			if got, err := os.Readlink(linkPath); err != nil || got != tc.wantTarget {
				t.Errorf("link = %q (%v), want %q", got, err, tc.wantTarget)
			}
		})
	}
}

// TestRunFeaturesUpdate_JSONErrorPathEmitsArray is the update analog. It also
// sets getEUID to root so the requireRoot() guard is not what fails.
func TestRunFeaturesUpdate_JSONErrorPathEmitsArray(t *testing.T) {
	oldDefinitions, oldComponent, oldJSONOutput := definitions, featureComponent, clix.JSONOutput
	oldGetEUID := getEUID
	t.Cleanup(func() {
		definitions = oldDefinitions
		featureComponent = oldComponent
		clix.JSONOutput = oldJSONOutput
		getEUID = oldGetEUID
	})

	definitions = t.TempDir()
	featureComponent = "somecomponent"
	clix.JSONOutput = true
	getEUID = func() int { return 0 }

	output, err := captureStdout(t, func() error {
		cmd := &cobra.Command{}
		cmd.SetContext(t.Context())
		return runFeaturesUpdate(cmd, nil)
	})
	if err == nil {
		t.Fatal("expected an error on the --definitions + --component path")
	}
	if strings.TrimSpace(output) != "[]" {
		t.Errorf("expected stdout []; got %q", output)
	}
}

func TestFormatOrigin(t *testing.T) {
	tests := []struct {
		name string
		info updex.FeatureInfo
		want string
	}{
		{
			name: "catalog shows the bare catalog name",
			info: updex.FeatureInfo{Origin: updex.FeatureOriginCatalog, OriginName: "fedora"},
			want: "fedora",
		},
		{
			name: "image is prefixed so it cannot read as a catalog",
			info: updex.FeatureInfo{Origin: updex.FeatureOriginImage, OriginName: "ucore"},
			want: "image:ucore",
		},
		{
			name: "image without an identifier degrades to the kind",
			info: updex.FeatureInfo{Origin: updex.FeatureOriginImage},
			want: "image",
		},
		{
			name: "local etc",
			info: updex.FeatureInfo{Origin: updex.FeatureOriginLocal, OriginName: "etc"},
			want: "local:etc",
		},
		{
			name: "local usr",
			info: updex.FeatureInfo{Origin: updex.FeatureOriginLocal, OriginName: "usr"},
			want: "local:usr",
		},
		{
			name: "local run",
			info: updex.FeatureInfo{Origin: updex.FeatureOriginLocal, OriginName: "run"},
			want: "local:run",
		},
		{
			name: "unknown",
			info: updex.FeatureInfo{Origin: updex.FeatureOriginUnknown},
			want: "unknown",
		},
		{
			name: "empty origin falls back to unknown",
			info: updex.FeatureInfo{},
			want: "unknown",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatOrigin(tc.info); got != tc.want {
				t.Errorf("formatOrigin() = %q, want %q", got, tc.want)
			}
		})
	}
}

// setFeatureJSONJoinFlags prepares the globals the feature join tests share
// and restores each one on cleanup: --definitions combined with --component
// (which fails loadDomain with a fixed message), JSON output, a root EUID, and
// Silent so no progress output leaves the fixture.
func setFeatureJSONJoinFlags(t *testing.T) {
	t.Helper()
	oldDefinitions, oldComponent, oldJSONOutput, oldStdout := definitions, featureComponent, clix.JSONOutput, clix.Stdout
	oldSilent, oldGetEUID := clix.Silent, getEUID
	t.Cleanup(func() {
		definitions = oldDefinitions
		featureComponent = oldComponent
		clix.JSONOutput = oldJSONOutput
		clix.Stdout = oldStdout
		clix.Silent = oldSilent
		getEUID = oldGetEUID
	})

	definitions = t.TempDir()
	featureComponent = "somecomponent"
	clix.JSONOutput = true
	clix.Silent = true
	getEUID = func() int { return 0 }
}

// assertFeatureJSONJoinSDKFailure checks that the baseline SDK error is the
// intended --definitions/--component rejection rather than any non-nil error.
// The message carries no temp path, so the match is fixture independent.
func assertFeatureJSONJoinSDKFailure(t *testing.T, sdkErr error) {
	t.Helper()
	const want = "cannot combine --definitions with --component"
	if sdkErr.Error() != want {
		t.Fatalf("baseline SDK error = %q, want %q", sdkErr, want)
	}
}

// assertJSONJoinOrderIsSDKFirst checks the errors.Join(err, jsonErr) order
// contract shared by the feature and catalog handlers: the diagnostic prints
// the SDK error before the JSON writer failure. errors.Join separates the
// operands with a newline, so the SDK text must be the leading part and the
// writer sentinel must appear in the remainder after it. The writer identity
// is checked with errors.Is so the assertion does not pin unrelated wrapper
// text from the JSON encoder.
//
// Intended order for every covered JSON diagnostic (features check, update,
// enable, disable, rollback; catalog add, remove): the SDK failure first, then
// the JSON writer failure, as documented in docs/specs/cli-reference.md.
func assertJSONJoinOrderIsSDKFirst(t *testing.T, joined, sdkErr error) {
	t.Helper()
	if joined == nil {
		t.Fatal("joined error is nil, want the SDK error joined with the JSON writer failure")
	}
	if !errors.Is(joined, errJSONOutputRefused) {
		t.Fatalf("joined error = %v, want it to wrap %v", joined, errJSONOutputRefused)
	}
	joinedStr := joined.Error()
	if !strings.HasPrefix(joinedStr, sdkErr.Error()+"\n") {
		t.Fatalf("joined error did not report the SDK error first: got %q, want it to start with %q followed by a newline", joinedStr, sdkErr)
	}
	if !strings.Contains(joinedStr[len(sdkErr.Error())+1:], errJSONOutputRefused.Error()) {
		t.Fatalf("joined error dropped the JSON writer failure after the SDK error: got %q, want the remainder after %q to contain %q", joinedStr, sdkErr, errJSONOutputRefused)
	}
}

// TestRunFeaturesEnable_JSONJoinReportsSDKErrorBeforeWriterFailure is the
// runFeaturesEnable sibling of TestRunFeaturesCheck_JoinsSDKAndJSONOutputErrors:
// a failing enable and a JSON stdout that cannot be written are both reported,
// the SDK error first.
func TestRunFeaturesEnable_JSONJoinReportsSDKErrorBeforeWriterFailure(t *testing.T) {
	setFeatureJSONJoinFlags(t)

	// Baseline: the SDK error alone, with a JSON writer that works.
	var buf bytes.Buffer
	clix.Stdout = &buf
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	sdkErr := runFeaturesEnable(cmd, []string{"testfeature"})
	if sdkErr == nil {
		t.Fatal("expected a non-nil SDK error on the --definitions + --component path")
	}
	assertFeatureJSONJoinSDKFailure(t, sdkErr)

	clix.Stdout = refusingJSONWriter{}
	joined := runFeaturesEnable(cmd, []string{"testfeature"})
	assertJSONJoinOrderIsSDKFirst(t, joined, sdkErr)
}

// TestRunFeaturesDisable_JSONJoinReportsSDKErrorBeforeWriterFailure is the
// runFeaturesDisable sibling of TestRunFeaturesCheck_JoinsSDKAndJSONOutputErrors:
// a failing disable and a JSON stdout that cannot be written are both
// reported, the SDK error first.
func TestRunFeaturesDisable_JSONJoinReportsSDKErrorBeforeWriterFailure(t *testing.T) {
	setFeatureJSONJoinFlags(t)

	// Baseline: the SDK error alone, with a JSON writer that works.
	var buf bytes.Buffer
	clix.Stdout = &buf
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	sdkErr := runFeaturesDisable(cmd, []string{"testfeature"})
	if sdkErr == nil {
		t.Fatal("expected a non-nil SDK error on the --definitions + --component path")
	}
	assertFeatureJSONJoinSDKFailure(t, sdkErr)

	clix.Stdout = refusingJSONWriter{}
	joined := runFeaturesDisable(cmd, []string{"testfeature"})
	assertJSONJoinOrderIsSDKFirst(t, joined, sdkErr)
}

// TestRunFeaturesRollback_JSONJoinReportsSDKErrorBeforeWriterFailure is the
// runFeaturesRollback sibling of TestRunFeaturesCheck_JoinsSDKAndJSONOutputErrors:
// a failing rollback and a JSON stdout that cannot be written are both
// reported, the SDK error first.
func TestRunFeaturesRollback_JSONJoinReportsSDKErrorBeforeWriterFailure(t *testing.T) {
	setFeatureJSONJoinFlags(t)

	// Baseline: the SDK error alone, with a JSON writer that works.
	var buf bytes.Buffer
	clix.Stdout = &buf
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	sdkErr := runFeaturesRollback(cmd, []string{"testfeature"})
	if sdkErr == nil {
		t.Fatal("expected a non-nil SDK error on the --definitions + --component path")
	}
	assertFeatureJSONJoinSDKFailure(t, sdkErr)

	clix.Stdout = refusingJSONWriter{}
	joined := runFeaturesRollback(cmd, []string{"testfeature"})
	assertJSONJoinOrderIsSDKFirst(t, joined, sdkErr)
}
