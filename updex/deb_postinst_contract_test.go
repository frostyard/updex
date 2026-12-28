package updex

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	debPostinstPath = "./packaging/deb/postinst"
	debPrermPath    = "./packaging/deb/prerm"
)

// fakeSystemctl keeps the state of one socket in $STATE and logs every call
// that would change something.
const fakeSystemctl = `#!/bin/sh
verb=
for arg; do
	case "$arg" in
	-*) ;;
	*) verb=$arg; break ;;
	esac
done
case "$verb" in
is-active) [ -e "$STATE/active" ] ;;
is-enabled)
	for off in masked disabled; do
		if [ -e "$STATE/$off" ]; then cat "$STATE/$off"; exit 1; fi
	done
	echo static ;;
daemon-reload) echo "systemctl $*" >>"$STATE/log" ;;
start | restart | reload-or-restart)
	echo "systemctl $*" >>"$STATE/log"
	if [ -e "$STATE/broken" ] || [ -e "$STATE/masked" ]; then
		echo "Failed to start the unit." >&2
		exit 1
	fi
	touch "$STATE/active" ;;
stop)
	echo "systemctl $*" >>"$STATE/log"
	rm -f "$STATE/active" ;;
*) echo "systemctl $*" >>"$STATE/log" ;;
esac
`

// fakeDebSystemdInvoke passes "stop" to systemctl, as init-system-helpers'
// script does when policy-rc.d allows it.
const fakeDebSystemdInvoke = `#!/bin/sh
echo "deb-systemd-invoke $*" >>"$STATE/log"
exec systemctl "$@"
`

// fakePolicyRCD answers with the exit status in $STATE/policy.
const fakePolicyRCD = `#!/bin/sh
echo "policy-rc.d $*" >>"$STATE/log"
read -r status <"$STATE/policy"
exit "$status"
`

// TestDebPostinstStartsTheVarlinkSocket runs the postinstall script that the
// deb ships, with fake systemctl and policy-rc.d. Installing or
// upgrading on a running system leaves updex-varlink.socket started; without a
// running systemd nothing is asked of it; and no case fails the installation.
func TestDebPostinstStartsTheVarlinkSocket(t *testing.T) {
	script := readDebScript(t, "postinstall", debPostinstPath)

	const reloaded = "systemctl --system daemon-reload\n"
	const started = reloaded + "systemctl --system start updex-varlink.socket\n"
	const asked = reloaded + "policy-rc.d updex-varlink.socket start\n"

	tests := []struct {
		name       string
		args       []string
		noSystemd  bool
		dpkgRoot   string
		state      map[string]string
		wantActive bool
		wantLog    string
	}{
		{name: "new installation", args: []string{"configure", ""}, wantActive: true, wantLog: started},
		{name: "upgrade with the socket off", args: []string{"configure", "2.4.2"}, wantActive: true, wantLog: started},
		{name: "aborted removal", args: []string{"abort-remove"}, wantActive: true, wantLog: started},
		{name: "socket already on is left alone", args: []string{"configure", "2.5.0"}, state: map[string]string{"active": ""}, wantActive: true, wantLog: reloaded},
		{name: "masked socket", args: []string{"configure", "2.5.0"}, state: map[string]string{"masked": "masked\n"}, wantLog: reloaded},
		{name: "socket masked until reboot", args: []string{"configure", "2.5.0"}, state: map[string]string{"masked": "masked-runtime\n"}, wantLog: reloaded},
		{name: "disabled socket", args: []string{"configure", "2.5.0"}, state: map[string]string{"disabled": "disabled\n"}, wantLog: reloaded},
		{name: "policy-rc.d forbids", args: []string{"configure", ""}, state: map[string]string{"policy": "101\n"}, wantLog: asked},
		{name: "policy-rc.d allows", args: []string{"configure", ""}, state: map[string]string{"policy": "104\n"}, wantActive: true, wantLog: asked + "systemctl --system start updex-varlink.socket\n"},
		{name: "start fails", args: []string{"configure", "2.5.0"}, state: map[string]string{"broken": ""}, wantLog: started},
		{name: "no running systemd", args: []string{"configure", ""}, noSystemd: true},
		{name: "installation into another root", args: []string{"configure", ""}, dpkgRoot: "/mnt/image"},
		{name: "trigger", args: []string{"triggered", "some-trigger"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			active, log := runDebScript(t, script, tt.args, tt.noSystemd, tt.dpkgRoot, tt.state)
			if active != tt.wantActive {
				t.Errorf("socket active = %v, want %v", active, tt.wantActive)
			}
			if log != tt.wantLog {
				t.Errorf("calls:\n%swant:\n%s", log, tt.wantLog)
			}
		})
	}
}

// TestDebPrermStopsTheVarlinkSocket runs the preremove script that the deb
// ships: removing the package leaves no listener, and an upgrade keeps it.
func TestDebPrermStopsTheVarlinkSocket(t *testing.T) {
	script := readDebScript(t, "preremove", debPrermPath)

	tests := []struct {
		name       string
		args       []string
		noSystemd  bool
		dpkgRoot   string
		wantActive bool
		wantLog    string
	}{
		{name: "removal", args: []string{"remove"}, wantLog: "deb-systemd-invoke stop updex-varlink.socket\nsystemctl stop updex-varlink.socket\n"},
		{name: "upgrade", args: []string{"upgrade", "2.6.0"}, wantActive: true},
		{name: "no running systemd", args: []string{"remove"}, noSystemd: true, wantActive: true},
		{name: "removal from another root", args: []string{"remove"}, dpkgRoot: "/mnt/image", wantActive: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			active, log := runDebScript(t, script, tt.args, tt.noSystemd, tt.dpkgRoot, map[string]string{"active": ""})
			if active != tt.wantActive {
				t.Errorf("socket active = %v, want %v", active, tt.wantActive)
			}
			if log != tt.wantLog {
				t.Errorf("calls:\n%swant:\n%s", log, tt.wantLog)
			}
		})
	}
}

// runDebScript runs a maintainer script with the fakes and returns whether the
// socket is active afterwards and what was called.
func runDebScript(t *testing.T, script string, args []string, noSystemd bool, dpkgRoot string, initial map[string]string) (bool, string) {
	t.Helper()
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	bin := filepath.Join(dir, "bin")
	runSystemd := filepath.Join(dir, "run-systemd-system")
	dirs := []string{state, bin}
	if !noSystemd {
		dirs = append(dirs, runSystemd)
	}
	for _, d := range dirs {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The host's /run/systemd/system and policy-rc.d must not decide the test.
	policy := filepath.Join(dir, "policy-rc.d")
	script = strings.ReplaceAll(script, "/run/systemd/system", runSystemd)
	script = strings.ReplaceAll(script, "/usr/sbin/policy-rc.d", policy)
	files := map[string]string{
		filepath.Join(bin, "systemctl"):          fakeSystemctl,
		filepath.Join(bin, "deb-systemd-invoke"): fakeDebSystemdInvoke,
		filepath.Join(dir, "script"):             script,
	}
	for name, content := range initial {
		files[filepath.Join(state, name)] = content
		if name == "policy" {
			files[policy] = fakePolicyRCD
		}
	}
	for name, content := range files {
		if err := os.WriteFile(name, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cmd := exec.CommandContext(t.Context(), "/bin/sh", append([]string{filepath.Join(dir, "script")}, args...)...)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "STATE=" + state, "DPKG_ROOT=" + dpkgRoot}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("maintainer script %q failed, so dpkg would fail: %v\n%s", args, err, out)
	}

	_, err := os.Stat(filepath.Join(state, "active"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	active := err == nil
	log, err := os.ReadFile(filepath.Join(state, "log"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return active, string(log)
}

// readDebScript returns the script that .goreleaser.yaml puts into the deb
// under the given key, after checking that it is the file at want.
func readDebScript(t *testing.T, key, want string) string {
	t.Helper()
	data, err := os.ReadFile("../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Nfpms []struct {
			Overrides map[string]struct {
				Scripts map[string]string `yaml:"scripts"`
			} `yaml:"overrides"`
		} `yaml:"nfpms"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Nfpms) != 1 {
		t.Fatalf("nfpms has %d entries, want 1", len(config.Nfpms))
	}
	path := config.Nfpms[0].Overrides["deb"].Scripts[key]
	if path != want {
		t.Fatalf("the deb's %s is %q, want %s", key, path, want)
	}
	script, err := os.ReadFile(filepath.Join("..", path))
	if err != nil {
		t.Fatal(err)
	}
	return string(script)
}
