package updex

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/frostyard/updex/v2/internal/testutil"
	"github.com/frostyard/updex/v2/systemd"
	"go.yaml.in/yaml/v3"
)

// packagedUnitDestinations are the paths the frostyard-updex package installs
// the auto-update units to (ADR-0016 "Units").
var packagedUnitDestinations = map[string]string{
	"updex-update.timer":   "/usr/lib/systemd/system/updex-update.timer",
	"updex-update.service": "/usr/lib/systemd/system/updex-update.service",
	// ADR-0021: the boot-time suite-switch unit.
	"updex-suite-switch.service": "/usr/lib/systemd/system/updex-suite-switch.service",
}

// TestUnitsHookMatchesGenerator pins the release unit hook: GoReleaser's
// before-hook scripts/units.sh runs `go run ./cmd/updex-cli units
// --output-dir units`, and nfpms.contents installs the two files from there.
// This runs that script into a temporary directory and compares the files byte
// for byte with systemd.GenerateTimer/GenerateService(DaemonUnits()), the text
// `updex daemon enable` writes (ADR-0016: a contract test fails when the
// packaged units and the generator differ). It also pins the lines that the
// ADR makes the contract, on the generated files themselves, so a change to
// the units has to change this test too. Skipped under -short like the
// man-page hook test, so the race job stays fast.
func TestUnitsHookMatchesGenerator(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping the go run units hook check in -short mode")
	}

	out := filepath.Join(t.TempDir(), "units")
	// The packaged units are 0644 (a package input, not a private file); the
	// child process inherits this umask, so the hook must set the mode itself
	// (issue #524).
	testutil.Umask(t, 0o077)
	cmd := exec.Command("sh", "scripts/units.sh", out)
	cmd.Dir = ".." // the module root, where GoReleaser runs the hook
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s: %v\nstderr:\n%s", strings.Join(cmd.Args, " "), err, stderr.String())
	}

	timer, service := DaemonUnits()
	want := map[string]string{
		"updex-update.timer":         systemd.GenerateTimer(timer),
		"updex-update.service":       systemd.GenerateService(service),
		"updex-suite-switch.service": systemd.GenerateService(SuiteSwitchUnit()),
	}

	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatalf("read generated units: %v", err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if wantNames := []string{"updex-suite-switch.service", "updex-update.service", "updex-update.timer"}; !slices.Equal(names, wantNames) {
		t.Fatalf("generated files = %v, want exactly %v", names, wantNames)
	}

	got := map[string]string{}
	for name, expected := range want {
		path := filepath.Join(out, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		got[name] = string(data)
		if string(data) != expected {
			t.Errorf("%s differs from the generator output\n--- generated file ---\n%s--- generator ---\n%s", name, data, expected)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o644 {
			t.Errorf("%s mode = %v, want 0644", name, info.Mode().Perm())
		}
		if strings.HasPrefix(string(data), "#") {
			t.Errorf("%s starts with a comment; the ownership marker belongs only to units that `daemon enable` writes to /etc", name)
		}
	}

	wantLines := map[string][]string{
		"updex-update.timer": {
			"OnCalendar=*-*-* 00/6:00:00",
			"RandomizedDelaySec=3600s",
			"Persistent=true",
			"WantedBy=timers.target",
		},
		"updex-update.service": append([]string{
			"Wants=network-online.target",
			"After=network-online.target",
			"ConditionACPower=true",
			"Type=oneshot",
			"ExecStart=/usr/bin/updex features update --no-refresh",
			"TimeoutStartSec=2h",
		}, systemd.SandboxDirectives...),
		// ADR-0021: once per boot, before the timer's service, after the
		// network; it refreshes, so only the namespace-free sandbox lines.
		"updex-suite-switch.service": append([]string{
			"Wants=network-online.target",
			"After=sysinit.target basic.target network-online.target",
			"Before=updex-update.service shutdown.target",
			"DefaultDependencies=no",
			"Conflicts=shutdown.target",
			// ADR-0022: a bounded retry of a failed run.
			"StartLimitIntervalSec=12h",
			"StartLimitBurst=4",
			"Type=oneshot",
			"ExecStart=/usr/bin/updex features update --suite-switch",
			"TimeoutStartSec=2h",
			"Restart=on-failure",
			"RestartSec=5min",
			"[Install]",
			"WantedBy=multi-user.target",
		}, systemd.RefreshSandboxDirectives...),
	}
	for name, lines := range wantLines {
		have := strings.Split(got[name], "\n")
		for _, line := range lines {
			if !slices.Contains(have, line) {
				t.Errorf("%s has no line %q:\n%s", name, line, got[name])
			}
		}
	}
	if strings.Contains(got["updex-update.service"], "[Install]") {
		t.Error("the service has an [Install] section; only the timer is enabled")
	}
	// A private mount namespace would hide the merged images from the host,
	// and the refresh must write /etc, attach loop devices and load modules.
	for _, forbidden := range []string{"ProtectSystem=", "ProtectHome=", "PrivateTmp=", "RestrictNamespaces=", "ProtectKernelModules=", "ProtectClock=", "RestrictAddressFamilies=", "ConditionACPower="} {
		if strings.Contains(got["updex-suite-switch.service"], forbidden) {
			t.Errorf("updex-suite-switch.service sets %s, which the refresh cannot run under", forbidden)
		}
	}
	assertSuiteSwitchRetry(t, got["updex-suite-switch.service"])
	assertBootDoesNotWaitForSuiteSwitch(t, got)
}

// unitSections returns the directive lines of a unit file by section name
// ("Unit", "Service", "Install"), without comments and empty lines.
func unitSections(text string) map[string][]string {
	sections := map[string][]string{}
	section := ""
	for line := range strings.SplitSeq(text, "\n") {
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			section = strings.Trim(line, "[]")
		default:
			sections[section] = append(sections[section], line)
		}
	}
	return sections
}

// assertSuiteSwitchRetry pins the bounded retry of updex-suite-switch.service
// (ADR-0022): the start limit in [Unit], where systemd reads it, the restart
// in [Service], once each, and the bound that ties their values together
// (suiteSwitchRetryBound).
func assertSuiteSwitchRetry(t *testing.T, text string) {
	t.Helper()
	if err := suiteSwitchRetryBound(text); err != nil {
		t.Errorf("updex-suite-switch.service: %v:\n%s", err, text)
	}
	sections := unitSections(text)
	for section, lines := range map[string][]string{
		"Unit":    {"StartLimitIntervalSec=12h", "StartLimitBurst=4"},
		"Service": {"Type=oneshot", "Restart=on-failure", "RestartSec=5min"},
	} {
		for _, line := range lines {
			if !slices.Contains(sections[section], line) {
				t.Errorf("updex-suite-switch.service [%s] has no line %q:\n%s", section, line, text)
			}
		}
	}
	for _, key := range []string{"StartLimitIntervalSec=", "StartLimitBurst=", "Restart=", "RestartSec="} {
		if n := strings.Count(text, "\n"+key); n != 1 {
			t.Errorf("updex-suite-switch.service has %d %s lines, want 1:\n%s", n, key, text)
		}
	}
}

// suiteSwitchRetryBound returns an error unless the start limit of a unit's
// text bounds its retries also when every run hangs until TimeoutStartSec=
// (ADR-0022). systemd counts starts in a fixed window that begins at the first
// start. StartLimitBurst hung runs, each followed by RestartSec, end at
// StartLimitBurst × (TimeoutStartSec + RestartSec); the next start must still
// fall inside the window, where systemd refuses it, so the window must be
// longer than that. With a shorter window a new window begins and the retries
// never end.
func suiteSwitchRetryBound(text string) error {
	values := map[string]string{}
	for _, lines := range unitSections(text) {
		for _, line := range lines {
			if key, value, ok := strings.Cut(line, "="); ok {
				values[key] = value
			}
		}
	}
	spans := map[string]time.Duration{}
	for _, key := range []string{"StartLimitIntervalSec", "TimeoutStartSec", "RestartSec"} {
		span, err := parseSystemdTimeSpan(values[key])
		if err != nil {
			return fmt.Errorf("%s=%q: %w", key, values[key], err)
		}
		spans[key] = span
	}
	burst, err := strconv.Atoi(values["StartLimitBurst"])
	if err != nil || burst < 1 {
		return fmt.Errorf("StartLimitBurst=%q is not a positive number", values["StartLimitBurst"])
	}
	hung := time.Duration(burst) * (spans["TimeoutStartSec"] + spans["RestartSec"])
	if spans["StartLimitIntervalSec"] <= hung {
		return fmt.Errorf("StartLimitIntervalSec=%s is not longer than StartLimitBurst × (TimeoutStartSec + RestartSec) = %v, so runs that hang until the timeout restart for ever",
			values["StartLimitIntervalSec"], hung)
	}
	return nil
}

// parseSystemdTimeSpan parses the systemd time spans the updex units use: 1
// or more space-separated parts of a whole number and a unit (h, min, m, s),
// such as "12h", "5min" or "2h 30min".
func parseSystemdTimeSpan(value string) (time.Duration, error) {
	units := map[string]time.Duration{"h": time.Hour, "min": time.Minute, "m": time.Minute, "s": time.Second}
	parts := strings.Fields(value)
	if len(parts) == 0 {
		return 0, errors.New("no time span")
	}
	var total time.Duration
	for _, part := range parts {
		digits := strings.TrimRight(part, "abcdefghijklmnopqrstuvwxyz")
		unit, ok := units[part[len(digits):]]
		number, err := strconv.Atoi(digits)
		if !ok || err != nil || number < 0 {
			return 0, fmt.Errorf("%q is not a whole number with the unit h, min, m or s", part)
		}
		total += time.Duration(number) * unit
	}
	return total, nil
}

// assertBootDoesNotWaitForSuiteSwitch pins that no boot target and no other
// unit waits for updex-suite-switch.service or needs it to succeed: it keeps
// DefaultDependencies=no (so multi-user.target gets no implicit After= on it),
// orders itself before no boot target, has only a WantedBy= install line, and
// the timer units do not name it. Its retries (ADR-0022) then delay nothing.
func assertBootDoesNotWaitForSuiteSwitch(t *testing.T, units map[string]string) {
	t.Helper()
	suite := units["updex-suite-switch.service"]
	sections := unitSections(suite)
	if !slices.Contains(sections["Unit"], "DefaultDependencies=no") {
		t.Errorf("updex-suite-switch.service lost DefaultDependencies=no, so multi-user.target waits for it:\n%s", suite)
	}
	for _, line := range sections["Unit"] {
		if value, ok := strings.CutPrefix(line, "Before="); ok {
			for target := range strings.FieldsSeq(value) {
				if target != "updex-update.service" && target != "shutdown.target" {
					t.Errorf("updex-suite-switch.service is ordered before %s, which then waits for it", target)
				}
			}
		}
		for _, key := range []string{"Requires=", "Requisite=", "BindsTo=", "PartOf=", "Upholds=", "OnSuccess=", "OnFailure="} {
			if strings.HasPrefix(line, key) {
				t.Errorf("updex-suite-switch.service sets %q", line)
			}
		}
	}
	if install := sections["Install"]; !slices.Equal(install, []string{"WantedBy=multi-user.target"}) {
		t.Errorf("updex-suite-switch.service [Install] = %q, want only WantedBy=multi-user.target (no RequiredBy=)", install)
	}
	for _, name := range []string{"updex-update.service", "updex-update.timer"} {
		if strings.Contains(units[name], "updex-suite-switch") {
			t.Errorf("%s names updex-suite-switch.service; nothing may depend on it:\n%s", name, units[name])
		}
	}
}

type nfpmContent struct {
	Src      string `yaml:"src"`
	Dst      string `yaml:"dst"`
	Type     string `yaml:"type"`
	FileInfo struct {
		Mode string `yaml:"mode"`
	} `yaml:"file_info"`
}

// goreleaserConfig is the part of .goreleaser.yaml the packaging contracts read.
type goreleaserConfig struct {
	Before struct {
		Hooks []string `yaml:"hooks"`
	} `yaml:"before"`
	Nfpms []struct {
		Contents  []nfpmContent `yaml:"contents"`
		Overrides map[string]struct {
			Contents []nfpmContent `yaml:"contents"`
		} `yaml:"overrides"`
	} `yaml:"nfpms"`
}

// TestGoReleaserShipsUnitsDisabled pins that .goreleaser.yaml generates the
// units (after the man pages, with the other before-hooks) and installs both
// under /usr/lib/systemd/system with mode 0644, and that the only maintainer
// scripts of the package are the deb's postinstall and preremove, so nothing
// enables one of these units: the snosi preset or `updex daemon enable` does that (ADR-0016
// "Units"). The Varlink socket is on by default
// (TestPackageStartsOnlyTheVarlinkSocket), and the postinstall starts it
// (TestDebPostinstStartsTheVarlinkSocket).
func TestGoReleaserShipsUnitsDisabled(t *testing.T) {
	data, err := os.ReadFile("../.goreleaser.yaml")
	if err != nil {
		t.Fatalf("read .goreleaser.yaml: %v", err)
	}
	var config goreleaserConfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		t.Fatalf("parse .goreleaser.yaml: %v", err)
	}

	manpages := slices.Index(config.Before.Hooks, "./scripts/manpages.sh")
	units := slices.Index(config.Before.Hooks, "./scripts/units.sh")
	if units < 0 {
		t.Fatalf("before.hooks = %v, want it to run ./scripts/units.sh", config.Before.Hooks)
	}
	if manpages < 0 || units < manpages {
		t.Errorf("before.hooks = %v, want ./scripts/units.sh after ./scripts/manpages.sh", config.Before.Hooks)
	}

	if len(config.Nfpms) != 1 {
		t.Fatalf("nfpms has %d entries, want 1", len(config.Nfpms))
	}
	for name, dst := range packagedUnitDestinations {
		var found bool
		for _, content := range config.Nfpms[0].Contents {
			if content.Dst != dst {
				continue
			}
			found = true
			if want := "./units/" + name; content.Src != want {
				t.Errorf("nfpms content for %s has src %q, want %q", dst, content.Src, want)
			}
			if content.FileInfo.Mode != "0644" {
				t.Errorf("nfpms content for %s has mode %q, want 0644", dst, content.FileInfo.Mode)
			}
		}
		if !found {
			t.Errorf("nfpms.contents has no entry with dst %s", dst)
		}
	}

	// The deb's postinstall and preremove are the only maintainer scripts: any
	// other one could enable the timer unseen by their tests.
	var generic struct {
		Nfpms []map[string]any `yaml:"nfpms"`
	}
	if err := yaml.Unmarshal(data, &generic); err != nil {
		t.Fatalf("parse .goreleaser.yaml: %v", err)
	}
	if value, has := generic.Nfpms[0]["scripts"]; has {
		t.Errorf("nfpms has a scripts section %v: only the deb override may have any", value)
	}
	overrides, _ := generic.Nfpms[0]["overrides"].(map[string]any)
	for format, value := range overrides {
		nested, _ := value.(map[string]any)
		scripts, has := nested["scripts"]
		if !has {
			continue
		}
		want := map[string]any{"postinstall": debPostinstPath, "preremove": debPrermPath}
		if format != "deb" || !reflect.DeepEqual(scripts, want) {
			t.Errorf("nfpms.overrides.%s.scripts = %v, want only the deb's postinstall %s and preremove %s", format, scripts, debPostinstPath, debPrermPath)
		}
	}

	gitignore, err := os.ReadFile("../.gitignore")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Split(string(gitignore), "\n"), "units/") {
		t.Error(".gitignore must ignore the generated units/ directory, like completions/ and manpages/")
	}
}

// TestUnitsWorkflowChecks pins the shared units targets in CI and the
// snapshot workflow's amd64 .deb check after GoReleaser ran.
func TestUnitsWorkflowChecks(t *testing.T) {
	tests := readGoReleaserWorkflow(t, "../.github/workflows/ci.yml")
	job, ok := tests.Jobs["units"]
	if !ok {
		t.Fatal("Tests workflow is missing the units job")
	}
	selfTest, verify := -1, -1
	for i, step := range job.Steps {
		if step.Run == "make test-units-check" {
			selfTest = i
		}
		if step.Run == "make units-check" {
			verify = i
		}
	}
	if selfTest < 0 || verify < 0 || selfTest >= verify {
		t.Errorf("units job steps: self-test=%d verify=%d, want self-test before shared verification", selfTest, verify)
	}

	snapshot := readGoReleaserWorkflow(t, "../.github/workflows/snapshot.yml")
	steps := snapshot.Jobs["snapshot"].Steps
	release, check := -1, -1
	for i, step := range steps {
		if strings.HasPrefix(step.Uses, "goreleaser/goreleaser-action@") {
			release = i
		}
		if strings.Contains(step.Run, "scripts/check-deb-units.sh") && strings.Contains(step.Run, "dist/*_amd64.deb") {
			check = i
		}
	}
	if release < 0 || check < 0 || check < release {
		t.Errorf("snapshot steps: goreleaser=%d deb check=%d, want the .deb check after GoReleaser", release, check)
	}
}

// TestCheckDebUnitsScript runs scripts/check-deb-units.sh against a fake
// dpkg-deb, so the check is tested without a real package.
func TestCheckDebUnitsScript(t *testing.T) {
	const (
		timer   = "-rw-r--r-- root/root       156 2026-10-23 10:56 ./usr/lib/systemd/system/updex-update.timer\n"
		service = "-rw-r--r-- root/root       637 2026-10-23 10:56 ./usr/lib/systemd/system/updex-update.service\n"
		link    = "lrwxrwxrwx root/root         0 2026-10-23 10:56 ./usr/lib/systemd/system/sockets.target.wants/updex-varlink.socket -> ../updex-varlink.socket\n"
		all     = "drwxr-xr-x root/root         0 2026-10-23 10:56 ./usr/lib/systemd/system/\n" + timer + service + link +
			"-rw-r--r-- root/root       700 2026-10-23 10:56 ./usr/lib/systemd/system/updex-suite-switch.service\n" +
			"-rw-r--r-- root/root       686 2026-10-23 10:56 ./usr/lib/systemd/system/updex-varlink.socket\n" +
			"-rw-r--r-- root/root       674 2026-10-23 10:56 ./usr/lib/systemd/system/updex-varlink@.service\n" +
			"-rw-r--r-- root/root       707 2026-10-23 10:56 ./usr/share/polkit-1/actions/org.frostyard.Updex.policy\n"
	)
	// without drops the line of the file at path.
	without := func(path string) string {
		var kept strings.Builder
		for line := range strings.Lines(all) {
			if !strings.HasSuffix(line, " ."+path+"\n") {
				kept.WriteString(line)
			}
		}
		return kept.String()
	}

	tests := []struct {
		name    string
		listing string
		wantErr string // empty: the script must succeed
	}{
		{name: "all files", listing: all},
		{name: "missing service", listing: strings.Replace(all, service, "", 1), wantErr: "updex-update.service"},
		{name: "missing timer", listing: strings.Replace(all, timer, "", 1), wantErr: "updex-update.timer"},
		{name: "missing suite-switch unit", listing: without("/usr/lib/systemd/system/updex-suite-switch.service"), wantErr: "updex-suite-switch.service"},
		{name: "missing Varlink socket", listing: without("/usr/lib/systemd/system/updex-varlink.socket"), wantErr: "/usr/lib/systemd/system/updex-varlink.socket as"},
		{name: "missing Varlink service", listing: without("/usr/lib/systemd/system/updex-varlink@.service"), wantErr: "updex-varlink@.service"},
		{name: "missing polkit policy", listing: without("/usr/share/polkit-1/actions/org.frostyard.Updex.policy"), wantErr: "org.frostyard.Updex.policy"},
		{name: "missing link", listing: strings.Replace(all, link, "", 1), wantErr: "sockets.target.wants/updex-varlink.socket"},
		{name: "link to another file", listing: strings.Replace(all, "-> ../updex-varlink.socket", "-> /dev/null", 1), wantErr: "sockets.target.wants/updex-varlink.socket"},
		{name: "wrong directory", listing: strings.ReplaceAll(all, "/usr/lib/systemd/system/", "/etc/systemd/system/"), wantErr: "updex-update.timer"},
		{name: "wrong mode", listing: strings.Replace(all, timer, strings.Replace(timer, "-rw-r--r--", "-rwxr-xr-x", 1), 1), wantErr: "updex-update.timer"},
		{name: "a directory is not a file", listing: strings.Replace(all, timer, strings.Replace(timer, "-rw-r--r--", "drwxr-xr-x", 1), 1), wantErr: "updex-update.timer"},
		{name: "similar name", listing: strings.ReplaceAll(all, "updex-update", "updex-update-x"), wantErr: "updex-update.timer"},
	}
	script, err := filepath.Abs("../scripts/check-deb-units.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			bin := t.TempDir()
			listing := filepath.Join(bin, "listing")
			if err := os.WriteFile(listing, []byte(test.listing), 0o644); err != nil {
				t.Fatal(err)
			}
			fake := "#!/bin/sh\n[ \"$1\" = -c ] || exit 64\ncat \"" + listing + "\"\n"
			if err := os.WriteFile(filepath.Join(bin, "dpkg-deb"), []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
			pkg := filepath.Join(bin, "updex.deb")
			if err := os.WriteFile(pkg, nil, 0o644); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command("sh", script, pkg)
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			output, err := cmd.CombinedOutput()
			if test.wantErr == "" {
				if err != nil {
					t.Fatalf("script failed: %v\n%s", err, output)
				}
				return
			}
			if err == nil {
				t.Fatalf("script succeeded, want a failure naming %s\n%s", test.wantErr, output)
			}
			if !strings.Contains(string(output), test.wantErr) {
				t.Errorf("script output does not name %s:\n%s", test.wantErr, output)
			}
		})
	}

	t.Run("no package argument", func(t *testing.T) {
		if err := exec.Command("sh", script).Run(); err == nil {
			t.Error("script succeeded without a package argument")
		}
	})
}
