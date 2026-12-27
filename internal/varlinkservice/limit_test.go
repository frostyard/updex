package varlinkservice

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/frostyard/updex/v2/config"
	"github.com/frostyard/updex/v2/sysext"
	"github.com/frostyard/updex/v2/updex"
)

// testLimit is the time limit of the updates here. A local download takes a
// small part of it.
const testLimit = 2 * time.Second

// rebootAdvice is the SDK's advice for a component whose link has moved.
const rebootAdvice = "Reboot required to activate changes"

// slowRunner is the real runner with a link step that outlasts the limit.
type slowRunner struct {
	sysext.DefaultRunner
	delay time.Duration
}

func (r *slowRunner) LinkToSysextAt(t *config.Transfer, dir string) error {
	time.Sleep(r.delay)
	return r.DefaultRunner.LinkToSysextAt(t, dir)
}

// limitHost is a host whose features are updated by the real client.
type limitHost struct {
	t                          *testing.T
	definitions, images, links string
	merged                     string // the hierarchy with the merged state
	lock, osRelease            string
	bin                        string // stand-ins for the system's commands
	commands                   string // one line for each refresh command that ended
	runner                     *slowRunner
}

// newLimitHost puts stand-ins for the systemd commands first in PATH. They run
// the given shell code, do the merge or the unmerge, and note their end.
func newLimitHost(t *testing.T, refresh, sysusers string) *limitHost {
	t.Helper()
	root := t.TempDir()
	h := &limitHost{
		t: t, definitions: filepath.Join(root, "sysupdate.d"), images: t.TempDir(), links: t.TempDir(),
		merged: t.TempDir(), lock: filepath.Join(root, "lock"), osRelease: filepath.Join(root, "os-release"), bin: t.TempDir(),
		commands: filepath.Join(root, "commands"), runner: &slowRunner{},
	}
	if err := os.Mkdir(h.definitions, 0o755); err != nil {
		t.Fatal(err)
	}
	h.write(h.osRelease, "ID=snow\nIMAGE_VERSION=20261001000000\n")
	for name, code := range map[string]string{
		"systemd-sysext":   `[ "$1" = --version ] && { echo "systemd 262 (262)"; exit; }` + "\n" + refresh + "\n" + h.mergeCode(),
		"systemd-sysusers": sysusers,
		"systemd-tmpfiles": "",
		"bootc":            `echo '{"status":{"staged":null,"booted":{"image":{"version":"20261001000000"}}}}'`,
	} {
		h.script(name, code)
	}
	t.Setenv("PATH", h.bin+":"+os.Getenv("PATH"))
	return h
}

// script puts a stand-in for a command in PATH. It notes its end.
func (h *limitHost) script(name, code string) {
	h.t.Helper()
	script := "#!/bin/sh\n" + code + "\necho \"" + name + " $1\" >> '" + h.commands + "'\n"
	if err := os.WriteFile(filepath.Join(h.bin, name), []byte(script), 0o755); err != nil {
		h.t.Fatal(err)
	}
}

// mergeCode is the shell code of a refresh or an unmerge that succeeds.
func (h *limitHost) mergeCode() string {
	return strings.NewReplacer("STATE", filepath.Join(h.merged, sysext.MergedStateDirName), "LINKS", h.links).Replace(`
case "$1" in
unmerge) rm -rf STATE ;;
refresh)
	mkdir -p STATE
	sep=
	{
		printf '{"extensions":{'
		for link in LINKS/*.raw; do
			[ -e "$link" ] || continue
			printf '%s"%s":{"path":"%s"}' "$sep" "$(basename "$link" .raw)" "$(readlink -f "$link")"
			sep=,
		done
		printf '}}'
	} > STATE/origin
	;;
esac`)
}

// feature adds an enabled feature with one component. Its source calls send for
// a request of the image. The result counts all requests.
func (h *limitHost) feature(name string, image []byte, send http.HandlerFunc) *atomic.Int32 {
	h.t.Helper()
	requests := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if strings.HasSuffix(r.URL.Path, "/SHA256SUMS") {
			_, _ = fmt.Fprintf(w, "%x  %s_1.raw\n", sha256.Sum256(image), name)
			return
		}
		send(w, r)
	}))
	h.t.Cleanup(server.Close)
	for file, content := range map[string]string{
		name + ".feature":  "[Feature]\nEnabled=true\n",
		name + ".transfer": fmt.Sprintf("[Transfer]\nFeatures=%[1]s\nVerify=false\n[Source]\nType=url-file\nPath=%[2]s\nMatchPattern=%[1]s_@v.raw\n[Target]\nPath=%[3]s\nMatchPattern=%[1]s_@v.raw\n", name, server.URL, h.images),
	} {
		if err := os.WriteFile(filepath.Join(h.definitions, file), []byte(content), 0o644); err != nil {
			h.t.Fatal(err)
		}
	}
	return requests
}

// plainImage has no filesystem that updex can read, so updex does not check it.
var plainImage = []byte("image")

func sendImage(image []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(image) }
}

// hang sends a part of an image and then nothing more.
func hang(w http.ResponseWriter, r *http.Request) {
	_, _ = w.Write([]byte("im"))
	_ = http.NewResponseController(w).Flush()
	<-r.Context().Done()
}

// compressedImage returns an image that updex reads with dump.erofs.
func compressedImage(t *testing.T, name string) []byte {
	t.Helper()
	source, image := t.TempDir(), filepath.Join(t.TempDir(), "image")
	release := filepath.Join(source, "usr/lib/extension-release.d/extension-release."+name)
	if err := os.MkdirAll(filepath.Dir(release), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, []byte("ID=_any\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "usr/big"), make([]byte, 256<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "mkfs.erofs", "-zlz4hc", image, source).CombinedOutput(); err != nil {
		t.Fatalf("mkfs.erofs (install erofs-utils): %v: %s", err, out)
	}
	content, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func (h *limitHost) client() *updex.Client {
	h.t.Helper()
	return updex.NewClient(updex.ClientConfig{SysextRunner: h.runner, Paths: updex.RuntimePaths{
		DefinitionRoots:   []string{filepath.Dir(h.definitions)},
		OSReleasePaths:    []string{h.osRelease},
		SysextLinkDir:     h.links,
		SysextHierarchies: []string{h.merged},
		RunExtensionsDir:  h.t.TempDir(),
		RollbackDir:       h.t.TempDir(),
		LockPath:          h.lock,
		LastRunPath:       filepath.Join(h.t.TempDir(), "last-run.json"),
	}})
}

// update asks the service for an update and returns the reply.
func (h *limitHost) update() (errorName string, reply updateReply) {
	h.t.Helper()
	var ended error
	c := serve(h.t, h.t.Context(), &Service{authorize: allow, updateLimit: testLimit, Update: func(ctx context.Context) ([]updex.UpdateFeaturesResult, error) {
		defer func() { ended = ctx.Err() }()
		return h.client().UpdateFeatures(ctx, updex.UpdateFeaturesOptions{FailUncheckedRefresh: true})
	}})
	c.send(updateCall)
	errorName, parameters := c.receive()
	if ended == nil {
		h.t.Error("the update ended before its limit, so this test shows nothing")
	}
	if err := json.Unmarshal([]byte(parameters), &reply); err != nil {
		h.t.Fatal(err)
	}
	return errorName, reply
}

func (h *limitHost) linked(name string) bool {
	target, err := os.Readlink(filepath.Join(h.links, name+".raw"))
	return err == nil && filepath.Base(target) == name+"_1.raw"
}

// wantRefresh checks that every command of the refresh ran to its end.
func (h *limitHost) wantRefresh() {
	h.t.Helper()
	const want = "systemd-sysext refresh\nsystemd-sysusers \nsystemd-tmpfiles --create\nsystemd-sysext refresh\n"
	if got, err := os.ReadFile(h.commands); err != nil || string(got) != want {
		h.t.Errorf("finished commands = %q (%v), want %q", got, err, want)
	}
}

// TestTheLimitStopsDownloads: a component that is done before the limit stays
// updated and gets its refresh, the download at the limit stops, and the
// component after it does not start.
func TestTheLimitStopsDownloads(t *testing.T) {
	h := newLimitHost(t, "", "")
	h.feature("a", plainImage, sendImage(plainImage))
	h.feature("b", plainImage, hang)
	later := h.feature("c", plainImage, sendImage(plainImage))

	name, reply := h.update()
	if name != errUpdateFailed || reply.Message != textTimeLimit || len(reply.Features) != 3 {
		t.Fatalf("reply = %s %+v", name, reply)
	}
	for i, feature := range []string{"a", "b", "c"} {
		result, done := reply.Features[i].Results[0], feature == "a"
		if result.Component != feature || result.Linked != done || (result.Error == "") != done || h.linked(feature) != done {
			t.Errorf("%s = %+v, linked: %v", feature, result, h.linked(feature))
		}
	}
	if advice := reply.Features[0].Results[0].NextActionMessage; advice != "" {
		t.Errorf("a was refreshed, but its advice is %q", advice)
	}
	if got := later.Load(); got != 0 {
		t.Errorf("the component after the limit made %d requests", got)
	}
	h.wantRefresh()
}

// TestNoRefreshOfACompressedImageAfterTheLimit: the refresh would activate an
// image that updex must read with a command first, and no such command starts
// after the limit. The link stays, and the reply says that the refresh is left
// out and that a reboot is needed.
func TestNoRefreshOfACompressedImageAfterTheLimit(t *testing.T) {
	h := newLimitHost(t, "", "")
	image := compressedImage(t, "a")
	h.feature("a", image, sendImage(image))
	h.feature("b", plainImage, hang)

	name, reply := h.update()
	if name != errUpdateFailed || reply.Message != textTimeLimit || len(reply.Features) != 2 {
		t.Fatalf("reply = %s %+v", name, reply)
	}
	if a := reply.Features[0]; !a.Results[0].Linked || a.Results[0].Error != "" || a.Results[0].NextActionMessage != rebootAdvice || a.RefreshSkipped != textRefreshSkipped || !h.linked("a") {
		t.Errorf("a = %+v, linked: %v", a, h.linked("a"))
	}
	if got, err := os.ReadFile(h.commands); !os.IsNotExist(err) {
		t.Errorf("finished commands = %q (%v), want none", got, err)
	}
}

// TestNoComponentStartsAfterTheLimit: b needs no request, because its image is
// on disk and a has fetched the manifest that both use.
func TestNoComponentStartsAfterTheLimit(t *testing.T) {
	h := newLimitHost(t, "", "")
	h.runner.delay = testLimit + 100*time.Millisecond
	h.feature("a", plainImage, sendImage(plainImage))
	transfer, err := os.ReadFile(filepath.Join(h.definitions, "a.transfer"))
	if err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(h.definitions, "b.feature"):  "[Feature]\nEnabled=true\n",
		filepath.Join(h.definitions, "b.transfer"): strings.NewReplacer("Features=a", "Features=b", h.images+"\nMatchPattern=a_", h.images+"\nMatchPattern=b_").Replace(string(transfer)),
		filepath.Join(h.images, "b_1.raw"):         string(plainImage),
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	name, reply := h.update()
	if name != errUpdateFailed || reply.Message != textTimeLimit || len(reply.Features) != 2 || !h.linked("a") {
		t.Fatalf("reply = %s %+v, a linked: %v", name, reply, h.linked("a"))
	}
	if b := reply.Features[1].Results[0]; b.Error == "" || b.Linked || h.linked("b") {
		t.Errorf("b = %+v, linked: %v", b, h.linked("b"))
	}
	h.wantRefresh()
}

// TestTheReplySaysWhatIsOnDisk: the limit ends while updex reads the image that
// it has downloaded.
func TestTheReplySaysWhatIsOnDisk(t *testing.T) {
	h := newLimitHost(t, "", "")
	bin, _, _ := strings.Cut(os.Getenv("PATH"), ":")
	if err := os.WriteFile(filepath.Join(bin, "dump.erofs"), []byte("#!/bin/sh\nexec sleep 20\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	image := compressedImage(t, "a")
	h.feature("a", image, sendImage(image))

	name, reply := h.update()
	if name != errUpdateFailed || len(reply.Features) != 1 {
		t.Fatalf("reply = %s %+v", name, reply)
	}
	if _, err := os.Stat(filepath.Join(h.images, "a_1.raw")); err != nil {
		t.Fatal(err)
	}
	if a := reply.Features[0].Results[0]; a.Error == "" || !a.Downloaded || a.Version != "1" || a.Installed || a.Linked || h.linked("a") {
		t.Errorf("a = %+v, linked: %v", a, h.linked("a"))
	}
}

// TestAFailedRefreshShowsNextToAFailedComponent: the reply is not the one of an
// update whose refresh succeeded.
func TestAFailedRefreshShowsNextToAFailedComponent(t *testing.T) {
	h := newLimitHost(t, "exit 1", "")
	h.feature("a", plainImage, sendImage(plainImage))
	h.feature("b", plainImage, hang)

	name, reply := h.update()
	if name != errUpdateFailed || reply.Message != textRefreshFailed || len(reply.Features) != 2 {
		t.Fatalf("reply = %s %+v, want the message %q", name, reply, textRefreshFailed)
	}
	if a := reply.Features[0].Results[0]; !a.Linked || a.NextActionMessage != rebootAdvice {
		t.Errorf("a = %+v", a)
	}
}

// TestLinksOutlastTheLimit: the limit ends while the link moves.
func TestLinksOutlastTheLimit(t *testing.T) {
	h := newLimitHost(t, "", "")
	h.runner.delay = testLimit + 100*time.Millisecond
	h.feature("a", plainImage, sendImage(plainImage))

	name, reply := h.update()
	if name != "" || len(reply.Features) != 1 || !reply.Features[0].Results[0].Linked || reply.Features[0].Results[0].NextActionMessage != "" || !h.linked("a") {
		t.Errorf("reply = %s %+v, linked: %v", name, reply, h.linked("a"))
	}
	h.wantRefresh()
}

// TestTheRefreshOutlastsTheLimit: the limit ends during the first command of
// the refresh. No command is stopped, and the reply says how the refresh ended.
func TestTheRefreshOutlastsTheLimit(t *testing.T) {
	const slow = `[ -e "$0.ran" ] || { : > "$0.ran"; sleep 2.2; }`
	tests := []struct {
		name, refresh, sysusers string
		wantName, wantMessage   string
	}{
		{name: "succeeds", refresh: slow},
		{name: "fails", refresh: slow + "\nexit 1", wantName: errUpdateFailed, wantMessage: textFailed},
		{name: "activation fails", refresh: slow, sysusers: "exit 1", wantName: errActivationIncomplete, wantMessage: textActivation},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h := newLimitHost(t, test.refresh, test.sysusers)
			h.feature("a", plainImage, sendImage(plainImage))
			name, reply := h.update()
			if name != test.wantName || reply.Message != test.wantMessage || len(reply.Features) != 1 || !reply.Features[0].Results[0].Linked {
				t.Errorf("reply = %s %+v, want %s %q", name, reply, test.wantName, test.wantMessage)
			}
			wantAdvice := rebootAdvice
			if test.wantName == "" {
				wantAdvice = ""
				h.wantRefresh()
			}
			if got := reply.Features[0].Results[0].NextActionMessage; got != wantAdvice {
				t.Errorf("next_action_message = %q, want %q", got, wantAdvice)
			}
		})
	}
}

// TestATimeoutOfOneRequestIsNotTheLimit: a source that does not answer in time
// also gives DeadlineExceeded.
func TestATimeoutOfOneRequestIsNotTheLimit(t *testing.T) {
	results := []updex.UpdateFeaturesResult{{Results: []updex.UpdateResult{{Error: "x"}}}}
	if _, message := failure(results, context.DeadlineExceeded, nil); message != textComponents {
		t.Errorf("message = %q", message)
	}
}
