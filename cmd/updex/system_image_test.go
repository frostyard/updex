package updex

import (
	"strings"
	"testing"
)

func TestSystemImageServerIsHiddenAndSocketActivated(t *testing.T) {
	root := NewRootCmd()
	cmd, _, err := root.Find([]string{"system-image-server"})
	if err != nil || cmd.Name() != "system-image-server" || !cmd.Hidden {
		t.Fatalf("system-image-server is not registered as a hidden command: %v", err)
	}
	t.Setenv("LISTEN_PID", "")
	if err := cmd.RunE(cmd, nil); err == nil || !strings.Contains(err.Error(), "systemd") {
		t.Errorf("run without activation: %v", err)
	}
}
