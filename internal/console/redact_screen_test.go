package console

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// screenOf lays text out as a console would: cols wide, wrapping, and
// rows lines high; lines are padded or cut to fill it.
func screenOf(cols int, rows ...string) Screen {
	s := Screen{Rows: len(rows), Cols: cols}
	for _, r := range rows {
		s.lines = append(s.lines, strings.TrimRight(r, " "))
	}
	return s
}

// wrapped lays one long line across rows of width cols.
func wrapped(cols int, text string) []string {
	var out []string
	for len(text) > cols {
		out = append(out, text[:cols])
		text = text[cols:]
	}
	return append(out, text)
}

func TestRedactScreen(t *testing.T) {
	const secret = "hunter2-Sw0rdf1sh"
	long := strings.Repeat("x", 150) + "pw=" + secret + " ok" // the secret wraps at 160
	full := strings.Repeat("S", 160)
	tests := []struct {
		name    string
		screen  Screen
		secrets []string
		want    string
	}{
		{
			name:    "on one row",
			screen:  screenOf(160, "login: ada", "Password: "+secret, ""),
			secrets: []string{secret},
			want:    "login: ada\nPassword: [REDACTED]",
		},
		{
			name:    "wrapping across rows",
			screen:  screenOf(160, wrapped(160, long)...),
			secrets: []string{secret},
			want:    strings.Repeat("x", 150) + "pw=[REDACTED]\n[REDACTED] ok",
		},
		{
			name:    "exactly a row long",
			screen:  screenOf(160, "before", full, "after"),
			secrets: []string{full},
			want:    "before\n[REDACTED]\nafter",
		},
		{
			name:    "a row long, wrapping from the middle of one",
			screen:  screenOf(160, wrapped(160, strings.Repeat("a", 80)+full+"b")...),
			secrets: []string{full},
			want:    strings.Repeat("a", 80) + "[REDACTED]\n[REDACTED]b",
		},
		{
			name:    "its end at the top, the rest scrolled off",
			screen:  screenOf(20, "Sw0rdf1sh and more", "next"),
			secrets: []string{secret},
			want:    "[REDACTED] and more\nnext",
		},
		{
			name:    "its start at the bottom, the rest not shown",
			screen:  screenOf(20, "first", "typing hunter2-S", ""),
			secrets: []string{secret},
			want:    "first\ntyping [REDACTED]",
		},
		{
			name:    "a cut-off piece shorter than the minimum stays",
			screen:  screenOf(20, "ish at the top", "ends with hun"),
			secrets: []string{secret},
			want:    "ish at the top\nends with hun",
		},
		{
			name:    "a piece in the middle is not a cut-off one",
			screen:  screenOf(20, "x hunter2 x", "y"),
			secrets: []string{secret},
			want:    "x hunter2 x\ny",
		},
		{
			name:    "several secrets, the longer first",
			screen:  screenOf(30, "pin 1234 and pin 12345678"),
			secrets: []string{"12345678", "1234"},
			want:    "pin [REDACTED] and pin [REDACTED]",
		},
		{
			name:    "no secrets",
			screen:  screenOf(10, "plain", "", ""),
			secrets: nil,
			want:    "plain",
		},
		{
			name:    "a secret with a line break is ignored: its parts are given",
			screen:  screenOf(10, "a", "b"),
			secrets: []string{"a\nb"},
			want:    "a\nb",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := RedactScreen(tt.screen, tt.secrets)
			assert.Equal(t, tt.want, got)
			for _, s := range tt.secrets {
				if !strings.ContainsAny(s, "\n") && len(s) >= MinFragment && tt.name != "a cut-off piece shorter than the minimum stays" && tt.name != "a piece in the middle is not a cut-off one" {
					assert.NotContains(t, strings.ReplaceAll(got, "\n", ""), s)
				}
			}
		})
	}
	assert.Empty(t, RedactScreen(Screen{}, []string{secret}))
}

func TestRedactorSecrets(t *testing.T) {
	r := &Redactor{}
	r.Add("ab\ncdef")
	assert.Equal(t, []string{"ab\ncdef", "cdef", "ab"}, r.Secrets())
}
