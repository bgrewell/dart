package manual

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/procedure"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCanonical(t *testing.T) {
	mapped := []string{"no", "Partly", "rebooted"}
	tests := []struct {
		in, want string
		ok       bool
	}{
		{"yes", Yes, true}, {"Y", Yes, true}, {" YES ", Yes, true},
		{"n", No, true}, {"No", "no", true}, {"NO", "no", true},
		{"partly", "Partly", true}, {"REBOOTED", "rebooted", true},
		{"maybe", "maybe", false}, {"", "", false}, {"yess", "yess", false},
	}
	for _, tt := range tests {
		got, ok := Canonical(tt.in, mapped)
		assert.Equal(t, tt.ok, ok, tt.in)
		assert.Equal(t, tt.want, got, tt.in)
	}
}

func TestRequestQuestionAndChoices(t *testing.T) {
	assert.Equal(t, "Done?", Request{}.Question())
	assert.Equal(t, "Did it boot?", Request{Confirm: " Did it boot? "}.Question())
	assert.Equal(t, []string{"yes", "no"}, Request{Answers: []string{"no"}}.Choices())
	assert.Equal(t, []string{"yes", "no", "partly"}, Request{Answers: []string{"partly", "No"}}.Choices())
}

func writeTemp(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	return p
}

func TestTerminalConfirm(t *testing.T) {
	dir := t.TempDir()
	photo := writeTemp(t, dir, "photo.jpg", "jpeg")
	log := writeTemp(t, dir, "log.txt", "log")
	req := Request{
		StepID: "boot", Title: "Boot it",
		Instructions: "Power on the server and pick the USB device in the boot menu, then wait for the installer to load its first screen.\n\nSecond paragraph.",
		Confirm:      "Did the installer start?",
		Evidence:     []EvidenceItem{{Type: "photo", Required: true}, {Type: "log"}},
		Answers:      []string{"no"},
	}
	input := strings.Join([]string{
		"", // a required item cannot be skipped
		filepath.Join(dir, "missing.jpg"),
		dir, // a directory is not a file
		photo,
		"", // the optional log is skipped
		"perhaps",
		"Y",
	}, "\n") + "\n"
	var out strings.Builder
	res, err := NewTerminal(strings.NewReader(input), &out, "ada").Confirm(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, &Response{Answer: Yes, Evidence: []Evidence{{Type: "photo", Path: photo}}, Operator: "ada", ConfirmedBy: ByPerson}, res)
	text := out.String()
	assert.Contains(t, text, "Manual step boot: Boot it")
	assert.Contains(t, text, "    Power on the server and pick the USB device in the boot menu, then wait for\n    the installer to load its first screen.\n    \n    Second paragraph.\n")
	assert.Equal(t, 1, strings.Count(text, "This evidence is required."))
	assert.Equal(t, 1, strings.Count(text, "cannot read "+filepath.Join(dir, "missing.jpg")+": no such file or directory"))
	assert.Equal(t, 1, strings.Count(text, dir+" is not a regular file"))
	assert.Equal(t, 4, strings.Count(text, "Evidence 1 of 2, photo (required), file path: "), "asked until it got a file")
	assert.Contains(t, text, "Evidence 2 of 2, log (optional; leave blank to skip), file path: ")
	assert.Contains(t, text, "Did the installer start? [yes/no] ")
	assert.Contains(t, text, "Answer yes or no.")

	// The log is given, and the answer is a mapped one
	res, err = NewTerminal(strings.NewReader(photo+"\n"+log+"\nNO\n"), io.Discard, "ada").Confirm(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "no", res.Answer)
	assert.Len(t, res.Evidence, 2)

	// No confirm: the plain question
	out.Reset()
	_, err = NewTerminal(strings.NewReader("yes\n"), &out, "ada").Confirm(context.Background(), Request{StepID: "s", Instructions: "x"})
	require.NoError(t, err)
	assert.Contains(t, out.String(), "Done? [yes/no] ")
}

func TestTerminalRedactsWhatItShows(t *testing.T) {
	var out strings.Builder
	redact := func(s string) string { return strings.ReplaceAll(s, "hunter2", "***") }
	_, err := NewTerminal(strings.NewReader("y\n"), &out, "ada", WithRedaction(redact)).Confirm(context.Background(),
		Request{StepID: "s", Title: "Log in as hunter2", Instructions: "Use the password hunter2.", Confirm: "Logged in with hunter2?"})
	require.NoError(t, err)
	assert.NotContains(t, out.String(), "hunter2")
}

func TestTerminalStopsWithItsContext(t *testing.T) {
	r, w := io.Pipe()
	defer func() { _ = w.Close() }()
	term := NewTerminal(r, io.Discard, "ada")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := term.Confirm(ctx, Request{StepID: "s", Instructions: "x"})
	assert.ErrorIs(t, err, context.DeadlineExceeded)

	// Input typed after the abandoned prompt is not lost
	go func() { _, _ = io.WriteString(w, "yes\n") }()
	res, err := term.Confirm(context.Background(), Request{StepID: "t", Instructions: "x"})
	require.NoError(t, err)
	assert.Equal(t, Yes, res.Answer)

	_, err = NewTerminal(strings.NewReader(""), io.Discard, "ada").Confirm(context.Background(), Request{StepID: "s"})
	assert.EqualError(t, err, "the input ended before the step was confirmed")
}

func manualProcedure() *procedure.Procedure {
	return &procedure.Procedure{ID: "p", Steps: []*procedure.Step{
		{ID: "boot", Title: "Boot", Manual: &procedure.Manual{Instructions: "x",
			Evidence: []procedure.Evidence{{Type: "photo", Required: true}, {Type: "log"}},
			Answers:  []procedure.Answer{{Answer: "no", Outcome: procedure.Ref{Value: "failed"}}}}},
		{ID: "cmd", Title: "Cmd", Action: &procedure.Call{Type: "cli.exec"}},
	}, Outcomes: []*procedure.Outcome{{Name: "failed", Then: []*procedure.Step{
		{ID: "power", Title: "Power", Manual: &procedure.Manual{Instructions: "y"}},
	}}}}
}

func TestAnswersFile(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "photo.jpg", "jpeg")
	f := writeTemp(t, dir, "answers.yaml", `boot:
  answer: "NO"
  evidence: [photo.jpg]
  operator: release-bot
power: { answer: y }
`)
	a, err := LoadAnswers(f)
	require.NoError(t, err)
	assert.Empty(t, a.Check(manualProcedure()))
	a.Operator = "ada"

	res, err := a.Confirm(context.Background(), RequestFor(manualProcedure().Steps[0]))
	require.NoError(t, err)
	assert.Equal(t, &Response{Answer: "no", Evidence: []Evidence{{Type: "photo", Path: filepath.Join(dir, "photo.jpg")}}, Operator: "release-bot", ConfirmedBy: ByAgent}, res)
	res, err = a.Confirm(context.Background(), RequestFor(manualProcedure().Outcomes[0].Then[0]))
	require.NoError(t, err)
	assert.Equal(t, "ada", res.Operator, "the default operator")

	// A step the file does not answer goes to the fallback, or nobody
	_, err = a.Confirm(context.Background(), Request{StepID: "other"})
	assert.ErrorIs(t, err, ErrNoPerson)
	a.Fallback = NewTerminal(strings.NewReader("yes\n"), io.Discard, "ada")
	res, err = a.Confirm(context.Background(), Request{StepID: "other"})
	require.NoError(t, err)
	assert.Equal(t, ByPerson, res.ConfirmedBy)
}

func TestAnswersFileProblems(t *testing.T) {
	dir := t.TempDir()
	writeTemp(t, dir, "photo.jpg", "jpeg")
	tests := []struct {
		name, body string
		want       []string
		loadErr    string
	}{
		{name: "empty", body: ""},
		{name: "unknown key", body: "boot: { answer: yes, evidense: [] }", loadErr: "field evidense not found"},
		{name: "not a mapping", body: "- boot", loadErr: "cannot unmarshal"},
		{
			name: "every problem at once",
			body: `boot: { answer: maybe, evidence: ["", "missing.log", "extra"] }
cmd: { answer: yes }
nothing: { answer: yes }
`,
			want: []string{
				`the answers file answers step "boot" with "maybe", which it does not accept: answer yes or no`,
				`the answers file gives step "boot" 3 evidence files, but it asks for 2`,
				`the answers file gives step "boot" no file for its required evidence 1 (photo)`,
				`the answers file's evidence for step "boot": cannot read ` + filepath.Join(dir, "missing.log") + `: no such file or directory`,
				`the answers file answers step "cmd", which is not a manual step of p`,
				`the answers file answers step "nothing", which is not a manual step of p`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, err := LoadAnswers(writeTemp(t, dir, "a.yaml", tt.body))
			if tt.loadErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.loadErr)
				return
			}
			require.NoError(t, err)
			var got []string
			for _, e := range a.Check(manualProcedure()) {
				got = append(got, e.Error())
			}
			assert.Equal(t, tt.want, got)
		})
	}
	_, err := LoadAnswers(filepath.Join(dir, "nope.yaml"))
	assert.ErrorContains(t, err, "reading the answers file")
}
