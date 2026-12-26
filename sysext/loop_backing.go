package sysext

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// loopBackingMatch snapshots the backing paths of attached loop devices. A
// path might be under a different prefix from the one visible to updex, so
// match both its file name and its resolved device/inode identity.
func loopBackingMatch(p VacuumPaths, targetDir string) func(string) bool {
	dir := p.SysBlockDir
	if dir == "" {
		dir = "/sys/block"
	}
	entries, _ := os.ReadDir(dir)
	names := make(map[string]bool)
	var files []os.FileInfo
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "loop") {
			continue
		}
		data, err := readLimitedFile(filepath.Join(dir, entry.Name(), "loop", "backing_file"), 4096)
		path := strings.TrimSuffix(string(data), "\n")
		if err != nil || !filepath.IsAbs(path) {
			continue
		}
		names[filepath.Base(path)] = true
		if info, err := os.Stat(path); err == nil {
			files = append(files, info)
		}
	}
	if len(names) == 0 && p.PreviousLinkTarget != "" {
		names[filepath.Base(p.PreviousLinkTarget)] = true
	}
	return func(name string) bool {
		if names[name] {
			return true
		}
		if len(files) == 0 {
			return false
		}
		info, err := os.Stat(filepath.Join(targetDir, name))
		return err == nil && slices.ContainsFunc(files, func(backing os.FileInfo) bool {
			return os.SameFile(backing, info)
		})
	}
}
