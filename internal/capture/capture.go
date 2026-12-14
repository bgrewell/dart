// Package capture gives an execute step or test an empty directory on its
// node to write artifacts into, and collects what it leaves there, plus
// files named by pattern, into the run's artifacts directory.
package capture

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/internal/helpers"
	"github.com/bgrewell/dart/pkg/ifaces"
)

// EnvVar is the environment variable an execute step or test finds its
// empty artifacts directory in.
const EnvVar = "DART_ARTIFACTS_DIR"

// remoteRoot is where the directory is made on nodes other than local.
const remoteRoot = "/tmp"

// setupFailedExit is the exit status of a wrapped command whose directory
// could not be made; the marker on stderr is what identifies the failure.
const setupFailedExit = 125

// Capture is the temporary directory an execute step or test writes
// artifacts into, on the node that runs it, and the collection of what it
// leaves there into the run's artifacts directory.
//
// On a local node the directory is a host temporary directory. On any other
// node it is /tmp/dart-artifacts-<random>, named on the host and made by
// the wrapped command itself, so it costs no extra call and belongs to the
// user the command runs as, with no permission change. After the command,
// one call lists its files and, when there are none, removes it; that is
// the only extra call in the common case. Files are read through the
// node's FileReader when it has one, otherwise as base64 through the
// node's shell.
type Capture struct {
	node     ifaces.Node
	nodeName string
	local    bool
	dir      string
	// removed is set once the directory is gone
	removed bool
}

// Start prepares the directory for node. A local node's is created at once
// on the host; any other node's is created by the first wrapped command.
func Start(node ifaces.Node, nodeName string, local bool) (*Capture, error) {
	c := &Capture{node: node, nodeName: nodeName, local: local}
	if local {
		dir, err := os.MkdirTemp("", "dart-artifacts-")
		if err != nil {
			return nil, fmt.Errorf("cannot create a temporary artifacts directory: %w", err)
		}
		c.dir = dir
		return c, nil
	}
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return nil, fmt.Errorf("cannot name a temporary artifacts directory: %w", err)
	}
	c.dir = path.Join(remoteRoot, "dart-artifacts-"+hex.EncodeToString(random))
	return c, nil
}

// Dir returns the temporary directory's path on the node.
func (c *Capture) Dir() string {
	return c.dir
}

// marker is the stderr line a wrapped command prints when it cannot make
// the directory. It names the directory, so no command prints it by
// accident.
func (c *Capture) marker() string {
	return "dart: cannot create artifacts directory " + c.dir
}

// Wrap returns command with DART_ARTIFACTS_DIR set to the directory. It is
// a shell prefix rather than an executor setting, so it works the same on
// every node type, as workdir does. On a node other than local the prefix
// also makes the directory; a later wrapped command, such as a retry, finds
// it made and uses it, provided it is still a directory and not a symbolic
// link. Nobody else can have made it first: its name is random and unknown
// until the first command runs, and /tmp's sticky bit keeps others from
// replacing it afterwards. When that fails the command does not run: the prefix
// prints the marker and exits 125, which SetupError recognizes.
func (c *Capture) Wrap(command string) string {
	q := helpers.ShellQuote(c.dir)
	env := fmt.Sprintf("%s=%s; export %s; %s", EnvVar, q, EnvVar, command)
	if c.local {
		return env
	}
	return fmt.Sprintf("{ mkdir -m 700 -- %[1]s 2>/dev/null || { [ -d %[1]s ] && [ ! -L %[1]s ]; }; } || { printf '%%s\\n' %[2]s >&2; exit %[3]d; }; %[4]s",
		q, helpers.ShellQuote(c.marker()), setupFailedExit, env)
}

// SetupError returns the error for a wrapped command that could not make
// the directory, and nil for any other result, including a failure of the
// command itself.
func (c *Capture) SetupError(result *execution.ExecutionResult) error {
	if c.local || result == nil || result.ExitCode != setupFailedExit {
		return nil
	}
	stderr, _ := result.StderrBytes() // unreadable stderr carries no marker
	if !strings.Contains(string(stderr), c.marker()) {
		return nil
	}
	return fmt.Errorf("cannot create a temporary artifacts directory on node %s: mkdir -m 700 %s failed", c.nodeName, c.dir)
}

// Close removes the temporary directory and everything in it, unless
// collection already did.
func (c *Capture) Close() error {
	if c.removed {
		return nil
	}
	if c.local {
		return os.RemoveAll(c.dir)
	}
	if _, err := c.run("rm -rf -- " + helpers.ShellQuote(c.dir)); err != nil {
		return fmt.Errorf("removing temporary artifacts directory %s on node %s: %w", c.dir, c.nodeName, err)
	}
	c.removed = true
	return nil
}

// MissedError reports artifacts patterns that matched no regular file. It
// is returned on its own only when nothing else went wrong, so a caller
// can treat it as a failed check rather than an error.
type MissedError struct {
	Node     string
	Patterns []string
}

// Error names every pattern that matched nothing.
func (e *MissedError) Error() string {
	quoted := make([]string, len(e.Patterns))
	for i, p := range e.Patterns {
		quoted[i] = fmt.Sprintf("%q", p)
	}
	noun := "pattern"
	if len(quoted) > 1 {
		noun = "patterns"
	}
	return fmt.Sprintf("artifacts %s %s matched no files on node %s", noun, strings.Join(quoted, ", "), e.Node)
}

// OnlyMissed returns err as a MissedError when that is all it is.
func OnlyMissed(err error) (*MissedError, bool) {
	missed, ok := err.(*MissedError) //nolint:errorlint // only an unwrapped MissedError means nothing else failed
	return missed, ok
}

// Collect stores every regular file under the directory, at its path
// relative to the directory, and every regular file matching one of
// patterns, by its base name, through sink. Symbolic links are skipped.
// Patterns are expanded by filepath.Glob on a local node and by the node's
// shell otherwise.
//
// Everything that can be collected is collected before anything is
// reported: a file that cannot be stored or a pattern that cannot be
// expanded does not stop the others. Patterns that matched nothing are
// reported together as a MissedError, returned alone when nothing else
// failed and joined with the other failures otherwise. Collect returns how
// many files were stored.
func (c *Capture) Collect(sink artifacts.Collector, patterns []string) (int, error) {
	type item struct{ src, rel string }
	var items []item
	var errs []error

	found, err := c.listDir()
	if err != nil {
		return 0, err
	}
	for _, src := range found {
		rel, err := c.relative(src)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		items = append(items, item{src, rel})
	}
	var missed []string
	for _, pattern := range patterns {
		matches, err := c.glob(pattern)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if len(matches) == 0 {
			missed = append(missed, pattern)
			continue
		}
		for _, src := range matches {
			items = append(items, item{src, path.Base(filepath.ToSlash(src))})
		}
	}

	stored := 0
	if len(items) > 0 && sink == nil {
		errs = append(errs, errors.New("files were produced for collection, but no artifacts directory is configured"))
		items = nil
	}
	for _, it := range items {
		if err := c.store(sink, it.src, it.rel); err != nil {
			errs = append(errs, err)
			continue
		}
		stored++
	}

	var missedErr error
	if len(missed) > 0 {
		missedErr = &MissedError{Node: c.nodeName, Patterns: missed}
	}
	if len(errs) == 0 {
		return stored, missedErr
	}
	return stored, errors.Join(append(errs, missedErr)...)
}

// relative turns a path find reported into one relative to the directory.
func (c *Capture) relative(src string) (string, error) {
	if c.local {
		rel, err := filepath.Rel(c.dir, src)
		if err != nil {
			return "", err
		}
		return filepath.ToSlash(rel), nil
	}
	prefix := strings.TrimSuffix(c.dir, "/") + "/"
	if !strings.HasPrefix(src, prefix) {
		return "", fmt.Errorf("node %s listed %q, which is outside %s", c.nodeName, src, c.dir)
	}
	return strings.TrimPrefix(src, prefix), nil
}

// listDir lists the regular files under the directory, sorted.
func (c *Capture) listDir() ([]string, error) {
	if c.local {
		var files []string
		err := filepath.WalkDir(c.dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Type().IsRegular() {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("listing %s: %w", c.dir, err)
		}
		sort.Strings(files)
		return files, nil
	}
	// One call: the directory may never have been made (no command ran),
	// and one with no files is removed at once, so Close has nothing left
	// to do
	q := helpers.ShellQuote(c.dir)
	script := fmt.Sprintf(`[ -d %[1]s ] || exit 0; find %[1]s -type f -print0 || exit 1; [ -n "$(find %[1]s -type f | head -n 1)" ] || rm -rf -- %[1]s`, q)
	out, err := c.run(script)
	if err != nil {
		return nil, fmt.Errorf("listing %s on node %s: %w", c.dir, c.nodeName, err)
	}
	files := splitNul(out)
	if len(files) == 0 {
		c.removed = true
	}
	return files, nil
}

// glob lists the regular files, not symbolic links, matching pattern.
func (c *Capture) glob(pattern string) ([]string, error) {
	if c.local {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return nil, fmt.Errorf("artifacts pattern %q: %w", pattern, err)
		}
		var files []string
		for _, m := range matches {
			info, err := os.Lstat(m)
			if err == nil && info.Mode().IsRegular() {
				files = append(files, m)
			}
		}
		sort.Strings(files)
		return files, nil
	}
	// The pattern is left unquoted so the shell expands it; an unmatched
	// pattern stays literal and fails the -f test
	script := "for f in " + pattern + `; do if [ -f "$f" ] && [ ! -L "$f" ]; then printf '%s\0' "$f"; fi; done`
	out, err := c.run(script)
	if err != nil {
		return nil, fmt.Errorf("expanding artifacts pattern %q on node %s: %w", pattern, c.nodeName, err)
	}
	return splitNul(out), nil
}

// store copies one file from the node into sink as rel.
func (c *Capture) store(sink artifacts.Collector, src, rel string) error {
	r, err := c.open(src)
	if err != nil {
		return err
	}
	_, addErr := sink.AddFile(rel, r)
	closeErr := r.Close()
	if addErr != nil {
		return fmt.Errorf("collecting %s from node %s: %w", src, c.nodeName, addErr)
	}
	if closeErr != nil {
		return fmt.Errorf("collecting %s from node %s: %w", src, c.nodeName, closeErr)
	}
	return nil
}

// open reads a file from the node: from the host filesystem for a local
// node, through the node's FileReader when it has one, otherwise as base64
// through the node's shell, which holds the whole file in memory.
func (c *Capture) open(src string) (io.ReadCloser, error) {
	if c.local {
		f, err := os.Open(src)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", src, err)
		}
		return f, nil
	}
	if reader, ok := c.node.(ifaces.FileReader); ok {
		r, err := reader.ReadFile(src)
		if err != nil {
			return nil, fmt.Errorf("fetching %s from node %s: %w", src, c.nodeName, err)
		}
		return r, nil
	}
	out, err := c.run("base64 < " + helpers.ShellQuote(src))
	if err != nil {
		return nil, fmt.Errorf("fetching %s from node %s (needs base64 on the node): %w", src, c.nodeName, err)
	}
	data, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(string(out)), ""))
	if err != nil {
		return nil, fmt.Errorf("fetching %s from node %s: decoding base64: %w", src, c.nodeName, err)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// run executes a command on the node and returns its stdout, failing on a
// non-zero exit with the command's stderr.
func (c *Capture) run(command string) ([]byte, error) {
	result, err := c.node.Execute(command)
	if err != nil {
		return nil, err
	}
	return checkedStdout(result)
}

func checkedStdout(result *execution.ExecutionResult) ([]byte, error) {
	stdout, err := result.StdoutBytes()
	if err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		stderr, _ := result.StderrBytes() // best effort: the exit code is the error
		return nil, fmt.Errorf("exit code %d: %s", result.ExitCode, strings.TrimSpace(string(stderr)))
	}
	return stdout, nil
}

// splitNul splits NUL-terminated output into its non-empty fields.
func splitNul(out []byte) []string {
	var fields []string
	for _, f := range bytes.Split(out, []byte{0}) {
		if len(f) > 0 {
			fields = append(fields, string(f))
		}
	}
	return fields
}
