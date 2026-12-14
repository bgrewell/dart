package console

import (
	"slices"
	"strings"
	"sync"
)

// RedactedMarker replaces a sensitive value wherever it appears in screen
// text that is reported.
const RedactedMarker = "[REDACTED]"

// Redactor remembers the sensitive values typed during one run of an action
// list and removes them from screen text before it is reported: a guest
// that echoes what is typed shows the value on screen, and the screen text
// goes into failure messages and result files. It is safe for concurrent
// use; the zero value is ready to use.
type Redactor struct {
	mu       sync.Mutex
	secrets  []string
	replacer *strings.Replacer
}

// Add records a sensitive value. Tabs and line breaks are typed as keys
// rather than shown, so each run of text between them is recorded as well
// as the whole value.
func (r *Redactor) Add(value string) {
	parts := strings.FieldsFunc(value, func(c rune) bool { return c == '\n' || c == '\r' || c == '\t' })
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range append(parts, value) {
		if p != "" && !slices.Contains(r.secrets, p) {
			r.secrets = append(r.secrets, p)
		}
	}
	// Longest first, so a value that contains another is replaced whole
	slices.SortStableFunc(r.secrets, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, 2*len(r.secrets))
	for _, s := range r.secrets {
		pairs = append(pairs, s, RedactedMarker)
	}
	r.replacer = strings.NewReplacer(pairs...)
}

// Active reports whether any sensitive value has been recorded.
func (r *Redactor) Active() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.secrets) > 0
}

// Redact replaces every occurrence of a recorded value with RedactedMarker.
func (r *Redactor) Redact(text string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.replacer == nil {
		return text
	}
	return r.replacer.Replace(text)
}

// Contains reports whether text shows any recorded value.
func (r *Redactor) Contains(text string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.secrets {
		if strings.Contains(text, s) {
			return true
		}
	}
	return false
}

// ReportScreen prepares screen text for a message: recorded values are
// redacted and trailing empty rows dropped. r may be nil.
func ReportScreen(r *Redactor, text string) string {
	text = strings.TrimRight(text, "\n")
	if r == nil {
		return text
	}
	return r.Redact(text)
}
