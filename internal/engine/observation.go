package engine

import (
	"encoding/json"

	"github.com/bgrewell/dart/internal/procedure"
)

// Observation is what an action saw: a structured record for its kind,
// and the JSON document the action produced, if any, which assertions and
// step outputs query with JSONPath.
type Observation struct {
	// Kind names the record: "cli", "http" or "script".
	Kind   string        `json:"kind"`
	CLI    *CLIRecord    `json:"cli,omitempty"`
	HTTP   *HTTPRecord   `json:"http,omitempty"`
	Script *ScriptRecord `json:"script,omitempty"`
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
	// Run is the script as the definition names it.
	Run        string `json:"run"`
	Target     string `json:"target"`
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	// StderrLog is where the record keeps what the script wrote on
	// stderr, every attempt's.
	StderrLog string `json:"stderr_log,omitempty"`
	// Attempts are the tries, in order; there is more than one only when
	// the script was retried. The step's result carries them.
	Attempts []Attempt `json:"-"`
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
	// the session keeps. Their values are never recorded, and a session's
	// response headers leave Set-Cookie out.
	CookiesSet []string `json:"cookies_set,omitempty"`
	Body       string   `json:"body"`
	DurationMS int64    `json:"duration_ms"`
}

// View returns the document an output or assertion with from: reads:
// the action's JSON document when from is empty, or the named view of
// its result, such as procedure.OutputFromResponse.
func (o *Observation) View(from string) (any, bool) { return o.view(from) }

// view returns the document an output with from: reads: the action's
// JSON document when from is empty, or the named view of its result.
func (o *Observation) view(from string) (any, bool) {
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
		return o.HTTP.responseView(o.Document, o.HasDocument), true
	}
	return nil, false
}

// responseView is an HTTP response as one document: its status, its
// headers by canonical name, and its body, decoded when it is JSON and
// as text otherwise. Numbers are float64, as in a decoded JSON body.
// Headers that carry credentials are masked as in the record, as what an
// output or assertion reads from the view is recorded.
func (h *HTTPRecord) responseView(doc any, hasDoc bool) any {
	headers := make(map[string]any, len(h.Headers))
	for k, v := range h.Headers {
		headers[k] = MaskHeader(k, v)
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
	if o.HTTP != nil {
		h := *o.HTTP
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
