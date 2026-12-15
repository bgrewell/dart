// Package manual asks for the confirmation of manual steps: a person at
// a terminal, or an answers file written by an agent or automation and
// allowed by --allow-agent-confirmation.
package manual

import (
	"context"
	"errors"
	"os/user"
	"strings"
)

// Who confirmed a manual step.
const (
	ByPerson = "person"
	ByAgent  = "agent"
)

// The answers every manual step takes, beside those its answers: map to
// outcomes.
const (
	Yes = "yes"
	No  = "no"
)

// ErrNoPerson is a manual step that nobody can confirm: the run is not
// interactive and no answers file answers it.
var ErrNoPerson = errors.New("manual step needs a person; run interactively or supply --answers")

// EvidenceItem is something the step asks to be attached.
type EvidenceItem struct {
	Type     string
	Required bool
}

// Request is what a manual step asks.
type Request struct {
	StepID, Title string
	Instructions  string
	// Confirm is the question; empty means "Done?".
	Confirm  string
	Evidence []EvidenceItem
	// Answers are the answers the step maps to outcomes, as written.
	Answers []string
}

// Question is the request's question.
func (r Request) Question() string {
	if strings.TrimSpace(r.Confirm) == "" {
		return "Done?"
	}
	return strings.TrimSpace(r.Confirm)
}

// Choices are the answers the request accepts, for a prompt: yes, no and
// the mapped answers.
func (r Request) Choices() []string {
	out := []string{Yes, No}
	for _, a := range r.Answers {
		if c, _ := Canonical(a, nil); c != Yes && c != No {
			out = append(out, a)
		}
	}
	return out
}

// Evidence is an attached file: the item's type and the file's path on
// this host.
type Evidence struct {
	Type string
	Path string
}

// Response is how a manual step was confirmed.
type Response struct {
	// Answer is yes, no, or one of the request's answers as written.
	Answer      string
	Evidence    []Evidence
	Operator    string
	ConfirmedBy string
}

// Confirmer gets a manual step confirmed. It returns ErrNoPerson when
// nobody can, and ctx's error when ctx ends first.
type Confirmer interface {
	Confirm(ctx context.Context, req Request) (*Response, error)
}

// Canonical matches an answer, ignoring case and surrounding space: y
// and yes are yes, n and no are no, and a mapped answer is returned as
// written. It reports whether the answer is one the step accepts.
func Canonical(answer string, mapped []string) (string, bool) {
	a := strings.ToLower(strings.TrimSpace(answer))
	for _, m := range mapped {
		if strings.ToLower(strings.TrimSpace(m)) == a {
			return m, true
		}
	}
	switch a {
	case "y", Yes:
		return Yes, true
	case "n", No:
		return No, true
	}
	return answer, false
}

// CurrentUser is the name of the user DART runs as, the operator when
// --operator does not name one.
func CurrentUser() string {
	u, err := user.Current()
	if err != nil || u.Username == "" {
		return "unknown"
	}
	return u.Username
}
