package execution

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// The most output OutputExcerpt keeps: the last lines, then at most this
// many bytes of them.
const (
	ExcerptMaxLines = 20
	ExcerptMaxBytes = 2048
)

// TruncatedNote starts an excerpt that lost its beginning.
const TruncatedNote = "…(truncated)"

// FailureOutput returns what a failed command printed: stderr, or stdout
// when stderr is empty, trimmed, in full. r may be nil.
func FailureOutput(r *ExecutionResult) string {
	if r == nil {
		return ""
	}
	stderr, _ := r.StderrBytes() // an unreadable stream adds nothing to the message
	text := strings.TrimSpace(string(stderr))
	if text == "" {
		stdout, _ := r.StdoutBytes() // as above
		text = strings.TrimSpace(string(stdout))
	}
	return text
}

// OutputExcerpt returns FailureOutput shortened for an error message: the
// last ExcerptMaxLines lines, then at most ExcerptMaxBytes bytes, where the
// cause of a failure usually is. A shortened excerpt starts with
// TruncatedNote on its own line. Callers that redact do so on
// FailureOutput before calling Excerpt, so a value cut in two by the
// truncation is still found.
func OutputExcerpt(r *ExecutionResult) string {
	return Excerpt(FailureOutput(r))
}

// Excerpt shortens text as OutputExcerpt does.
func Excerpt(text string) string {
	text = strings.TrimSpace(text)
	truncated := false
	lines := strings.Split(text, "\n")
	if len(lines) > ExcerptMaxLines {
		lines = lines[len(lines)-ExcerptMaxLines:]
		text = strings.Join(lines, "\n")
		truncated = true
	}
	if len(text) > ExcerptMaxBytes {
		text = text[len(text)-ExcerptMaxBytes:]
		// Never start in the middle of a character
		for len(text) > 0 && !utf8.RuneStart(text[0]) {
			text = text[1:]
		}
		truncated = true
	}
	if truncated {
		return TruncatedNote + "\n" + text
	}
	return text
}

// ExitFailure is the message for a command that exited with code, followed
// by its output excerpt: on the same line when it is one line, below it
// otherwise, and "(no output)" when there is none.
func ExitFailure(code int, excerpt string) string {
	switch {
	case excerpt == "":
		return fmt.Sprintf("command failed with exit code %d (no output)", code)
	case strings.Contains(excerpt, "\n"):
		return fmt.Sprintf("command failed with exit code %d:\n%s", code, excerpt)
	default:
		return fmt.Sprintf("command failed with exit code %d: %s", code, excerpt)
	}
}
