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

const debPostinstPath = "./packaging/deb/postinst"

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
	if [ -e "$STATE/masked" ]; then cat "$STATE/masked"; exit 1; fi
	echo static ;;
daemon-reload) echo "systemctl $*" >>"$STATE/log" ;;
start | restart | reload-or-restart)
	echo "systemctl $*" >>"$STATE/log"
	if [ -e "$STATE/broken" ] || [ -e "$STATE/masked" ]; then
		echo "Failed to start the unit." >&2
		exit 1
	fi
	touch "$STATE/active" ;;
*) echo "systemctl $*" >>"$STATE/log" ;;
esac
`

// fakeDebSystemdInvoke does what init-system-helpers' script does with a
// static unit: policy-rc.d can forbid every action, "start" and "restart" of
// an inactive unit are refused, and every other action goes to systemctl.
const fakeDebSystemdInvoke = `#!/bin/sh
echo "deb-systemd-invoke $*" >>"$STATE/log"
[ -e "$STATE/policy-forbids" ] && exit 0
case "$1" in
start) echo "$2 is a disabled or a static unit, not starting it." >&2; exit 0 ;;
restart) [ -e "$STATE/active" ] || exit 0 ;;
esac
exec systemctl "$@"
`

// TestDebPostinstStartsTheVarlinkSocket runs the postinstall script that the
// deb ships, with fake systemctl and deb-systemd-invoke. Installing or
// upgrading on a running system leaves updex-varlink.socket started; without a
// running systemd nothing is asked of it; and no case fails the installation.
func TestDebPostinstStartsTheVarlinkSocket(t *testing.T) {
	script := readDebPostinst(t)

	const started = "systemctl --system daemon-reload\n" +
		"deb-systemd-invoke reload-or-restart updex-varlink.socket\n" +
		"systemctl reload-or-restart updex-varlink.socket\n"
	const reloaded = "systemctl --system daemon-reload\n"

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
		{name: "policy-rc.d forbids", args: []string{"configure", ""}, state: map[string]string{"policy-forbids": ""}, wantLog: reloaded + "deb-systemd-invoke reload-or-restart updex-varlink.socket\n"},
		{name: "start fails", args: []string{"configure", "2.5.0"}, state: map[string]string{"broken": ""}, wantLog: started},
		{name: "no running systemd", args: []string{"configure", ""}, noSystemd: true},
		{name: "installation into another root", args: []string{"configure", ""}, dpkgRoot: "/mnt/image"},
		{name: "trigger", args: []string{"triggered", "some-trigger"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			state := filepath.Join(dir, "state")
			bin := filepath.Join(dir, "bin")
			runSystemd := filepath.Join(dir, "run-systemd-system")
			dirs := []string{state, bin}
			if !tt.noSystemd {
				dirs = append(dirs, runSystemd)
			}
			for _, d := range dirs {
				if err := os.Mkdir(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			files := map[string]string{
				filepath.Join(bin, "systemctl"):          fakeSystemctl,
				filepath.Join(bin, "deb-systemd-invoke"): fakeDebSystemdInvoke,
				// The host's /run/systemd/system must not decide the test.
				filepath.Join(dir, "postinst"): strings.Replace(script, "/run/systemd/system", runSystemd, 1),
			}
			for name, content := range tt.state {
				files[filepath.Join(state, name)] = content
			}
			for name, content := range files {
				if err := os.WriteFile(name, []byte(content), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			cmd := exec.CommandContext(t.Context(), "/bin/sh", append([]string{filepath.Join(dir, "postinst")}, tt.args...)...)
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "STATE=" + state, "DPKG_ROOT=" + tt.dpkgRoot}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("postinst %q failed, so dpkg would fail the installation: %v\n%s", tt.args, err, out)
			}

			_, err := os.Stat(filepath.Join(state, "active"))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			if active := err == nil; active != tt.wantActive {
				t.Errorf("socket active = %v, want %v", active, tt.wantActive)
			}
			log, err := os.ReadFile(filepath.Join(state, "log"))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			if string(log) != tt.wantLog {
				t.Errorf("calls:\n%swant:\n%s", log, tt.wantLog)
			}
		})
	}
}

// readDebPostinst returns the script that .goreleaser.yaml puts into the deb
// as its postinst.
func readDebPostinst(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Nfpms []struct {
			Overrides map[string]struct {
				Scripts struct {
					Postinstall string `yaml:"postinstall"`
				} `yaml:"scripts"`
			} `yaml:"overrides"`
		} `yaml:"nfpms"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Nfpms) != 1 {
		t.Fatalf("nfpms has %d entries, want 1", len(config.Nfpms))
	}
	path := config.Nfpms[0].Overrides["deb"].Scripts.Postinstall
	if path != debPostinstPath {
		t.Fatalf("the deb's postinstall is %q, want %s: nothing else starts the socket before a reboot", path, debPostinstPath)
	}
	script, err := os.ReadFile(filepath.Join("..", path))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(script), "/run/systemd/system"); n != 1 {
		t.Fatalf("%s names /run/systemd/system %d times, want 1", path, n)
	}
	return string(script)
}
