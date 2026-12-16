package engine

import (
	"encoding/json"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// RedactedMarker replaces a secret value wherever it would be reported.
const RedactedMarker = "***"

// Redactor remembers the secret values of one run and removes them from
// everything the run reports: console output, results, errors and
// observations. It is safe for concurrent use; the zero value is ready, and
// a nil Redactor redacts nothing.
type Redactor struct {
	mu       sync.Mutex
	values   []string
	replacer *strings.Replacer
}

// Add records a secret value, with the forms it takes inside a URL or a
// JSON string, as errors and responses echo those. Empty values are
// ignored, as redacting them would mean nothing.
func (r *Redactor) Add(value string) {
	if r == nil || value == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, form := range forms(value) {
		r.add(form)
	}
}

// forms returns value and its percent-encoded and JSON-escaped forms.
func forms(value string) []string {
	out := []string{value, url.QueryEscape(value), url.PathEscape(value)}
	if data, err := json.Marshal(value); err == nil {
		out = append(out, string(data[1:len(data)-1]))
	}
	// HTML-safe escaping aside, as Go's encoder applies it by default
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err == nil {
		s := strings.TrimSpace(b.String())
		out = append(out, s[1:len(s)-1])
	}
	return out
}

func (r *Redactor) add(value string) {
	for _, v := range r.values {
		if v == value {
			return
		}
	}
	r.values = append(r.values, value)
	// Longest first, so a secret that contains another is replaced whole
	sort.SliceStable(r.values, func(i, j int) bool { return len(r.values[i]) > len(r.values[j]) })
	pairs := make([]string, 0, 2*len(r.values))
	for _, v := range r.values {
		pairs = append(pairs, v, RedactedMarker)
	}
	r.replacer = strings.NewReplacer(pairs...)
}

// Values returns the recorded values, longest first, with their encoded
// forms.
func (r *Redactor) Values() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.values...)
}

// Len returns how many values, counting each form of a secret, are
// redacted.
func (r *Redactor) Len() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.values)
}

// String returns s with every recorded value replaced by RedactedMarker.
func (r *Redactor) String(s string) string {
	if r == nil {
		return s
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.replacer == nil {
		return s
	}
	return r.replacer.Replace(s)
}

// Value returns a copy of v with every string in it redacted, through maps
// and slices.
func (r *Redactor) Value(v any) any {
	switch t := v.(type) {
	case string:
		return r.String(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[r.String(k)] = r.Value(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = r.Value(val)
		}
		return out
	}
	return v
}
