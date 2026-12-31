package sysext

import "github.com/frostyard/updex/v2/config"

// MockRunner records sysext operations without changing the filesystem.
type MockRunner struct {
	RefreshCalled bool
	RefreshErr    error
	MergeCalled   bool
	MergeErr      error
	UnmergeCalled bool
	UnmergeErr    error
	// LinkToSysextCalled records a link through the newest-image or exact-path entry points.
	LinkToSysextCalled bool
	LinkToSysextErr    error
	// LinkToSysextAtDir records the directory the last LinkToSysextAt or LinkImageAt call
	// was given. It stays empty when only the pathless LinkToSysext was
	// called, so a test can tell the two apart.
	LinkToSysextAtDir string
	// LinkVersionAtCalls records the versions LinkVersionAt was asked to link.
	LinkVersionAtCalls []string
	// LinkVersionAtErr is returned by LinkVersionAt.
	LinkVersionAtErr error
}

var _ VersionSysextRunner = (*MockRunner)(nil)

// MockRunner is a PathSysextRunner: a compile-time reminder that dropping
// LinkToSysextAt would turn every client using it into a refused legacy
// runner.
var _ PathSysextRunner = (*MockRunner)(nil)

func (m *MockRunner) Refresh() error {
	m.RefreshCalled = true
	return m.RefreshErr
}

func (m *MockRunner) Merge() error {
	m.MergeCalled = true
	return m.MergeErr
}

func (m *MockRunner) Unmerge() error {
	m.UnmergeCalled = true
	return m.UnmergeErr
}

func (m *MockRunner) LinkToSysext(_ *config.Transfer) error {
	m.LinkToSysextCalled = true
	return m.LinkToSysextErr
}

// LinkToSysextAt records sysextDir and reports LinkToSysextErr. It creates
// no link: callers that need a real one inject DefaultRunner instead.
func (m *MockRunner) LinkToSysextAt(_ *config.Transfer, sysextDir string) error {
	m.LinkToSysextCalled = true
	m.LinkToSysextAtDir = sysextDir
	return m.LinkToSysextErr
}

// LinkVersionAt records version and reports LinkVersionAtErr. It creates no
// link, like LinkToSysextAt.
func (m *MockRunner) LinkVersionAt(_ *config.Transfer, _, version string) error {
	m.LinkVersionAtCalls = append(m.LinkVersionAtCalls, version)
	return m.LinkVersionAtErr
}

// LinkImageAt records the link directory without writing a link.
func (m *MockRunner) LinkImageAt(t *config.Transfer, sysextDir, _ string) error {
	return m.LinkToSysextAt(t, sysextDir)
}

var _ ImageSysextRunner = (*MockRunner)(nil)
