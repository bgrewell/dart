package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"sort"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/procedure"
)

// maxBody is the most of a response body http.request reads.
const maxBody = 16 << 20

var methods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}

// httpRequest is the http.request action. In Phase 1 requests go from the
// DART host; sending them from a target node comes later. Any status is a
// response: a step that cares about the status asserts http.status.
func httpRequest(transport http.RoundTripper) engine.Action {
	return engine.Action{
		Name:        "http.request",
		Description: "Send an HTTP request from the DART host and observe the response. Its JSON document is the response body, when the body is JSON.",
		Observes:    "http",
		Session:     procedure.SessionTypeHTTP,
		Params: []engine.Param{
			{Name: "url", Type: engine.ParamString, Required: true, Description: "The URL; in a session with a base_url, it can be relative to it."},
			{Name: "session", Type: engine.ParamString, Description: "The http session to send the request in, which keeps cookies from one step to the next. Without one, the request has a client and no cookies of its own."},
			{Name: "method", Type: engine.ParamString, Description: "GET (default), HEAD, POST, PUT, PATCH, DELETE or OPTIONS."},
			{Name: "headers", Type: engine.ParamStringMap, Description: "Request headers."},
			{Name: "body", Type: engine.ParamBody, Description: "A string, or a mapping or list sent as JSON."},
			{Name: "form", Type: engine.ParamStringMap, Description: "Form fields, sent URL-encoded as application/x-www-form-urlencoded; instead of body."},
			{Name: "query", Type: engine.ParamStringMap, Description: "Query parameters, URL-encoded and added to the URL's own; one given here replaces one of the same name there."},
			{Name: "follow_redirects", Type: engine.ParamBool, Description: "Follow redirects (default true); false observes the redirect response itself."},
			{Name: "timeout", Type: engine.ParamDuration, Description: "How long to wait for the response (default 30s)."},
			{Name: "insecure_tls", Type: engine.ParamBool, Description: "Accept any TLS certificate (default false)."},
		},
		Check: func(p engine.Params) []engine.Problem {
			if m, ok := p["method"].(string); ok && !strings.Contains(m, "{{") && !validMethod(m) {
				return []engine.Problem{{Param: "method", Message: fmt.Sprintf("method %q is not one of %s", m, strings.Join(methods, ", "))}}
			}
			return nil
		},
		Exclusive: [][]string{{"body", "form"}},
		Run: func(ctx context.Context, step engine.StepContext, p engine.Params) (*engine.Observation, error) {
			obs, err := doRequest(ctx, step, transport, p)
			return captureOnHost(step, obs, err)
		},
	}
}

// captureOnHost collects an http.request step's capture.files matches,
// which are looked for on this host, where the request was sent from.
func captureOnHost(step engine.StepContext, obs *engine.Observation, err error) (*engine.Observation, error) {
	if len(step.Capture) == 0 {
		return obs, err
	}
	files, openErr := openFiles(step, nil, LocalTarget, true)
	if openErr != nil {
		return obs, errors.Join(err, openErr)
	}
	missed, collectErr := files.finish()
	if obs != nil {
		obs.CaptureMissed = missed
	}
	return obs, errors.Join(err, collectErr)
}

// stepHTTPSession returns the step's http session called name.
func stepHTTPSession(ctx context.Context, step engine.StepContext, name string) (*httpSession, error) {
	if step.Session == nil {
		return nil, fmt.Errorf("session %q: this run has no sessions", name)
	}
	s, err := step.Session(ctx, name)
	if err != nil {
		return nil, err
	}
	hs, ok := s.(*httpSession)
	if !ok {
		return nil, fmt.Errorf("session %q is not an http session: http.request runs only in an http session", name)
	}
	return hs, nil
}

// cookieNames returns the names of the cookies a response sets, sorted
// and once each, and nil when it sets none.
func cookieNames(resp *http.Response) []string {
	seen := map[string]bool{}
	var names []string
	for _, c := range resp.Cookies() {
		if !seen[c.Name] {
			seen[c.Name] = true
			names = append(names, c.Name)
		}
	}
	sort.Strings(names)
	return names
}

// exchange records a request and the response it got, if any, for the
// run record's api/ evidence.
func exchange(stepID, session string, req *http.Request, sent []byte, resp *http.Response, data []byte, ms int64, err error) *engine.APIExchange {
	ex := &engine.APIExchange{Step: stepID, Session: session, DurationMS: ms,
		Request: engine.APIRequest{Method: req.Method, URL: req.URL.String(), Headers: engine.APIHeaders(req.Header), Body: engine.NewAPIBody(sent)}}
	if err != nil {
		ex.Error = err.Error()
	}
	if resp != nil {
		ex.Response = &engine.APIResponse{Status: resp.StatusCode, Headers: engine.APIHeaders(resp.Header), Body: engine.NewAPIBody(data)}
		if resp.Request != nil && resp.Request.URL.String() != ex.Request.URL {
			ex.Response.URL = resp.Request.URL.String()
		}
	}
	return ex
}

// addQuery adds the query parameter's values to raw's query. Without
// one, raw is returned as it is.
func addQuery(raw string, p engine.Params) (string, error) {
	if !p.Has("query") {
		return raw, nil
	}
	query, err := p.StringMap("query")
	if err != nil {
		return "", err
	}
	u, err := neturl.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("url %q: %v", raw, err)
	}
	q := u.Query()
	for k, v := range query {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func validMethod(m string) bool {
	for _, v := range methods {
		if strings.EqualFold(v, m) {
			return true
		}
	}
	return false
}

func doRequest(ctx context.Context, step engine.StepContext, transport http.RoundTripper, p engine.Params) (*engine.Observation, error) {
	url, err := p.String("url", "")
	if err != nil {
		return nil, err
	}
	name, err := p.String("session", "")
	if err != nil {
		return nil, err
	}
	var sess *httpSession
	if name != "" {
		if sess, err = stepHTTPSession(ctx, step, name); err != nil {
			return nil, err
		}
		if url, err = sess.resolve(name, url); err != nil {
			return nil, err
		}
	}
	method, err := p.String("method", "GET")
	if err != nil {
		return nil, err
	}
	method = strings.ToUpper(method)
	headers, err := p.StringMap("headers")
	if err != nil {
		return nil, err
	}
	defaultTimeout, defaultInsecure := 30*time.Second, false
	if sess != nil {
		if sess.timeout > 0 {
			defaultTimeout = sess.timeout
		}
		defaultInsecure = sess.insecure
		// The session's headers, which the step's own override
		merged := make(map[string]string, len(sess.headers)+len(headers))
		for k, v := range sess.headers {
			merged[http.CanonicalHeaderKey(k)] = v
		}
		for k, v := range headers {
			merged[http.CanonicalHeaderKey(k)] = v
		}
		headers = merged
	}
	timeout, err := p.Duration("timeout", defaultTimeout)
	if err != nil {
		return nil, err
	}
	insecure, err := p.Bool("insecure_tls", defaultInsecure)
	if err != nil {
		return nil, err
	}
	if url, err = addQuery(url, p); err != nil {
		return nil, err
	}
	follow, err := p.Bool("follow_redirects", true)
	if err != nil {
		return nil, err
	}
	var body io.Reader
	// sent is the body as sent, for the exchange's evidence
	var sent []byte
	isJSON, isForm := false, false
	if p.Has("form") {
		if p.Has("body") {
			return nil, errors.New("give body or form, not both")
		}
		form, err := p.StringMap("form")
		if err != nil {
			return nil, err
		}
		values := neturl.Values{}
		for k, v := range form {
			values.Set(k, v)
		}
		sent = []byte(values.Encode())
		body, isForm = bytes.NewReader(sent), true
	}
	if raw, ok := p["body"]; ok && raw != nil {
		switch b := raw.(type) {
		case string:
			sent = []byte(b)
			body = strings.NewReader(b)
		default:
			data, err := json.Marshal(b)
			if err != nil {
				return nil, fmt.Errorf("encoding the body as JSON: %w", err)
			}
			sent = data
			body, isJSON = bytes.NewReader(data), true
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	switch {
	case isJSON:
		req.Header.Set("Content-Type", "application/json")
	case isForm:
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Transport: transport}
	switch {
	case sess != nil:
		if client, err = sess.client(insecure); err != nil {
			return nil, fmt.Errorf("session %q: %w", name, err)
		}
	case transport == nil:
		client.Transport = newTransport(insecure)
	}
	if !follow {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}

	obs := &engine.Observation{Kind: "http", HTTP: &engine.HTTPRecord{Method: method, URL: url, Session: name}}
	start := time.Now()
	resp, err := client.Do(req)
	var data []byte
	if err == nil {
		defer func() { _ = resp.Body.Close() }() // nothing to do about a failed close of a read body
		data, err = io.ReadAll(io.LimitReader(resp.Body, maxBody))
		if err != nil {
			err = fmt.Errorf("reading the response: %w", err)
		}
	}
	obs.HTTP.DurationMS = time.Since(start).Milliseconds()
	if step.API != nil {
		ex := exchange(step.StepID, name, req, sent, resp, data, obs.HTTP.DurationMS, err)
		if _, apiErr := step.API.AddAPIExchange(ex); apiErr != nil {
			err = errors.Join(err, fmt.Errorf("recording the exchange: %w", apiErr))
		}
	}
	if err != nil {
		return obs, err
	}
	obs.HTTP.Status = resp.StatusCode
	obs.HTTP.Body = string(data)
	obs.HTTP.Headers = map[string]string{}
	keys := make([]string, 0, len(resp.Header))
	for k := range resp.Header {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if sess != nil && k == "Set-Cookie" {
			// A session keeps its cookies: assertions judge Set-Cookie as
			// it was, and the record names the cookies only
			obs.HTTP.Unrecorded = map[string]string{k: resp.Header.Get(k)}
			continue
		}
		obs.HTTP.Headers[k] = resp.Header.Get(k)
	}
	if sess != nil {
		obs.HTTP.CookiesSet = cookieNames(resp)
	}
	var doc any
	if json.Unmarshal(data, &doc) == nil {
		obs.Document, obs.HasDocument = doc, true
	}
	return obs, nil
}
