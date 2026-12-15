package actions

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"sync"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/procedure"
)

// httpSessionKind is the http session type: an HTTP client that
// http.request steps share, whose cookie jar keeps the cookies responses
// set from one step to the next.
func httpSessionKind(transport http.RoundTripper) engine.SessionKind {
	return engine.SessionKind{
		Name:        procedure.SessionTypeHTTP,
		Description: "An HTTP client shared by the http.request steps that name it: a cookie jar, a base URL relative URLs resolve against, and headers every request sends.",
		Params: []engine.Param{
			{Name: "base_url", Type: engine.ParamString, Description: "An absolute URL that relative request URLs resolve against, as a browser resolves links (RFC 3986): end it with / to keep its path."},
			{Name: "headers", Type: engine.ParamStringMap, Description: "Headers every request in the session sends; a step's own headers override them."},
			{Name: "cookies", Type: engine.ParamBool, Description: "Keep the cookies responses set and send them back (default true)."},
			{Name: "insecure_tls", Type: engine.ParamBool, Description: "Accept any TLS certificate (default false); a step's own insecure_tls overrides it."},
			{Name: "timeout", Type: engine.ParamDuration, Description: "How long each request waits for its response (default 30s); a step's own timeout overrides it."},
		},
		Check: func(p engine.Params) []engine.Problem {
			if raw, ok := p["base_url"].(string); ok {
				if _, err := parseBaseURL(raw); err != nil {
					return []engine.Problem{{Param: "base_url", Message: err.Error()}}
				}
			}
			return nil
		},
		Open: func(_ context.Context, _ string, p engine.Params) (engine.Session, error) {
			return openHTTPSession(transport, p)
		},
	}
}

// httpSession is an open http session.
type httpSession struct {
	base     *url.URL
	headers  map[string]string
	jar      http.CookieJar
	insecure bool
	timeout  time.Duration
	// transport, when set, carries every request, for tests; otherwise
	// the session keeps one transport for verified TLS and one for
	// insecure, made on first use, so connections are reused.
	transport http.RoundTripper

	mu         sync.Mutex
	transports map[bool]*http.Transport
	closed     bool
}

func openHTTPSession(transport http.RoundTripper, p engine.Params) (*httpSession, error) {
	s := &httpSession{transport: transport, transports: map[bool]*http.Transport{}}
	raw, err := p.String("base_url", "")
	if err != nil {
		return nil, err
	}
	if raw != "" {
		if s.base, err = parseBaseURL(raw); err != nil {
			return nil, err
		}
	}
	if s.headers, err = p.StringMap("headers"); err != nil {
		return nil, err
	}
	cookies, err := p.Bool("cookies", true)
	if err != nil {
		return nil, err
	}
	if cookies {
		// Without a public suffix list the jar still keeps host cookies,
		// and refuses none a test server sets for its own host
		if s.jar, err = cookiejar.New(nil); err != nil {
			return nil, err
		}
	}
	if s.insecure, err = p.Bool("insecure_tls", false); err != nil {
		return nil, err
	}
	if s.timeout, err = p.Duration("timeout", 0); err != nil {
		return nil, err
	}
	return s, nil
}

// parseBaseURL checks a session's base_url: an absolute http or https URL.
func parseBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("base_url %q is not a URL: %v", raw, err)
	}
	if !u.IsAbs() || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("base_url %q must be an absolute http or https URL, such as http://127.0.0.1:8080/", raw)
	}
	return u, nil
}

// resolve returns the URL a request in the session goes to: raw itself
// when it is absolute, else raw resolved against the base URL.
func (s *httpSession) resolve(name, raw string) (string, error) {
	ref, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("url %q: %v", raw, err)
	}
	if ref.IsAbs() {
		return raw, nil
	}
	if s.base == nil {
		return "", fmt.Errorf("url %q is relative, but session %q has no base_url to resolve it against", raw, name)
	}
	return s.base.ResolveReference(ref).String(), nil
}

// client returns a client that sends a request in the session, keeping
// its cookies.
func (s *httpSession) client(insecure bool) (*http.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("the session is closed")
	}
	c := &http.Client{Jar: s.jar, Transport: s.transport}
	if s.transport == nil {
		t, ok := s.transports[insecure]
		if !ok {
			t = newTransport(insecure)
			s.transports[insecure] = t
		}
		c.Transport = t
	}
	return c, nil
}

// Close drops the session's connections and cookies.
func (s *httpSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, t := range s.transports {
		t.CloseIdleConnections()
	}
	s.transports, s.jar = nil, nil
	return nil
}

// newTransport returns a transport of its own, which accepts any TLS
// certificate when insecure is set.
func newTransport(insecure bool) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	if insecure {
		t.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // asked for with insecure_tls
	}
	return t
}
