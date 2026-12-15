package procedure

import (
	"fmt"
	"sort"
)

// Severity says whether an issue makes a definition invalid.
type Severity string

// The severities. Errors make a definition invalid; warnings do not.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Issue is one problem found in a definition file.
type Issue struct {
	File     string   `json:"file"`
	Pos      Position `json:"position"`
	Severity Severity `json:"severity"`
	Message  string   `json:"message"`
}

// String renders the issue as path:line:col: severity: message, leaving
// out the line and column when they are unknown.
func (i Issue) String() string {
	if i.Pos.Line == 0 {
		return fmt.Sprintf("%s: %s: %s", i.File, i.Severity, i.Message)
	}
	return fmt.Sprintf("%s:%d:%d: %s: %s", i.File, i.Pos.Line, i.Pos.Column, i.Severity, i.Message)
}

// Issues is a list of problems.
type Issues []Issue

// HasErrors reports whether any issue is an error.
func (is Issues) HasErrors() bool {
	for _, i := range is {
		if i.Severity == SeverityError {
			return true
		}
	}
	return false
}

// Count returns how many issues have severity s.
func (is Issues) Count(s Severity) int {
	n := 0
	for _, i := range is {
		if i.Severity == s {
			n++
		}
	}
	return n
}

// Merge returns is with the issues of more it does not already hold,
// such as the engine's, which repeats some of validation's.
func (is Issues) Merge(more Issues) Issues {
	seen := map[string]bool{}
	for _, i := range is {
		seen[i.String()] = true
	}
	for _, i := range more {
		if !seen[i.String()] {
			seen[i.String()] = true
			is = append(is, i)
		}
	}
	return is
}

// Sort orders the issues by file, line and column, keeping the order in
// which issues at one position were found.
func (is Issues) Sort() {
	sort.SliceStable(is, func(a, b int) bool {
		x, y := is[a], is[b]
		if x.File != y.File {
			return x.File < y.File
		}
		if x.Pos.Line != y.Pos.Line {
			return x.Pos.Line < y.Pos.Line
		}
		return x.Pos.Column < y.Pos.Column
	})
}

// reporter collects issues for one file.
type reporter struct {
	file   string
	issues *Issues
}

func (r reporter) errorf(pos Position, format string, args ...any) {
	*r.issues = append(*r.issues, Issue{File: r.file, Pos: pos, Severity: SeverityError, Message: fmt.Sprintf(format, args...)})
}

func (r reporter) warnf(pos Position, format string, args ...any) {
	*r.issues = append(*r.issues, Issue{File: r.file, Pos: pos, Severity: SeverityWarning, Message: fmt.Sprintf(format, args...)})
}
