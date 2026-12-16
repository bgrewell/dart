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

// Secrets returns the recorded values, longest first.
func (r *Redactor) Secrets() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.secrets...)
}

// MinFragment is the shortest piece of a secret that RedactScreen removes
// where the screen cuts it off: at its start, a secret's end left by
// text that scrolled away; at its end, a secret's start whose rest is not
// shown. A shorter piece says too little of the secret, and too often
// matches ordinary text.
const MinFragment = 4

// RedactScreen returns the screen's text, rows joined with '\n' and
// trailing empty rows dropped, with every secret replaced by
// RedactedMarker. The screen is searched as one stream of full-width
// rows, as the console lays text out, so a secret that wraps from one
// row to the next is found; the marker then stands in each row for the
// part of the secret that row held. A piece of a secret at least
// MinFragment long that the screen's edge cuts off is removed too: the
// end of a secret at the very start of the screen, and the start of one
// at its very end. A secret that holds a line break, tab or carriage
// return cannot be shown whole: give its parts instead.
func RedactScreen(s Screen, secrets []string) string {
	if s.Cols <= 0 || len(s.lines) == 0 {
		return ""
	}
	cols := s.Cols
	stream := make([]rune, 0, len(s.lines)*cols)
	for _, l := range s.lines {
		row := []rune(l)
		if len(row) > cols {
			row = row[:cols]
		}
		stream = append(stream, row...)
		for i := len(row); i < cols; i++ {
			stream = append(stream, ' ')
		}
	}
	hidden := make([]bool, len(stream))
	// The shown text, without the blank cells after its last character
	end := len(stream)
	for end > 0 && stream[end-1] == ' ' {
		end--
	}
	for _, sec := range secrets {
		want := []rune(sec)
		if len(want) == 0 || strings.ContainsAny(sec, "\n\r\t") {
			continue
		}
		for i := 0; i+len(want) <= len(stream); i++ {
			if runesAt(stream, i, want) {
				markRange(hidden, i, i+len(want))
			}
		}
		for n := len(want) - 1; n >= MinFragment; n-- {
			// The end of the secret at the start of the screen
			if runesAt(stream, 0, want[len(want)-n:]) {
				markRange(hidden, 0, n)
				break
			}
		}
		for n := len(want) - 1; n >= MinFragment; n-- {
			// The start of the secret at the end of what is shown
			if end-n >= 0 && runesAt(stream, end-n, want[:n]) {
				markRange(hidden, end-n, end)
				break
			}
		}
	}
	rows := make([]string, len(s.lines))
	for y := range s.lines {
		var b strings.Builder
		for x := 0; x < cols; x++ {
			i := y*cols + x
			switch {
			case !hidden[i]:
				b.WriteRune(stream[i])
			case x == 0 || !hidden[i-1]:
				b.WriteString(RedactedMarker)
			}
		}
		rows[y] = strings.TrimRight(b.String(), " ")
	}
	return strings.TrimRight(strings.Join(rows, "\n"), "\n")
}

func runesAt(stream []rune, at int, want []rune) bool {
	if at < 0 || at+len(want) > len(stream) {
		return false
	}
	for j, r := range want {
		if stream[at+j] != r {
			return false
		}
	}
	return true
}

func markRange(hidden []bool, from, to int) {
	for i := from; i < to; i++ {
		hidden[i] = true
	}
}
