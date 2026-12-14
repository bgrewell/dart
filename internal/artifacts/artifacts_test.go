package artifacts

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/config"
)

func TestValidateID(t *testing.T) {
	tests := []struct {
		id string
		ok bool
	}{
		{"login-screen", true},
		{"setup_hostname.v2", true},
		{"A1", true},
		{"", false},
		{"-lead", false},
		{".hidden", false},
		{"a/b", false},
		{`a\b`, false},
		{"a..b", false},
		{"has space", false},
		{"é", false},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			if err := ValidateID(tt.id); (err == nil) != tt.ok {
				t.Errorf("ValidateID(%q) = %v, want ok=%v", tt.id, err, tt.ok)
			}
		})
	}
}

func TestDirStoreLazyCreateAndSave(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	s := NewDirStore(dir)
	if s.Dir() != dir {
		t.Fatalf("Dir() = %q", s.Dir())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("directory created before any save: %v", err)
	}

	path, err := s.Save("login-screen", "png", []byte("img"))
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(dir, "login-screen.png") {
		t.Errorf("path = %q", path)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "img" {
		t.Fatalf("read back %q, %v", got, err)
	}
}

func TestDirStoreSaveErrors(t *testing.T) {
	dir := t.TempDir()
	s := NewDirStore(dir)
	if _, err := s.Save("shot", "png", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "preexisting.png"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		id, ext string
		wantErr string
		exists  bool
	}{
		{name: "duplicate", id: "shot", ext: "png", exists: true},
		{name: "already on disk", id: "preexisting", ext: "png", exists: true},
		{name: "path separator", id: "../escape", ext: "png", wantErr: "invalid artifact id"},
		{name: "bad ext", id: "x", ext: "p/ng", wantErr: "invalid artifact extension"},
		{name: "empty ext", id: "x", ext: "", wantErr: "invalid artifact extension"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := s.Save(tt.id, tt.ext, []byte("x"))
			if err == nil {
				t.Fatal("expected error")
			}
			if tt.exists != errors.Is(err, ErrExists) {
				t.Errorf("errors.Is(ErrExists) = %v for %v", !tt.exists, err)
			}
			if tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}

	// A duplicate must not have overwritten the original
	got, _ := os.ReadFile(filepath.Join(dir, "shot.png"))
	if len(got) != 0 {
		t.Errorf("duplicate save overwrote the file: %q", got)
	}
}

func TestDirStoreSameIDDifferentExt(t *testing.T) {
	s := NewDirStore(t.TempDir())
	if _, err := s.Save("x", "png", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save("x", "txt", nil); err != nil {
		t.Fatalf("different extension should not collide: %v", err)
	}
}

func TestDirStoreConcurrentDuplicate(t *testing.T) {
	s := NewDirStore(t.TempDir())
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Save("same", "png", nil); err == nil {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 1 {
		t.Fatalf("%d concurrent saves succeeded, want 1", ok)
	}
}

func TestDirStoreSub(t *testing.T) {
	root := t.TempDir()
	s := NewDirStore(filepath.Join(root, "run"))
	sub, err := s.Sub("iteration-2")
	if err != nil {
		t.Fatal(err)
	}
	if sub.Dir() != filepath.Join(root, "run", "iteration-2") {
		t.Errorf("Dir() = %q", sub.Dir())
	}
	if _, err := s.Sub("../x"); err == nil {
		t.Error("Sub accepted a path")
	}
	if _, err := sub.Save("a", "png", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save("a", "png", nil); err != nil {
		t.Fatalf("parent and sub must not share ids: %v", err)
	}
}

func TestSlugify(t *testing.T) {
	tests := map[string]string{
		"Aether OnRamp: VM console": "aether-onramp-vm-console",
		"  lead & trail  ":          "lead-trail",
		"already-slug":              "already-slug",
		"Ünïcode only":              "n-code-only",
		"!!!":                       "",
		"":                          "",
		"a__b..c":                   "a-b-c",
	}
	for in, want := range tests {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDefaultDir(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 5, 7, 0, time.FixedZone("EST", -5*3600))
	tests := []struct {
		suite, want string
	}{
		{"LXD VM Console", filepath.Join("dart-artifacts", "lxd-vm-console-20261214T140507Z")},
		{"???", filepath.Join("dart-artifacts", "suite-20261214T140507Z")},
	}
	for _, tt := range tests {
		if got := DefaultDir(tt.suite, now); got != tt.want {
			t.Errorf("DefaultDir(%q) = %q, want %q", tt.suite, got, tt.want)
		}
	}
}

func TestName(t *testing.T) {
	tests := []struct {
		base, node string
		expanded   bool
		want       string
	}{
		{"login", "vm1", false, "login"},
		{"login", "vm1", true, "login-vm1"},
		{"boot-test-failure", "vm2", true, "boot-test-failure-vm2"},
	}
	for _, tt := range tests {
		if got := Name(tt.base, tt.node, tt.expanded); got != tt.want {
			t.Errorf("Name(%q, %q, %v) = %q, want %q", tt.base, tt.node, tt.expanded, got, tt.want)
		}
	}
}

type fakeProducer []Ref

func (f fakeProducer) ArtifactRefs() []Ref { return f }

func TestCheckUnique(t *testing.T) {
	loc := func(line int) config.SourceLocation { return config.SourceLocation{File: "s.yaml", Line: line} }
	tests := []struct {
		name     string
		items    []any
		wantErr  string
		wantLine int
	}{
		{name: "empty"},
		{name: "non producers ignored", items: []any{"x", 3, nil}},
		{
			name: "distinct",
			items: []any{
				fakeProducer{{ID: "a", Owner: "step 1", Loc: loc(1)}},
				fakeProducer{{ID: "b", Owner: "test 2", Loc: loc(2)}},
			},
		},
		{
			name: "duplicate across items points at second",
			items: []any{
				fakeProducer{{ID: "a", Owner: `step "one"`, Loc: loc(1)}},
				"not a producer",
				fakeProducer{{ID: "a", Owner: `test "two"`, Loc: loc(9)}},
			},
			wantErr:  `artifact "a" in test "two" is already saved by step "one"`,
			wantLine: 9,
		},
		{
			name: "duplicate within one item",
			items: []any{
				fakeProducer{{ID: "z", Owner: "t", Loc: loc(3)}, {ID: "z", Owner: "t", Loc: loc(4)}},
			},
			wantErr:  `artifact "z"`,
			wantLine: 4,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckUnique(tt.items...)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var ce *config.ConfigError
			if !errors.As(err, &ce) {
				t.Fatalf("error = %v, want *config.ConfigError", err)
			}
			if !strings.Contains(ce.Message, tt.wantErr) || ce.Location.Line != tt.wantLine {
				t.Errorf("got %q at line %d, want %q at line %d", ce.Message, ce.Location.Line, tt.wantErr, tt.wantLine)
			}
		})
	}
}
