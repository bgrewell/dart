package engine

import (
	"encoding/json"
	"strings"

	"github.com/bgrewell/dart/internal/procedure"
)

// Observation is what an action saw: a structured record for its kind,
// and the JSON document the action produced, if any, which assertions and
// step outputs query with JSONPath.
type Observation struct {
	// Kind names the record: "cli", "http", "script", "browser" or
	// "console".
	Kind    string         `json:"kind"`
	CLI     *CLIRecord     `json:"cli,omitempty"`
	HTTP    *HTTPRecord    `json:"http,omitempty"`
	Script  *ScriptRecord  `json:"script,omitempty"`
	Browser *BrowserRecord `json:"browser,omitempty"`
	Console *ConsoleRecord `json:"console,omitempty"`
	// Claim is the outcome a script reported, or a manual step's answer
	// maps to, if any: a claim the outcome's assertions must back up.
	Claim string `json:"claimed_outcome,omitempty"`
	// Confirmation is a manual step's; its document is the same.
	Confirmation *Confirmation `json:"-"`
	// Document is the decoded JSON document, valid when HasDocument is
	// set; null is a valid document.
	Document    any  `json:"document,omitempty"`
	HasDocument bool `json:"has_document"`
	// CaptureMissed, when set, says which capture.files patterns matched
	// nothing, which fails the step's capture check.
	CaptureMissed string `json:"-"`
	// Warnings are things a person should know about the action that do
	// not fail it; each becomes a step.warning event.
	Warnings []string `json:"-"`
}

// BrowserRecord is the page a browser action left: in which session,
// at which URL, with which title, and how long the action took.
type BrowserRecord struct {
	Session    string `json:"session"`
	URL        string `json:"url"`
	Title      string `json:"title"`
	DurationMS int64  `json:"duration_ms"`
}

// ConsoleRecord is what a console action did: in which session, on
// which node, the keys it pressed or the text it typed, and how long it
// took. Text from a secret is never recorded: Secret says it was typed.
type ConsoleRecord struct {
	Session    string   `json:"session"`
	Node       string   `json:"node"`
	Keys       []string `json:"keys,omitempty"`
	Text       string   `json:"text,omitempty"`
	Secret     bool     `json:"secret,omitempty"`
	DurationMS int64    `json:"duration_ms"`
}

// CLIRecord is what a command did.
type CLIRecord struct {
	Command    string `json:"command"`
	Target     string `json:"target"`
	ExitCode   int    `json:"exit_code"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	DurationMS int64  `json:"duration_ms"`
}

// ScriptRecord is what a script step did.
type ScriptRecord struct {
	// Run is a run: script as the definition names it; Playwright a
	// playwright: script, which runs in Session, has no target and does
	// not exit.
	Run        string `json:"run,omitempty"`
	Playwright string `json:"playwright,omitempty"`
	Session    string `json:"session,omitempty"`
	Target     string `json:"target,omitempty"`
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	// StderrLog is where the record keeps what the script wrote on
	// stderr, every attempt's.
	StderrLog string `json:"stderr_log,omitempty"`
	// Attempts are the tries, in order; there is more than one only when
	// the script was retried. The step's result carries them.
	Attempts []Attempt `json:"-"`
}

// MarshalJSON writes a run: script's record as it always was, and a
// playwright: script's without the exit code it does not have.
func (r ScriptRecord) MarshalJSON() ([]byte, error) {
	type plain ScriptRecord
	if r.Playwright == "" {
		return json.Marshal(plain(r))
	}
	return json.Marshal(struct {
		plain
		ExitCode *int `json:"exit_code,omitempty"`
	}{plain: plain(r)})
}

// Attempt is one try of a script.
type Attempt struct {
	Attempt int `json:"attempt"`
	// ExitCode is nil when the script did not exit, such as when it timed
	// out.
	ExitCode   *int   `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

// MarshalJSON writes every field: error is null on a try that
// succeeded, and exit_code on one that did not exit.
func (a Attempt) MarshalJSON() ([]byte, error) {
	type wire struct {
		Attempt    int     `json:"attempt"`
		ExitCode   *int    `json:"exit_code"`
		DurationMS int64   `json:"duration_ms"`
		Error      *string `json:"error"`
	}
	w := wire{Attempt: a.Attempt, ExitCode: a.ExitCode, DurationMS: a.DurationMS}
	if a.Error != "" {
		w.Error = &a.Error
	}
	return json.Marshal(w)
}

// HTTPRecord is an HTTP exchange.
type HTTPRecord struct {
	Method string `json:"method"`
	URL    string `json:"url"`
	// Session names the session the request was sent in, if any.
	Session string            `json:"session,omitempty"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	// CookiesSet names the cookies a response in a session set, which
	// the session keeps. Their values are never recorded: assertions
	// judge a session's Set-Cookie as it was, but its record, and an
	// output's view of the response, leave it out.
	CookiesSet []string `json:"cookies_set,omitempty"`
	// Unrecorded are headers assertions judge but the record never
	// holds: a session's Set-Cookie.
	Unrecorded map[string]string `json:"-"`
	Body       string            `json:"body"`
	DurationMS int64             `json:"duration_ms"`
}

// View returns the document an output with from: reads: the action's
// JSON document when from is empty, or the named view of its result,
// such as procedure.OutputFromResponse, whose credentials are masked.
func (o *Observation) View(from string) (any, bool) { return o.viewOf(from, false) }

// JudgedView returns the document an assertion with from: judges: as
// View, but with the response's headers as they were, credentials and a
// session's Set-Cookie included. What the assertion shows of them in
// its verdict is masked with MaskText.
func (o *Observation) JudgedView(from string) (any, bool) { return o.viewOf(from, true) }

// view returns the document an output with from: reads: the action's
// JSON document when from is empty, or the named view of its result,
// whose credentials are masked, as what an output reads is recorded.
func (o *Observation) view(from string) (any, bool) { return o.viewOf(from, false) }

func (o *Observation) viewOf(from string, real bool) (any, bool) {
	if o == nil {
		return nil, false
	}
	switch from {
	case "":
		return o.Document, o.HasDocument
	case procedure.OutputFromResponse:
		if o.HTTP == nil {
			return nil, false
		}
		return o.HTTP.responseView(o.Document, o.HasDocument, real), true
	}
	return nil, false
}

// JudgedHeaders returns the response's headers as assertions judge them:
// Headers, and those the record leaves out.
func (h *HTTPRecord) JudgedHeaders() map[string]string {
	if len(h.Unrecorded) == 0 {
		return h.Headers
	}
	out := make(map[string]string, len(h.Headers)+len(h.Unrecorded))
	for k, v := range h.Headers {
		out[k] = v
	}
	for k, v := range h.Unrecorded {
		out[k] = v
	}
	return out
}

// MaskText masks, in s, the values of the response's headers that carry
// credentials, whole and cookie by cookie, as the record masks them: for
// a verdict that shows what it judged.
func (h *HTTPRecord) MaskText(s string) string {
	if h == nil {
		return s
	}
	for k, v := range h.JudgedHeaders() {
		masked := MaskHeader(k, v)
		if masked == v {
			continue
		}
		s = strings.ReplaceAll(s, v, masked)
		for _, pair := range strings.Split(v, ";") {
			if _, val, ok := strings.Cut(strings.TrimSpace(pair), "="); ok && len(val) >= 4 {
				s = strings.ReplaceAll(s, val, Masked)
			}
			if strings.EqualFold(k, "Set-Cookie") {
				break // the rest are attributes
			}
		}
	}
	return s
}

// responseView is an HTTP response as one document: its status, its
// headers by canonical name, and its body, decoded when it is JSON and
// as text otherwise. Numbers are float64, as in a decoded JSON body.
// Headers that carry credentials are masked as in the record, as what an
// output or assertion reads from the view is recorded.
func (h *HTTPRecord) responseView(doc any, hasDoc, real bool) any {
	headers := make(map[string]any, len(h.Headers))
	if real {
		for k, v := range h.JudgedHeaders() {
			headers[k] = v
		}
	} else {
		for k, v := range h.Headers {
			headers[k] = MaskHeader(k, v)
		}
	}
	body := any(h.Body)
	if hasDoc {
		body = doc
	}
	return map[string]any{"status": float64(h.Status), "headers": headers, "body": body}
}

// redacted returns a copy of o with secrets removed.
func (o *Observation) redacted(r *Redactor) *Observation {
	if o == nil {
		return nil
	}
	out := &Observation{Kind: o.Kind, HasDocument: o.HasDocument, Document: r.Value(o.Document), CaptureMissed: r.String(o.CaptureMissed), Claim: r.String(o.Claim)}
	for _, w := range o.Warnings {
		out.Warnings = append(out.Warnings, r.String(w))
	}
	if o.Confirmation != nil {
		c := *o.Confirmation
		c.Operator = r.String(c.Operator)
		c.Evidence = append([]EvidenceRecord{}, o.Confirmation.Evidence...)
		for i := range c.Evidence {
			c.Evidence[i].Path = r.String(c.Evidence[i].Path)
		}
		out.Confirmation = &c
	}
	if o.Script != nil {
		sc := *o.Script
		sc.Attempts = make([]Attempt, len(o.Script.Attempts))
		for i, a := range o.Script.Attempts {
			a.Error = r.String(a.Error)
			sc.Attempts[i] = a
		}
		out.Script = &sc
	}
	if o.CLI != nil {
		c := *o.CLI
		c.Command, c.Stdout, c.Stderr = r.String(c.Command), r.String(c.Stdout), r.String(c.Stderr)
		out.CLI = &c
	}
	if o.Browser != nil {
		b := *o.Browser
		b.URL, b.Title = r.String(b.URL), r.String(b.Title)
		out.Browser = &b
	}
	if o.Console != nil {
		c := *o.Console
		c.Text = r.String(c.Text)
		c.Keys = append([]string(nil), o.Console.Keys...)
		out.Console = &c
	}
	if o.HTTP != nil {
		h := *o.HTTP
		h.Unrecorded = nil
		h.URL, h.Body = r.String(h.URL), r.String(h.Body)
		if h.Headers != nil {
			// Credentials in headers are masked, then secrets redacted
			h.Headers = make(map[string]string, len(o.HTTP.Headers))
			for k, v := range o.HTTP.Headers {
				h.Headers[k] = r.String(MaskHeader(k, v))
			}
		}
		out.HTTP = &h
	}
	return out
}
