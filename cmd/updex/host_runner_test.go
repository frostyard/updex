package updex

import (
	"errors"
	"testing"

	"github.com/frostyard/updex/v2/config"
	"github.com/frostyard/updex/v2/internal/testutil"
	"github.com/frostyard/updex/v2/sysext"
)

// hostRunner makes real links, and records a refresh and an unmerge in the
// merged state as systemd-sysext does. A refresh that fails merges nothing,
// unless only the activation did not finish.
type hostRunner struct {
	*sysext.MockRunner
	t                *testing.T
	links, hierarchy string
}

func (r *hostRunner) LinkToSysextAt(t *config.Transfer, dir string) error {
	return errors.Join(r.MockRunner.LinkToSysextAt(t, dir), sysext.LinkToSysextAt(t, dir))
}

func (r *hostRunner) Unmerge() error {
	err := r.MockRunner.Unmerge()
	if err == nil {
		testutil.Unmerge(r.t, r.hierarchy)
	}
	return err
}

func (r *hostRunner) Refresh() error {
	err := r.MockRunner.Refresh()
	if err == nil || errors.Is(err, sysext.ErrActivationIncomplete) {
		testutil.MergeLinks(r.t, r.links, r.hierarchy)
	}
	return err
}
