package procedure

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Set is a group of loaded definitions, indexed by ID, that can refer to
// one another.
type Set struct {
	// Documents are sorted by path.
	Documents []*Document
	byID      map[string]*Document
}

// Procedure returns the loaded procedure with the given ID, or nil.
func (s *Set) Procedure(id string) *Procedure {
	if d := s.byID[id]; d != nil {
		return d.Procedure
	}
	return nil
}

// Suite returns the loaded suite with the given ID, or nil.
func (s *Set) Suite(id string) *Suite {
	if d := s.byID[id]; d != nil {
		return d.Suite
	}
	return nil
}

// Environment returns the loaded environment with the given ID, or nil.
func (s *Set) Environment(id string) *Environment {
	if d := s.byID[id]; d != nil {
		return d.Environment
	}
	return nil
}

// Environments returns how many environments the set holds.
func (s *Set) Environments() int {
	n := 0
	for _, d := range s.Documents {
		if d.Kind == KindEnvironment {
			n++
		}
	}
	return n
}

// Count returns how many procedures and suites the set holds.
func (s *Set) Count() (procedures, suites int) {
	for _, d := range s.Documents {
		switch d.Kind {
		case KindProcedure:
			procedures++
		case KindSuite:
			suites++
		}
	}
	return procedures, suites
}

// Check loads the paths and validates what they hold, returning every
// issue sorted by file and position.
func Check(paths []string, opts ...Option) (*Set, Issues) {
	set, issues := Load(paths)
	issues = append(issues, Validate(set, opts...)...)
	issues.Sort()
	return set, issues
}

// Load parses the definitions at paths: files, and directories searched
// recursively for *.yaml and *.yml. In a directory only files that
// declare kind procedure, suite or environment are read, hidden
// directories are skipped, and an empty file is skipped with a warning. A
// file named explicitly must be a procedure or suite.
func Load(paths []string) (*Set, Issues) {
	var issues Issues
	set := &Set{byID: map[string]*Document{}}
	// loaded records, per file read, whether it held a definition
	loaded := map[string]bool{}
	read := func(path string, explicit bool) bool {
		clean := filepath.Clean(path)
		if found, seen := loaded[clean]; seen {
			return found
		}
		d := loadFile(path, explicit, &issues)
		loaded[clean] = d != nil
		if d != nil {
			set.Documents = append(set.Documents, d)
		}
		return d != nil
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			msg := err.Error()
			if errors.Is(err, fs.ErrNotExist) {
				msg = "no such file or directory"
			}
			issues = append(issues, Issue{File: path, Severity: SeverityError, Message: msg})
			continue
		}
		if !info.IsDir() {
			read(path, true)
			continue
		}
		found := false
		errorsBefore := issues.Count(SeverityError)
		err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				issues = append(issues, Issue{File: p, Severity: SeverityError, Message: err.Error()})
				return nil
			}
			if d.IsDir() {
				if p != path && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if ext := filepath.Ext(p); ext == ".yaml" || ext == ".yml" {
				found = read(p, false) || found
			}
			return nil
		})
		if err != nil {
			issues = append(issues, Issue{File: path, Severity: SeverityError, Message: err.Error()})
		}
		// A directory whose files had errors says so already
		if !found && issues.Count(SeverityError) == errorsBefore {
			issues = append(issues, Issue{File: path, Severity: SeverityWarning, Message: "no procedures or suites found"})
		}
	}
	sort.SliceStable(set.Documents, func(i, j int) bool { return set.Documents[i].Path < set.Documents[j].Path })
	set.index(&issues)
	issues.Sort()
	return set, issues
}

// loadFile reads and parses one file, returning nil when it holds no
// definition.
func loadFile(path string, explicit bool, issues *Issues) *Document {
	r := reporter{file: path, issues: issues}
	data, err := os.ReadFile(path)
	if err != nil {
		r.errorf(Position{}, "%v", err)
		return nil
	}
	if isEmpty(data) {
		if explicit {
			r.errorf(Position{}, "the file is empty")
		} else {
			r.warnf(Position{}, "the file is empty; skipped")
		}
		return nil
	}
	kind, hasKind, versionOne := peekKind(data)
	isKind := kind == KindProcedure || kind == KindSuite || kind == KindEnvironment
	switch {
	case isKind || versionOne:
		// A definition, or one with a mistake in its kind: Parse reports it
	case explicit && validYAML(data):
		r.errorf(Position{}, "not a procedure or suite; legacy suites are checked with dart -c %s --check", path)
		return nil
	case !explicit && (hasKind || validYAML(data)):
		// Some other YAML file in a directory, such as a legacy suite, a
		// Kubernetes manifest or a compose file
		return nil
	}
	doc, found := Parse(path, data)
	*issues = append(*issues, found...)
	return doc
}

// isEmpty reports whether data holds no YAML content, only whitespace and
// comments.
func isEmpty(data []byte) bool {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return false
	}
	return len(root.Content) == 0
}

func validYAML(data []byte) bool {
	var root yaml.Node
	return yaml.Unmarshal(data, &root) == nil
}

// index records each document under its ID, reporting IDs defined twice.
func (s *Set) index(issues *Issues) {
	for _, d := range s.Documents {
		id := d.ID()
		if id == "" {
			continue
		}
		if first, dup := s.byID[id]; dup {
			fp := first.idPos()
			reporter{file: d.Path, issues: issues}.errorf(d.idPos(), "id %q is already defined in %s:%d:%d", id, first.Path, fp.Line, fp.Column)
			continue
		}
		s.byID[id] = d
	}
}
