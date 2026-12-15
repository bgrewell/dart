package actions

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/engine"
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
		Params: []engine.Param{
			{Name: "url", Type: engine.ParamString, Required: true, Description: "The URL."},
			{Name: "method", Type: engine.ParamString, Description: "GET (default), HEAD, POST, PUT, PATCH, DELETE or OPTIONS."},
			{Name: "headers", Type: engine.ParamStringMap, Description: "Request headers."},
			{Name: "body", Type: engine.ParamBody, Description: "A string, or a mapping or list sent as JSON."},
			{Name: "timeout", Type: engine.ParamDuration, Description: "How long to wait for the response (default 30s)."},
			{Name: "insecure_tls", Type: engine.ParamBool, Description: "Accept any TLS certificate (default false)."},
		},
		Check: func(p engine.Params) []engine.Problem {
			if m, ok := p["method"].(string); ok && !strings.Contains(m, "{{") && !validMethod(m) {
				return []engine.Problem{{Param: "method", Message: fmt.Sprintf("method %q is not one of %s", m, strings.Join(methods, ", "))}}
			}
			return nil
		},
		Run: func(ctx context.Context, step engine.StepContext, p engine.Params) (*engine.Observation, error) {
			obs, err := doRequest(ctx, transport, p)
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

func validMethod(m string) bool {
	for _, v := range methods {
		if strings.EqualFold(v, m) {
			return true
		}
	}
	return false
}

func doRequest(ctx context.Context, transport http.RoundTripper, p engine.Params) (*engine.Observation, error) {
	url, err := p.String("url", "")
	if err != nil {
		return nil, err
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
	timeout, err := p.Duration("timeout", 30*time.Second)
	if err != nil {
		return nil, err
	}
	insecure, err := p.Bool("insecure_tls", false)
	if err != nil {
		return nil, err
	}
	var body io.Reader
	isJSON := false
	if raw, ok := p["body"]; ok && raw != nil {
		switch b := raw.(type) {
		case string:
			body = strings.NewReader(b)
		default:
			data, err := json.Marshal(b)
			if err != nil {
				return nil, fmt.Errorf("encoding the body as JSON: %w", err)
			}
			body, isJSON = bytes.NewReader(data), true
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	if isJSON {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Transport: transport}
	if transport == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		if insecure {
			t.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // asked for with insecure_tls
		}
		client.Transport = t
	}

	obs := &engine.Observation{Kind: "http", HTTP: &engine.HTTPRecord{Method: method, URL: url}}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		obs.HTTP.DurationMS = time.Since(start).Milliseconds()
		return obs, err
	}
	defer func() { _ = resp.Body.Close() }() // nothing to do about a failed close of a read body
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	obs.HTTP.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		return obs, fmt.Errorf("reading the response: %w", err)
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
		obs.HTTP.Headers[k] = resp.Header.Get(k)
	}
	var doc any
	if json.Unmarshal(data, &doc) == nil {
		obs.Document, obs.HasDocument = doc, true
	}
	return obs, nil
}
