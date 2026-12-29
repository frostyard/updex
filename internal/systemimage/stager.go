package systemimage

import (
	"bytes"
	"os/exec"
	"regexp"
	"strings"
)

func stagerCommand() *exec.Cmd {
	cmd := exec.Command("/usr/libexec/bootc-update-stage")
	cmd.Dir = "/"
	cmd.Env = []string{
		"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "LC_ALL=C.UTF-8",
		"SNOSI_RUN_DIR=" + snosiRunDir, "SNOSI_STAGED_PACKAGES_LIB=/usr/lib/snosi/staged-packages.sh",
	}
	return cmd
}

// lineWriter consumes all output, even a line that does not fit in its buffer.
// It never publishes a partial line or logs the tail of an oversized line.
type lineWriter struct {
	line     []byte
	tooLong  bool
	complete func(string)
}

func (w *lineWriter) Write(data []byte) (int, error) {
	n := len(data)
	for len(data) > 0 {
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			end = len(data)
		}
		if len(w.line)+end > maxMessage {
			w.tooLong = true
		}
		if !w.tooLong {
			w.line = append(w.line, data[:end]...)
		}
		if end == len(data) {
			break
		}
		w.finish()
		data = data[end+1:]
	}
	return n, nil
}

func (w *lineWriter) finish() {
	if w.tooLong {
		w.complete("[oversized output line omitted]")
	} else {
		w.complete(string(w.line))
	}
	w.line = w.line[:0]
	w.tooLong = false
}

// Keep log diagnostics without copying URLs from tools such as podman and
// bootc. Go HTTP errors can also quote an invalid URL without a scheme.
var sourceURL = regexp.MustCompile(`(?i)([\w+.-]*://|\bhttps?:|\b(get|parse) ").*`)

func (s service) stage(cmd *exec.Cmd, publish func(progress), mayStart func() bool) *reply {
	journal := func(line string) { s.journal.Print(sourceURL.ReplaceAllString(line, "[URL removed]")) }
	var last string
	stdout := &lineWriter{complete: func(line string) {
		journal(line)
		last = line
		switch {
		case strings.HasPrefix(line, "Staging update: "):
			publish(progress{"staging", "Staging the system image update."})
		case strings.HasPrefix(line, "Unlocking the download-only deployment already staged for "):
			publish(progress{"unlocking", "Unlocking the staged deployment."})
		}
	}}
	stderr := &lineWriter{complete: journal}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if !mayStart() {
		return nil
	}
	// No CommandContext or WaitDelay: disconnecting must not kill this run.
	err := cmd.Run()
	for _, output := range []*lineWriter{stdout, stderr} {
		if len(output.line) > 0 || output.tooLong {
			output.finish()
		}
	}
	if err != nil {
		s.journal.Printf("system image stager failed: %v", err)
		return failed()
	}
	return stageResult(last)
}

func failed() *reply {
	return &reply{Error: interfaceName + ".Failed", Parameters: map[string]string{"message": "The system image update did not report completion. See the system journal."}}
}

// Only the last stdout line counts. Stderr is diagnostic, and a successful
// exit without a recognized terminal token is not a completed run.
func stageResult(line string) *reply {
	text, tags, found := strings.Cut(line, "[snosi-result=")
	if !found || (text != "" && !strings.HasSuffix(text, " ")) || strings.Contains(text, "[snosi-result") {
		return failed()
	}
	out := make([]string, 0, 3)
	for _, modifier := range []string{"new", "unlocked"} {
		if rest, ok := strings.CutPrefix(tags, modifier+"] [snosi-result="); ok {
			out = append(out, modifier)
			tags = rest
		}
	}
	terminal, ok := strings.CutSuffix(tags, "]")
	if !ok {
		return failed()
	}
	var message string
	switch terminal {
	case "busy":
		if len(out) != 0 {
			return failed()
		}
		return &reply{Error: interfaceName + ".Busy", Parameters: map[string]string{"message": "The system image stager reported that it was busy."}}
	case "nothing-new":
		message = "No new system image was staged."
	case "held":
		message = "The image matches the rollback deployment and was not staged again."
	case "going-back":
		message = "The update check stopped because a rollback is queued."
	case "unlocked":
		if len(out) > 0 && out[len(out)-1] == "unlocked" {
			return failed()
		}
		message = "The staged system image was unlocked."
	default:
		return failed()
	}
	return &reply{Parameters: result{append(out, terminal), message}}
}
