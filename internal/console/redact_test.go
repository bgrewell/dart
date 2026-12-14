package console

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestRedactor(t *testing.T) {
	tests := []struct {
		name    string
		secrets []string
		text    string
		want    string
		has     bool
	}{
		{"nothing recorded", nil, "login: hunter2", "login: hunter2", false},
		{"every occurrence", []string{"hunter2"}, "hunter2 and hunter2", "[REDACTED] and [REDACTED]", true},
		{"longest first", []string{"hunt", "hunter2"}, "pw: hunter2 / hunt", "pw: [REDACTED] / [REDACTED]", true},
		{"longest first, recorded in either order", []string{"hunter2", "hunt"}, "hunter2x", "[REDACTED]x", true},
		{"line breaks split the value", []string{"ubuntu\nhunter2\n"}, "login: ubuntu\nPassword: hunter2", "login: [REDACTED]\nPassword: [REDACTED]", true},
		{"tab splits the value", []string{"user\tpass"}, "user  pass", "[REDACTED]  [REDACTED]", true},
		{"marker not matched again", []string{"RED"}, "RED", "[REDACTED]", true},
		{"absent", []string{"hunter2"}, "login:", "login:", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &Redactor{}
			for _, s := range tt.secrets {
				r.Add(s)
			}
			if got := r.Redact(tt.text); got != tt.want {
				t.Errorf("Redact = %q, want %q", got, tt.want)
			}
			if got := r.Contains(tt.text); got != tt.has {
				t.Errorf("Contains = %v, want %v", got, tt.has)
			}
			if r.Active() != (len(tt.secrets) > 0) {
				t.Errorf("Active = %v", r.Active())
			}
		})
	}
}

func TestReportScreen(t *testing.T) {
	r := &Redactor{}
	r.Add("s3cret")
	tests := []struct {
		name string
		red  *Redactor
		text string
		want string
	}{
		{"trailing empty rows dropped", nil, "login:\n\n\n\n", "login:"},
		{"leading and inner rows kept", nil, "\nA\n\nB\n\n", "\nA\n\nB"},
		{"redacted and trimmed", r, "pw s3cret\n\n", "pw [REDACTED]"},
		{"empty", r, "\n\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ReportScreen(tt.red, tt.text); got != tt.want {
				t.Errorf("ReportScreen = %q, want %q", got, tt.want)
			}
		})
	}
}

// A guest that echoes a sensitive value must not get it into any result.
func TestRunRedactsEchoedSensitiveValue(t *testing.T) {
	const secret = "hunter2"
	echo := "Password: " + secret + "\n\n\n"
	tests := []struct {
		name   string
		check  map[string]interface{}
		reads  []fakeRead
		detail []string
	}{
		{
			name:   "wait times out",
			check:  map[string]interface{}{"wait_for_text": "Welcome", "timeout": 0.01},
			reads:  []fakeRead{{text: echo}},
			detail: []string{"last screen (vt1):\nPassword: [REDACTED]"},
		},
		{
			name:   "wait times out with a read error",
			check:  map[string]interface{}{"wait_for_text": "Welcome", "timeout": 0.01},
			reads:  []fakeRead{{text: echo}, {err: errors.New("exec said " + secret)}},
			detail: []string{"last read error: exec said [REDACTED]", "Password: [REDACTED]"},
		},
		{
			name:   "assert fails",
			check:  map[string]interface{}{"assert_text": "Welcome"},
			reads:  []fakeRead{{text: echo}},
			detail: []string{"screen (vt1):\nPassword: [REDACTED]"},
		},
		{
			name:   "assert read error",
			check:  map[string]interface{}{"assert_regex": "Welcome"},
			reads:  []fakeRead{{err: errors.New("agent: " + secret)}},
			detail: []string{"reading the screen failed: agent: [REDACTED]"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &fakeSession{screens: tt.reads}
			red := &Redactor{}
			opts := fastOpts
			opts.Redactor = red
			actions := mustParse(t, map[string]interface{}{"type": secret + "\n", "sensitive": true}, tt.check)
			res := Run(context.Background(), s, nil, actions, opts)
			if len(res) != 2 || res[1].Passed {
				t.Fatalf("results = %+v", res)
			}
			r := res[1]
			for _, text := range []string{r.Detail, r.Screen, r.Description} {
				if strings.Contains(text, secret) {
					t.Errorf("secret leaked: %q", text)
				}
			}
			for _, want := range tt.detail {
				if !strings.Contains(r.Detail, want) {
					t.Errorf("Detail = %q, want it to contain %q", r.Detail, want)
				}
			}
			if strings.HasSuffix(r.Detail, "\n") {
				t.Errorf("Detail keeps trailing empty rows: %q", r.Detail)
			}
			if !red.Active() || !red.Contains(secret) {
				t.Error("the caller's redactor should hold the typed value")
			}
		})
	}
}

// Matching uses the real screen; only what is reported is redacted.
func TestRunMatchesUnredactedScreen(t *testing.T) {
	s := &fakeSession{screens: []fakeRead{{text: "login: ubuntu"}}}
	actions := mustParse(t,
		map[string]interface{}{"type": "ubuntu", "sensitive": true},
		map[string]interface{}{"wait_for_regex": `login:\s*ubuntu`, "timeout": 0.05},
	)
	res := Run(context.Background(), s, nil, actions, fastOpts)
	if len(res) != 2 || !res[1].Passed {
		t.Fatalf("results = %+v", res)
	}
	if res[1].Screen != "login: [REDACTED]" {
		t.Errorf("Screen = %q", res[1].Screen)
	}
}

// Without sensitive values, screen text passes through, trimmed.
func TestRunPlainDetailTrimmed(t *testing.T) {
	s := &fakeSession{screens: []fakeRead{{text: "grub>\n\n\n"}}}
	res := Run(context.Background(), s, nil, mustParse(t, map[string]interface{}{"assert_text": "login:"}), fastOpts)
	want := "assert text \"login:\": not on screen\nscreen (vt1):\ngrub>"
	if res[0].Detail != want {
		t.Errorf("Detail = %q, want %q", res[0].Detail, want)
	}
}
