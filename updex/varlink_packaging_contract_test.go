package updex

import (
	"encoding/xml"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/frostyard/updex/v2/systemd"
	"go.yaml.in/yaml/v3"
)

// unitSection returns the lines of one section of a packaged unit, without
// comments.
func unitSection(t *testing.T, name, section string) []string {
	t.Helper()
	data, err := os.ReadFile("../packaging/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	in := false
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "["):
			in = line == "["+section+"]"
		case in:
			lines = append(lines, line)
		}
	}
	return lines
}

// TestVarlinkServiceSharesTheHostMountNamespace: the service merges extensions
// for the whole system, so it may only have the hardening options that keep it
// in the host's mount namespace. RuntimeMaxSec= ends a service that hangs; it
// has no effect with Type=oneshot, so there is no Type= here. KillMode=mixed
// keeps a stop from ending a command of the update before the service knows.
func TestVarlinkServiceSharesTheHostMountNamespace(t *testing.T) {
	want := append([]string{"ExecStart=-/usr/bin/updex varlink-server", "KillMode=mixed", "RuntimeMaxSec=30min"}, systemd.RefreshSandboxDirectives...)
	if got := unitSection(t, "updex-varlink@.service", "Service"); !slices.Equal(got, want) {
		t.Errorf("[Service] = %q, want exactly %q", got, want)
	}
}

// A failed connection instance must not stay loaded until reset-failed.
func TestVarlinkServiceCollectsFailedInstances(t *testing.T) {
	collectMode := slices.DeleteFunc(unitSection(t, "updex-varlink@.service", "Unit"), func(line string) bool {
		return !strings.HasPrefix(line, "CollectMode=")
	})
	if want := []string{"CollectMode=inactive-or-failed"}; !slices.Equal(collectMode, want) {
		t.Errorf("[Unit] collection mode = %q, want exactly %q", collectMode, want)
	}
}

func TestVarlinkSocket(t *testing.T) {
	want := []string{
		"ListenStream=/run/frostyard/org.frostyard.Updex",
		"Symlinks=/run/varlink/registry/org.frostyard.Updex",
		"FileDescriptorName=varlink",
		"SocketMode=0666",
		"Accept=yes",
		"AcceptFileDescriptors=no",
		"MaxConnectionsPerSource=16",
		"XAttrEntryPoint=user.varlink=entrypoint",
		"XAttrListen=user.varlink=listen",
		"XAttrAccept=user.varlink=server",
	}
	if got := unitSection(t, "updex-varlink.socket", "Socket"); !slices.Equal(got, want) {
		t.Errorf("[Socket] = %q, want exactly %q", got, want)
	}
	// The two "|" conditions keep the socket off before systemd 262. A systemd
	// that does not know ConditionVersion= is left with the one that is never
	// true. scripts/units-check.sh evaluates them.
	conditions := slices.DeleteFunc(unitSection(t, "updex-varlink.socket", "Unit"), func(line string) bool {
		return !strings.HasPrefix(line, "Condition")
	})
	if want := []string{"ConditionCapability=CAP_SYS_ADMIN", "ConditionVersion=|systemd >= 262", "ConditionPathExists=|!/"}; !slices.Equal(conditions, want) {
		t.Errorf("conditions = %q, want exactly %q", conditions, want)
	}
	// With an [Install] section, "systemctl preset-all" would manage the
	// socket, and an image would have to list it in a preset.
	if install := unitSection(t, "updex-varlink.socket", "Install"); len(install) > 0 {
		t.Errorf("[Install] = %q, want none", install)
	}
}

// TestPolicyAlwaysAsksForAnAdministrator pins the two actions and their
// defaults: one for updates and one for enabling and disabling, so that an
// administrator can allow the first alone.
func TestPolicyAlwaysAsksForAnAdministrator(t *testing.T) {
	data, err := os.ReadFile("../packaging/org.frostyard.Updex.policy")
	if err != nil {
		t.Fatal(err)
	}
	type action struct {
		ID       string `xml:"id,attr"`
		Message  string `xml:"message"`
		Any      string `xml:"defaults>allow_any"`
		Inactive string `xml:"defaults>allow_inactive"`
		Active   string `xml:"defaults>allow_active"`
	}
	var policy struct {
		Actions []action `xml:"action"`
	}
	if err := xml.Unmarshal(data, &policy); err != nil {
		t.Fatal(err)
	}
	want := []action{{
		ID:       "org.frostyard.Updex.update-features",
		Message:  "Authentication is required to update enabled system features",
		Any:      "auth_admin",
		Inactive: "auth_admin",
		Active:   "auth_admin_keep",
	}, {
		ID:       "org.frostyard.Updex.change-features",
		Message:  "Authentication is required to enable or disable a system feature",
		Any:      "auth_admin",
		Inactive: "auth_admin",
		Active:   "auth_admin_keep",
	}}
	if !slices.Equal(policy.Actions, want) {
		t.Errorf("actions = %+v, want %+v", policy.Actions, want)
	}
}

func TestPackageStartsOnlyTheVarlinkSocket(t *testing.T) {
	data, err := os.ReadFile("../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Nfpms []struct {
			Contents  []nfpmContent `yaml:"contents"`
			Depends   []string      `yaml:"dependencies"`
			Overrides map[string]struct {
				Depends []string `yaml:"dependencies"`
			} `yaml:"overrides"`
		} `yaml:"nfpms"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Nfpms) != 1 {
		t.Fatalf("nfpms has %d entries, want 1", len(config.Nfpms))
	}
	pkg := config.Nfpms[0]

	files := map[string]string{
		"/usr/lib/systemd/system/updex-varlink.socket":           "./packaging/updex-varlink.socket",
		"/usr/lib/systemd/system/updex-varlink@.service":         "./packaging/updex-varlink@.service",
		"/usr/share/polkit-1/actions/org.frostyard.Updex.policy": "./packaging/org.frostyard.Updex.policy",
	}
	const link = "/usr/lib/systemd/system/sockets.target.wants/updex-varlink.socket"
	linked := false
	for _, content := range pkg.Contents {
		if src, ok := files[content.Dst]; ok {
			if content.Src != src || content.FileInfo.Mode != "0644" {
				t.Errorf("%s comes from %q with mode %q, want %q with 0644", content.Dst, content.Src, content.FileInfo.Mode, src)
			}
			delete(files, content.Dst)
		}
		if strings.Contains(content.Dst, ".wants/") || strings.Contains(content.Dst, ".requires/") {
			if content.Dst != link || content.Type != "symlink" || content.Src != "../updex-varlink.socket" {
				t.Errorf("the package turns on %s (%s %s), want only %s", content.Dst, content.Type, content.Src, link)
			}
			linked = true
		}
		// A polkit rule could let somebody update without a password.
		if strings.Contains(content.Dst, "polkit-1/rules.d") {
			t.Errorf("the package ships the polkit rule %s", content.Dst)
		}
	}
	for dst := range files {
		t.Errorf("nfpms.contents has no %s", dst)
	}
	if !linked {
		t.Errorf("nfpms.contents has no %s", link)
	}

	depends := map[string][]string{"deb": pkg.Overrides["deb"].Depends, "rpm": pkg.Overrides["rpm"].Depends, "apk": pkg.Overrides["apk"].Depends, "": pkg.Depends}
	for format, want := range map[string]string{"deb": "polkitd", "rpm": "polkit", "apk": "polkit", "": "polkitd"} {
		if !slices.Contains(depends[format], want) {
			t.Errorf("dependencies of %q = %q, want %s in it", format, depends[format], want)
		}
		// The package must install where systemd is older than 262: only the
		// socket needs that version, and it has its own condition.
		if slices.ContainsFunc(depends[format], func(name string) bool { return strings.HasPrefix(name, "systemd") }) {
			t.Errorf("dependencies of %q = %q, want no systemd in it", format, depends[format])
		}
	}
}
