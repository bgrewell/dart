package artifacts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// clock returns a now func that advances by a second on every call.
func clock() func() time.Time {
	t := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	return func() time.Time {
		t = t.Add(time.Second)
		return t
	}
}

func sum(data string) string {
	s := sha256.Sum256([]byte(data))
	return hex.EncodeToString(s[:])
}

func TestRecorderEntries(t *testing.T) {
	doc := &config.DocConfig{ID: "boot", Title: "Boot", Caption: "The boot menu", Section: "Install"}
	tests := []struct {
		name string
		run  func(r *Recorder)
		want []Entry
	}{
		{
			name: "no doc and no artifacts: no entry",
			run: func(r *Recorder) {
				r.Begin(Item{Phase: PhaseSetup, Name: "plain", Node: "vm"})
				r.End(StatusPassed, "")
			},
			want: []Entry{},
		},
		{
			name: "doc without artifacts is kept",
			run: func(r *Recorder) {
				r.Begin(Item{Phase: PhaseSetup, Name: "boot", Node: "vm", Doc: doc})
				r.End(StatusPassed, "")
			},
			want: []Entry{{Order: 1, Phase: PhaseSetup, Name: "boot", Node: "vm", Status: StatusPassed, DurationMS: 1000,
				Doc: &Doc{ID: "boot", Title: "Boot", Caption: "The boot menu", Section: "Install"}, Artifacts: []File{}}},
		},
		{
			name: "order counts every item across phases; expanded doc id gets the node",
			run: func(r *Recorder) {
				r.Begin(Item{Phase: PhaseSetup, Name: "plain", Node: "vm"})
				r.End(StatusPassed, "")
				r.Skip(Item{Phase: PhaseSetup, Name: "boot", Node: "a", Doc: doc, Expanded: true}, "resumed from checkpoint base")
				r.Begin(Item{Phase: PhaseTest, Name: "shot", Node: "vm"})
				_, err := r.Save("menu", "png", []byte("png"))
				require.NoError(t, err)
				r.End(StatusFailed, "")
				r.Begin(Item{Phase: PhaseTeardown, Name: "plain", Node: "vm"})
				r.End(StatusPassed, "")
			},
			want: []Entry{
				{Order: 2, Phase: PhaseSetup, Name: "boot", Node: "a", Status: StatusSkipped, SkipReason: "resumed from checkpoint base",
					DurationMS: 1000, Doc: &Doc{ID: "boot-a", Title: "Boot", Caption: "The boot menu", Section: "Install"}, Artifacts: []File{}},
				{Order: 3, Phase: PhaseTest, Name: "shot", Node: "vm", Status: StatusFailed, DurationMS: 1000,
					Artifacts: []File{{Path: "menu.png", Kind: KindScreenshot, Source: SourceConsole, SHA256: sum("png"), Size: 3}}},
			},
		},
		{
			name: "failure screenshot, screen text and collected files",
			run: func(r *Recorder) {
				r.Begin(Item{Phase: PhaseTest, Name: "Login works", Node: "vm"})
				_, err := r.Save("screen", "txt", []byte("login:"))
				require.NoError(t, err)
				_, err = SaveFailure(r, "login-works-failure", "png", []byte("fail"))
				require.NoError(t, err)
				_, err = r.AddFile("logs/app.log", strings.NewReader("hello"))
				require.NoError(t, err)
				r.End(StatusFailed, "")
			},
			want: []Entry{{Order: 1, Phase: PhaseTest, Name: "Login works", Node: "vm", Status: StatusFailed, DurationMS: 1000,
				Artifacts: []File{
					{Path: "screen.txt", Kind: KindScreenText, Source: SourceConsole, SHA256: sum("login:"), Size: 6},
					{Path: "login-works-failure.png", Kind: KindScreenshot, Source: SourceFailure, SHA256: sum("fail"), Size: 4},
					{Path: "login-works-1/logs/app.log", Kind: KindFile, Source: SourceExecute, SHA256: sum("hello"), Size: 5},
				}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRecorder(NewDirStore(t.TempDir()), "suite", 1, clock())
			tt.run(r)
			got := r.Entries()
			for i := range got {
				got[i].StartedAt = time.Time{}
				got[i].dir = ""
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRecorderEntryDirs(t *testing.T) {
	dir := t.TempDir()
	r := NewRecorder(NewDirStore(dir), "suite", 1, clock())
	// As the controller does before the run: every doc id in the suite
	r.Reserve("custom", "write-report-3", "x-7")
	add := func(item Item) string {
		r.Begin(item)
		p, err := r.AddFile("out.txt", strings.NewReader("x"))
		require.NoError(t, err)
		r.End(StatusPassed, "")
		rel, err := filepath.Rel(dir, p)
		require.NoError(t, err)
		return filepath.ToSlash(rel)
	}
	assert.Equal(t, "custom/out.txt", add(Item{Phase: PhaseSetup, Name: "a", Node: "n", Doc: &config.DocConfig{ID: "custom"}}))
	assert.Equal(t, "write-logs-2/out.txt", add(Item{Phase: PhaseSetup, Name: "Write logs", Node: "n"}))
	// A generated name that a doc id reserves gets a suffix, even though
	// the doc's entry has not run yet
	assert.Equal(t, "write-report-3-2/out.txt", add(Item{Phase: PhaseSetup, Name: "Write report", Node: "n"}))
	assert.Equal(t, "write-logs-4-vm1/out.txt", add(Item{Phase: PhaseSetup, Name: "Write logs", Node: "vm1", Expanded: true}))
	assert.Equal(t, "test-5/out.txt", add(Item{Phase: PhaseTest, Name: "!!!", Node: "n"}))
	// The doc id keeps its exact name, later in the run
	assert.Equal(t, "write-report-3/out.txt", add(Item{Phase: PhaseTest, Name: "slugclash", Node: "n", Doc: &config.DocConfig{ID: "write-report-3"}}))
	// The doc id the earlier generated name would have collided with, and
	// one an unreserved generated name already took
	assert.Equal(t, "x-7-2/out.txt", add(Item{Phase: PhaseTest, Name: "x", Node: "n"}))
	assert.Equal(t, "x-7/out.txt", add(Item{Phase: PhaseTest, Name: "y", Node: "n", Doc: &config.DocConfig{ID: "x-7"}}))
	// Two generated names that clash with each other: "a" at order 1 on
	// node "b-2" and "a-1-b" at order 2 both make "a-1-b-2"
	r2 := NewRecorder(NewDirStore(t.TempDir()), "s", 1, clock())
	r2.Begin(Item{Phase: PhaseTest, Name: "a", Node: "b-2", Expanded: true})
	r2.End(StatusPassed, "")
	r2.Begin(Item{Phase: PhaseTest, Name: "a-1-b", Node: "n"})
	r2.End(StatusPassed, "")
	assert.Equal(t, map[string]bool{"a-1-b-2": true, "a-1-b-2-2": true}, r2.dirs)
	// The manifest's name is never generated or given
	assert.True(t, r.reserved[ManifestFile])
}

func TestRecorderAddFileErrors(t *testing.T) {
	tests := []struct {
		name    string
		rel     string
		begin   bool
		wantErr string
	}{
		{"outside an entry", "a.txt", false, "no step or test is running"},
		{"absolute", "/etc/passwd", true, "must be a relative path"},
		{"climbs out", "../x", true, "must not contain a .. element"},
		{"climbs out in the middle", "a/../../x", true, "must not contain a .. element"},
		{"backslash climb", `a\..\..\x`, true, "must not contain a .. element"},
		{"empty", "", true, "must be a relative path"},
		{"dot", "./", true, "names no file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			r := NewRecorder(NewDirStore(dir), "suite", 1, clock())
			if tt.begin {
				r.Begin(Item{Phase: PhaseTest, Name: "t", Node: "n"})
			}
			_, err := r.AddFile(tt.rel, strings.NewReader("x"))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}

	t.Run("same file twice", func(t *testing.T) {
		r := NewRecorder(NewDirStore(t.TempDir()), "suite", 1, clock())
		r.Begin(Item{Phase: PhaseTest, Name: "t", Node: "n"})
		_, err := r.AddFile("a.txt", strings.NewReader("x"))
		require.NoError(t, err)
		_, err = r.AddFile("a.txt", strings.NewReader("y"))
		assert.ErrorIs(t, err, ErrExists)
	})
}

func TestRecorderWriteManifest(t *testing.T) {
	t.Run("nothing to write leaves no directory", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "run")
		r := NewRecorder(NewDirStore(dir), "suite", 1, clock())
		r.Begin(Item{Phase: PhaseSetup, Name: "plain", Node: "n"})
		r.End(StatusPassed, "")
		p, err := r.WriteManifest()
		require.NoError(t, err)
		assert.Empty(t, p)
		assert.NoDirExists(t, dir)
	})

	t.Run("written atomically, readable, rewritten", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "run")
		r := NewRecorder(NewDirStore(dir), "My Suite", 3, clock())
		r.Begin(Item{Phase: PhaseSetup, Name: "boot", Node: "vm", Doc: &config.DocConfig{ID: "boot"}})
		// Written while a step is still running, as after an abort: only
		// finished entries are listed
		p, err := r.WriteManifest()
		require.NoError(t, err)
		assert.Empty(t, p)
		r.End(StatusPassed, "")

		p, err = r.WriteManifest()
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(dir, ManifestFile), p)
		p, err = r.WriteManifest()
		require.NoError(t, err)

		data, err := os.ReadFile(p)
		require.NoError(t, err)
		var m map[string]any
		require.NoError(t, json.Unmarshal(data, &m))
		assert.EqualValues(t, 1, m["manifest_version"])
		assert.Equal(t, "My Suite", m["suite"])
		assert.EqualValues(t, 3, m["iteration"])
		assert.NotEmpty(t, m["started_at"])
		assert.NotEmpty(t, m["finished_at"])
		entries := m["entries"].([]any)
		require.Len(t, entries, 1)
		entry := entries[0].(map[string]any)
		assert.Equal(t, "boot", entry["doc"].(map[string]any)["id"])
		assert.Equal(t, []any{}, entry["artifacts"], "artifacts is always a list")
		assert.NotContains(t, entry, "skip_reason")

		left, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, left, 1, "no temporary files are left behind")
	})

	t.Run("unwritable directory", func(t *testing.T) {
		parent := t.TempDir()
		blocker := filepath.Join(parent, "file")
		require.NoError(t, os.WriteFile(blocker, nil, 0o644))
		r := NewRecorder(NewDirStore(filepath.Join(blocker, "run")), "s", 1, clock())
		r.Begin(Item{Phase: PhaseSetup, Name: "x", Node: "n", Doc: &config.DocConfig{ID: "x"}})
		r.End(StatusPassed, "")
		_, err := r.WriteManifest()
		assert.Error(t, err)
	})
}

func TestRecorderBeginEndsAnOpenEntry(t *testing.T) {
	r := NewRecorder(NewDirStore(t.TempDir()), "s", 0, clock())
	r.Begin(Item{Phase: PhaseSetup, Name: "a", Node: "n", Doc: &config.DocConfig{ID: "a"}})
	r.Begin(Item{Phase: PhaseSetup, Name: "b", Node: "n", Doc: &config.DocConfig{ID: "b"}})
	r.End(StatusPassed, "")
	r.End(StatusPassed, "") // nothing open: no effect
	got := r.Entries()
	require.Len(t, got, 2)
	assert.Equal(t, StatusFailed, got[0].Status)
	assert.Equal(t, StatusPassed, got[1].Status)
	assert.Equal(t, 1, r.Manifest().Iteration)
}

// A plain store saves failures through Save.
func TestSaveFailurePlainStore(t *testing.T) {
	store := NewDirStore(t.TempDir())
	p, err := SaveFailure(store, "x", "png", []byte("x"))
	require.NoError(t, err)
	assert.FileExists(t, p)
}
