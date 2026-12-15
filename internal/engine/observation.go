package engine

// Observation is what an action saw: a structured record for its kind,
// and the JSON document the action produced, if any, which assertions and
// step outputs query with JSONPath.
type Observation struct {
	// Kind names the record: "cli" or "http".
	Kind string      `json:"kind"`
	CLI  *CLIRecord  `json:"cli,omitempty"`
	HTTP *HTTPRecord `json:"http,omitempty"`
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

// HTTPRecord is an HTTP exchange.
type HTTPRecord struct {
	Method     string            `json:"method"`
	URL        string            `json:"url"`
	Status     int               `json:"status"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       string            `json:"body"`
	DurationMS int64             `json:"duration_ms"`
}

// redacted returns a copy of o with secrets removed.
func (o *Observation) redacted(r *Redactor) *Observation {
	if o == nil {
		return nil
	}
	out := &Observation{Kind: o.Kind, HasDocument: o.HasDocument, Document: r.Value(o.Document), CaptureMissed: r.String(o.CaptureMissed)}
	if o.CLI != nil {
		c := *o.CLI
		c.Command, c.Stdout, c.Stderr = r.String(c.Command), r.String(c.Stdout), r.String(c.Stderr)
		out.CLI = &c
	}
	if o.HTTP != nil {
		h := *o.HTTP
		h.URL, h.Body = r.String(h.URL), r.String(h.Body)
		if h.Headers != nil {
			h.Headers = make(map[string]string, len(o.HTTP.Headers))
			for k, v := range o.HTTP.Headers {
				h.Headers[k] = r.String(v)
			}
		}
		out.HTTP = &h
	}
	return out
}
