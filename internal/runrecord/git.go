package runrecord

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Git is a definition file's git provenance.
type Git struct {
	Commit string `json:"commit"`
	// Dirty is set when a tracked file anywhere in the working tree has
	// uncommitted changes. Untracked files do not count.
	Dirty bool `json:"dirty"`
	// Path is the file's path relative to the repository's top level.
	Path string `json:"path"`
}

// gitTimeout bounds each git command, so a stuck repository cannot hold
// up a run.
const gitTimeout = 5 * time.Second

// ReadGit returns the git provenance of the file at path, or nil when git
// is not installed or the file is not in a repository with a commit.
func ReadGit(path string) *Git {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil
	}
	dir := filepath.Dir(abs)
	out, err := git(dir, "rev-parse", "--show-toplevel", "HEAD")
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		return nil
	}
	top, commit := lines[0], lines[1]
	// The top level is reported with symbolic links resolved
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	rel, err := filepath.Rel(top, abs)
	if err != nil || strings.HasPrefix(rel, "..") {
		return nil
	}
	// Untracked files do not count, as with git describe --dirty: the run
	// record itself is often one
	status, err := git(dir, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return nil
	}
	return &Git{Commit: commit, Dirty: strings.TrimSpace(status) != "", Path: filepath.ToSlash(rel)}
}

func git(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
	return string(out), err
}
