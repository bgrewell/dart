package capture

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shellNode stands in for a remote node: it runs commands in a real shell on
// this machine, but Capture is told it is not local, so every remote code
// path (mktemp, find, shell globs, base64, rm) runs for real.
type shellNode struct {
	commands []string
	// fail makes commands containing the key fail with the value as stderr
	fail map[string]string
}

func (n *shellNode) Setup() error    { return nil }
func (n *shellNode) Teardown() error { return nil }
func (n *shellNode) Close() error    { return nil }

func (n *shellNode) Execute(command string, _ ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	n.commands = append(n.commands, command)
	for key, stderr := range n.fail {
		if strings.Contains(command, key) {
			return &execution.ExecutionResult{ExitCode: 1, Stdout: strings.NewReader(""), Stderr: strings.NewReader(stderr)}, nil
		}
	}
	cmd := exec.Command("sh", "-c", command)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return nil, err
		}
		code = exitErr.ExitCode()
	}
	return &execution.ExecutionResult{ExitCode: code, Stdout: &stdout, Stderr: &stderr}, nil
}

// readerNode is a shellNode that also streams files, as an LXD node does.
type readerNode struct {
	shellNode
	read []string
}

func (n *readerNode) ReadFile(path string) (io.ReadCloser, error) {
	n.read = append(n.read, path)
	return os.Open(path)
}

// collected lists the files in the recorder's single entry, relative to
// the artifacts directory, with their contents.
func collected(t *testing.T, dir string, r *artifacts.Recorder) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, e := range r.Entries() {
		for _, f := range e.Artifacts {
			data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f.Path)))
			require.NoError(t, err)
			assert.Equal(t, int64(len(data)), f.Size)
			assert.Len(t, f.SHA256, 64)
			out[f.Path] = string(data)
		}
	}
	return out
}

func TestCaptureCollect(t *testing.T) {
	tests := []struct {
		name     string
		local    bool
		reader   bool
		command  string
		patterns func(outside string) []string
		want     map[string]string
		wantErr  string
	}{
		{
			name:    "remote: files in the directory, subdirectories kept, binary safe",
			command: `printf 'hello' > "$DART_ARTIFACTS_DIR/a.txt"; mkdir "$DART_ARTIFACTS_DIR/sub dir"; printf '\001\000\377' > "$DART_ARTIFACTS_DIR/sub dir/b.bin"`,
			want:    map[string]string{"step-1/a.txt": "hello", "step-1/sub dir/b.bin": "\x01\x00\xff"},
		},
		{
			name:    "remote with a file reader",
			reader:  true,
			command: `printf 'streamed' > "$DART_ARTIFACTS_DIR/video.webm"`,
			want:    map[string]string{"step-1/video.webm": "streamed"},
		},
		{
			name:    "local node",
			local:   true,
			command: `printf 'local' > "$DART_ARTIFACTS_DIR/l.txt"`,
			want:    map[string]string{"step-1/l.txt": "local"},
		},
		{
			name:    "symlinks are skipped",
			command: `printf 'x' > "$DART_ARTIFACTS_DIR/real"; ln -s /etc/hostname "$DART_ARTIFACTS_DIR/link"`,
			want:    map[string]string{"step-1/real": "x"},
		},
		{
			name:     "remote: pattern matches collected by base name",
			command:  `true`,
			patterns: func(outside string) []string { return []string{outside + "/*.log"} },
			want:     map[string]string{"step-1/one.log": "1", "step-1/two.log": "2"},
		},
		{
			name:     "local: pattern matches",
			local:    true,
			command:  `true`,
			patterns: func(outside string) []string { return []string{filepath.Join(outside, "*.log")} },
			want:     map[string]string{"step-1/one.log": "1", "step-1/two.log": "2"},
		},
		{
			name:     "remote: pattern matching nothing is an error",
			command:  `true`,
			patterns: func(outside string) []string { return []string{outside + "/*.nothing"} },
			wantErr:  `artifacts pattern "` + "OUTSIDE" + `/*.nothing" matched no files on node vm`,
		},
		{
			name:     "local: pattern matching nothing is an error",
			local:    true,
			command:  `true`,
			patterns: func(outside string) []string { return []string{filepath.Join(outside, "*.nothing")} },
			wantErr:  "matched no files on node vm",
		},
		{
			name:     "local: bad pattern",
			local:    true,
			command:  `true`,
			patterns: func(string) []string { return []string{"[unclosed"} },
			wantErr:  `artifacts pattern "[unclosed"`,
		},
		{
			name:     "a pattern match clashing with a directory file",
			command:  `printf 'x' > "$DART_ARTIFACTS_DIR/one.log"`,
			patterns: func(outside string) []string { return []string{outside + "/one.log"} },
			wantErr:  "artifact already exists",
		},
		{
			name:    "nothing produced",
			command: `true`,
			want:    map[string]string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			outside := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(outside, "one.log"), []byte("1"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(outside, "two.log"), []byte("2"), 0o644))
			require.NoError(t, os.Mkdir(filepath.Join(outside, "dir.log"), 0o755))

			var node interface {
				Execute(string, ...execution.ExecutionOption) (*execution.ExecutionResult, error)
			}
			sn := &shellNode{}
			rn := &readerNode{}
			c := (*Capture)(nil)
			var err error
			if tt.reader {
				node = rn
				c, err = Start(rn, "vm", tt.local)
			} else {
				node = sn
				c, err = Start(sn, "vm", tt.local)
			}
			require.NoError(t, err)
			if tt.local {
				require.DirExists(t, c.Dir())
			} else {
				assert.True(t, strings.HasPrefix(c.Dir(), "/tmp/dart-artifacts-"), c.Dir())
				assert.NoDirExists(t, c.Dir(), "made by the wrapped command, not before")
			}

			// The command runs through the same node, wrapped
			res, err := node.Execute(c.Wrap(tt.command))
			require.NoError(t, err)
			require.Equal(t, 0, res.ExitCode)
			require.NoError(t, c.SetupError(res))
			calls := len(sn.commands) + len(rn.commands)

			artifactsDir := filepath.Join(t.TempDir(), "run")
			rec := artifacts.NewRecorder(artifacts.NewDirStore(artifactsDir), "s", 1, func() time.Time { return time.Unix(0, 0) })
			rec.Begin(artifacts.Item{Phase: artifacts.PhaseSetup, Name: "step", Node: "vm"})
			var patterns []string
			if tt.patterns != nil {
				patterns = tt.patterns(outside)
			}
			n, collectErr := c.Collect(rec, patterns)
			rec.End(artifacts.StatusPassed, "")
			require.NoError(t, c.Close())
			assert.NoDirExists(t, c.Dir(), "the temporary directory is removed")

			if tt.wantErr != "" {
				require.Error(t, collectErr)
				assert.Contains(t, collectErr.Error(), strings.ReplaceAll(tt.wantErr, "OUTSIDE", outside))
				return
			}
			require.NoError(t, collectErr)
			assert.Equal(t, len(tt.want), n)
			assert.Equal(t, tt.want, collected(t, artifactsDir, rec))
			if len(tt.want) == 0 {
				assert.NoDirExists(t, artifactsDir, "nothing collected, nothing created")
				if !tt.local {
					assert.Equal(t, calls+1, len(sn.commands)+len(rn.commands),
						"nothing produced costs exactly one call: list and remove")
				}
			}
			if tt.reader {
				assert.NotEmpty(t, rn.read, "the file reader is used")
				for _, cmd := range rn.commands {
					assert.NotContains(t, cmd, "base64")
				}
			}
		})
	}
}

// The temporary directory is quoted everywhere it is used.
func TestCaptureQuotesTheDirectory(t *testing.T) {
	c := &Capture{node: &shellNode{}, nodeName: "vm", dir: "/tmp/it's here"}
	wrapped := c.Wrap("make")
	q := `'/tmp/it'\''s here'`
	assert.Equal(t, "{ mkdir -m 700 -- "+q+" 2>/dev/null || { [ -d "+q+" ] && [ ! -L "+q+" ]; }; } || "+
		`{ printf '%s\n' 'dart: cannot create artifacts directory /tmp/it'\''s here' >&2; exit 125; }; `+
		"DART_ARTIFACTS_DIR="+q+"; export DART_ARTIFACTS_DIR; make", wrapped)

	node := &shellNode{}
	c.node = node
	_, _ = c.listDir() // the directory does not exist: only the command matters
	c.removed = false
	require.NoError(t, c.Close())
	assert.Equal(t, []string{
		`[ -d ` + q + ` ] || exit 0; find ` + q + ` -type f -print0 || exit 1; [ -n "$(find ` + q + ` -type f | head -n 1)" ] || rm -rf -- ` + q,
		`rm -rf -- ` + q,
	}, node.commands)

	local := &Capture{local: true, dir: "/tmp/x"}
	assert.Equal(t, "DART_ARTIFACTS_DIR='/tmp/x'; export DART_ARTIFACTS_DIR; make", local.Wrap("make"))
}

// The wrapped command makes the directory itself. When it cannot, the
// command does not run and SetupError says so; a command that exits 125
// on its own is not mistaken for that.
func TestCaptureDirectorySetup(t *testing.T) {
	newCapture := func(t *testing.T) (*Capture, *shellNode) {
		node := &shellNode{}
		c, err := Start(node, "vm", false)
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.RemoveAll(c.Dir()) })
		return c, node
	}

	t.Run("parent missing", func(t *testing.T) {
		c, node := newCapture(t)
		c.dir = filepath.Join(t.TempDir(), "missing", "dart-artifacts-x")
		res, err := node.Execute(c.Wrap("echo ran"))
		require.NoError(t, err)
		assert.Equal(t, 125, res.ExitCode)
		out, _ := res.StdoutBytes()
		assert.Empty(t, out, "the command does not run")
		err = c.SetupError(res)
		require.Error(t, err)
		assert.Equal(t, "cannot create a temporary artifacts directory on node vm: mkdir -m 700 "+c.dir+" failed", err.Error())
	})

	t.Run("replaced by a symlink between attempts", func(t *testing.T) {
		c, node := newCapture(t)
		res, err := node.Execute(c.Wrap("true"))
		require.NoError(t, err)
		require.NoError(t, c.SetupError(res))
		info, err := os.Stat(c.Dir())
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
		require.NoError(t, os.Remove(c.Dir()))
		require.NoError(t, os.Symlink(t.TempDir(), c.Dir()))
		res, err = node.Execute(c.Wrap("echo ran"))
		require.NoError(t, err)
		assert.Error(t, c.SetupError(res))
		require.NoError(t, os.Remove(c.Dir()))
	})

	t.Run("a later attempt reuses the directory, quietly", func(t *testing.T) {
		c, node := newCapture(t)
		for i := 0; i < 2; i++ {
			res, err := node.Execute(c.Wrap(`echo x >> "$DART_ARTIFACTS_DIR/n"`))
			require.NoError(t, err)
			require.NoError(t, c.SetupError(res))
			stderr, _ := res.StderrBytes()
			assert.Empty(t, stderr, "mkdir's complaint about an existing directory is not the command's output")
		}
		data, err := os.ReadFile(filepath.Join(c.Dir(), "n"))
		require.NoError(t, err)
		assert.Equal(t, "x\nx\n", string(data))
		require.NoError(t, c.Close())
	})

	t.Run("the command's own 125 is the command's", func(t *testing.T) {
		c, node := newCapture(t)
		res, err := node.Execute(c.Wrap("echo 'some error' >&2; exit 125"))
		require.NoError(t, err)
		assert.Equal(t, 125, res.ExitCode)
		assert.NoError(t, c.SetupError(res))
		require.NoError(t, c.Close())
	})

	t.Run("local and nil results never report", func(t *testing.T) {
		assert.NoError(t, (&Capture{local: true}).SetupError(nil))
		assert.NoError(t, (&Capture{}).SetupError(nil))
		var s *Session
		assert.NoError(t, s.SetupError(nil))
	})
}

func TestCaptureErrors(t *testing.T) {
	tests := []struct {
		name    string
		fail    map[string]string
		write   bool
		wantErr string
	}{
		{"find fails", map[string]string{"find ": "find: not found"}, false, "listing"},
		{"base64 missing only matters when files exist", map[string]string{"base64": "base64: not found"}, false, ""},
		{"base64 missing with a file", map[string]string{"base64": "base64: not found"}, true,
			"(needs base64 on the node): exit code 1: base64: not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			node := &shellNode{fail: tt.fail}
			c, err := Start(node, "vm", false)
			require.NoError(t, err)
			defer func() { require.NoError(t, c.Close()) }()
			require.NoError(t, os.Mkdir(c.Dir(), 0o700))
			if tt.write {
				require.NoError(t, os.WriteFile(filepath.Join(c.Dir(), "f"), []byte("x"), 0o644))
			}
			rec := artifacts.NewRecorder(artifacts.NewDirStore(t.TempDir()), "s", 1, nil)
			rec.Begin(artifacts.Item{Phase: artifacts.PhaseTest, Name: "t", Node: "vm"})
			_, err = c.Collect(rec, nil)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// A command that never ran leaves no directory; collection is one call.
func TestCaptureNothingRan(t *testing.T) {
	node := &shellNode{}
	c, err := Start(node, "vm", false)
	require.NoError(t, err)
	n, err := c.Collect(nil, nil)
	require.NoError(t, err)
	assert.Zero(t, n)
	require.NoError(t, c.Close())
	assert.Len(t, node.commands, 1)
}

func TestCaptureWithoutSink(t *testing.T) {
	c, err := Start(&shellNode{}, "vm", true)
	require.NoError(t, err)
	defer func() { require.NoError(t, c.Close()) }()

	n, err := c.Collect(nil, nil)
	require.NoError(t, err, "nothing produced, nothing needed")
	assert.Zero(t, n)

	require.NoError(t, os.WriteFile(filepath.Join(c.Dir(), "f"), []byte("x"), 0o644))
	_, err = c.Collect(nil, nil)
	assert.ErrorContains(t, err, "no artifacts directory is configured")
}

func TestCaptureRejectsPathsOutsideTheDirectory(t *testing.T) {
	c := &Capture{nodeName: "vm", dir: "/tmp/cap"}
	_, err := c.relative("/etc/passwd")
	assert.ErrorContains(t, err, "outside /tmp/cap")
	rel, err := c.relative("/tmp/cap/a/b")
	require.NoError(t, err)
	assert.Equal(t, "a/b", rel)

	got := splitNul([]byte("a\x00b c\x00\x00"))
	sort.Strings(got)
	assert.Equal(t, []string{"a", "b c"}, got)
}

// Collection goes on past failures and misses; a miss alone is reported as
// a MissedError, anything else joins it.
func TestCaptureCollectReportsAfterwards(t *testing.T) {
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "one.log"), []byte("1"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "two.txt"), []byte("2"), 0o644))

	run := func(t *testing.T, command string, patterns []string) (int, []artifacts.Entry, error) {
		c, err := Start(&shellNode{}, "vm", true)
		require.NoError(t, err)
		res, err := (&shellNode{}).Execute(c.Wrap(command))
		require.NoError(t, err)
		require.Equal(t, 0, res.ExitCode)
		rec := artifacts.NewRecorder(artifacts.NewDirStore(t.TempDir()), "s", 1, nil)
		rec.Begin(artifacts.Item{Phase: artifacts.PhaseTest, Name: "t", Node: "vm"})
		n, err := c.Collect(rec, patterns)
		rec.End(artifacts.StatusPassed, "")
		require.NoError(t, c.Close())
		return n, rec.Entries(), err
	}

	t.Run("misses only", func(t *testing.T) {
		n, entries, err := run(t, `echo x > "$DART_ARTIFACTS_DIR/a"`,
			[]string{filepath.Join(outside, "*.none"), filepath.Join(outside, "*.log"), filepath.Join(outside, "*.zzz")})
		assert.Equal(t, 2, n, "the directory's file and the matching pattern's")
		missed, ok := OnlyMissed(err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, []string{filepath.Join(outside, "*.none"), filepath.Join(outside, "*.zzz")}, missed.Patterns)
		require.Len(t, entries, 1)
		assert.Len(t, entries[0].Artifacts, 2)
	})

	t.Run("a store failure does not stop the rest, and is not only a miss", func(t *testing.T) {
		n, entries, err := run(t, `echo x > "$DART_ARTIFACTS_DIR/one.log"`,
			[]string{filepath.Join(outside, "*.log"), filepath.Join(outside, "*.txt"), filepath.Join(outside, "*.none")})
		assert.Equal(t, 2, n, "one.log from the directory and two.txt; the second one.log fails")
		_, ok := OnlyMissed(err)
		assert.False(t, ok)
		assert.ErrorIs(t, err, artifacts.ErrExists)
		assert.ErrorContains(t, err, "matched no files")
		require.Len(t, entries, 1)
		assert.Len(t, entries[0].Artifacts, 2)
	})

	t.Run("one miss reads singular", func(t *testing.T) {
		err := &MissedError{Node: "vm", Patterns: []string{"/a"}}
		assert.Equal(t, `artifacts pattern "/a" matched no files on node vm`, err.Error())
		_, ok := OnlyMissed(nil)
		assert.False(t, ok)
	})
}
