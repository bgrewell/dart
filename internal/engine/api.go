package engine

import (
	"net/http"
	"sort"
	"unicode/utf8"
)

// MaxAPIBody is the most of a body an API exchange's record holds; a
// longer one is cut there and marked truncated.
const MaxAPIBody = 1 << 20

// APISink stores the HTTP exchanges a step makes in the run record.
type APISink interface {
	// AddAPIExchange stores ex, its credentials masked and its secrets
	// redacted, and returns its path in the record.
	AddAPIExchange(ex *APIExchange) (string, error)
}

// APIExchange is one HTTP request and its response, as the run record's
// api/ evidence holds it.
type APIExchange struct {
	Step    string     `json:"step"`
	Session string     `json:"session,omitempty"`
	Request APIRequest `json:"request"`
	// Response is nil when no response came, and Error says why.
	Response   *APIResponse `json:"response"`
	Error      string       `json:"error,omitempty"`
	DurationMS int64        `json:"duration_ms"`
}

// APIRequest is a request as it was sent.
type APIRequest struct {
	Method string `json:"method"`
	// URL is the URL as resolved: against a session's base_url, and with
	// the step's query added.
	URL     string              `json:"url"`
	Headers map[string][]string `json:"headers"`
	Body    *APIBody            `json:"body"`
}

// APIResponse is the response a request got: the last one, when
// redirects were followed.
type APIResponse struct {
	Status int `json:"status"`
	// URL is where the response came from, when redirects led away from
	// the request's URL.
	URL     string              `json:"url,omitempty"`
	Headers map[string][]string `json:"headers"`
	Body    *APIBody            `json:"body"`
}

// APIBody is a request or response body. Text holds it, up to
// MaxAPIBody bytes, when it is UTF-8 text; a binary body is not kept.
type APIBody struct {
	Text      string `json:"text,omitempty"`
	Size      int    `json:"size"`
	Truncated bool   `json:"truncated,omitempty"`
	Binary    bool   `json:"binary,omitempty"`
}

// NewAPIBody records data as a body, or returns nil for none.
func NewAPIBody(data []byte) *APIBody {
	if len(data) == 0 {
		return nil
	}
	b := &APIBody{Size: len(data)}
	kept := data
	if len(kept) > MaxAPIBody {
		kept = cutRunes(kept[:MaxAPIBody])
		b.Truncated = true
	}
	if !utf8.Valid(kept) {
		b.Binary, b.Truncated = true, false
		return b
	}
	b.Text = string(kept)
	return b
}

// APIHeaders records headers with every value, credentials masked
// (MaskHeader).
func APIHeaders(h http.Header) map[string][]string {
	out := make(map[string][]string, len(h))
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		vals := make([]string, len(h[k]))
		for i, v := range h[k] {
			vals[i] = MaskHeader(k, v)
		}
		out[k] = vals
	}
	return out
}

// cutRunes drops a character the cut split from the end of data.
func cutRunes(data []byte) []byte {
	for j := len(data) - 1; j >= 0 && j >= len(data)-utf8.UTFMax; j-- {
		if utf8.RuneStart(data[j]) {
			if !utf8.FullRune(data[j:]) {
				return data[:j]
			}
			break
		}
	}
	return data
}
