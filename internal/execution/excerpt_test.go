package execution

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func result(code int, stdout, stderr string) *ExecutionResult {
	return &ExecutionResult{ExitCode: code, Stdout: strings.NewReader(stdout), Stderr: strings.NewReader(stderr)}
}

func numbered(n int) string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i+1)
	}
	return strings.Join(lines, "\n")
}

func TestOutputExcerpt(t *testing.T) {
	long := strings.Repeat("x", 3000)
	tests := []struct {
		name   string
		result *ExecutionResult
		want   string
	}{
		{"nil result", nil, ""},
		{"empty output", result(1, "", ""), ""},
		{"whitespace only", result(1, " \n", "\n\t"), ""},
		{"stderr only", result(1, "", "  boom\n"), "boom"},
		{"stdout only", result(1, "out-only\n", ""), "out-only"},
		{"stderr wins over stdout", result(1, "out", "err"), "err"},
		{"blank stderr falls back to stdout", result(1, "out", "   \n"), "out"},
		{"exactly the line limit", result(1, "", numbered(20)), numbered(20)},
		{"long output keeps the last 20 lines", result(1, "", numbered(25)),
			TruncatedNote + "\n" + strings.Join(strings.Split(numbered(25), "\n")[5:], "\n")},
		{"one long line keeps the last 2 KB", result(1, long, ""), TruncatedNote + "\n" + long[:2048]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, OutputExcerpt(tt.result))
		})
	}
}

func TestExcerptCutsOnCharacterBoundary(t *testing.T) {
	// 2049 bytes: a leading 'a' then 1024 two-byte characters; the cut at
	// 2048 bytes from the end lands inside nothing, one byte more would split
	// a character
	text := "a" + strings.Repeat("é", 1024)
	got := Excerpt(text + "b")
	assert.True(t, strings.HasPrefix(got, TruncatedNote+"\n"))
	body := strings.TrimPrefix(got, TruncatedNote+"\n")
	assert.LessOrEqual(t, len(body), ExcerptMaxBytes)
	assert.True(t, strings.HasSuffix(body, "éb"))
	assert.Equal(t, "é", string([]rune(body)[0]), "starts on a whole character")
}

func TestExitFailure(t *testing.T) {
	tests := []struct {
		name    string
		excerpt string
		want    string
	}{
		{"no output", "", "command failed with exit code 3 (no output)"},
		{"one line", "permission denied", "command failed with exit code 3: permission denied"},
		{"several lines", "a\nb", "command failed with exit code 3:\na\nb"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ExitFailure(3, tt.excerpt))
		})
	}
}
