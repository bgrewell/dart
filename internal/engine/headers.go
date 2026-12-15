package engine

import (
	"net/http"
	"strings"
)

// Masked replaces a value the run must not record.
const Masked = "***"

// SensitiveHeaders are the headers whose values carry credentials, so
// that DART never records them: Authorization and Proxy-Authorization
// whole, and the values of the cookies in Cookie and Set-Cookie.
var SensitiveHeaders = []string{"Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie"}

// MaskHeader returns the value of header name as DART records it. A
// header in SensitiveHeaders loses its credentials: Authorization and
// Proxy-Authorization become ***; Cookie keeps each cookie's name,
// "sid=***; theme=***"; Set-Cookie keeps the cookie's name and its
// attributes, "sid=***; Path=/; HttpOnly". Any other header, and an empty
// value, is returned as it is.
func MaskHeader(name, value string) string {
	if value == "" {
		return value
	}
	switch http.CanonicalHeaderKey(name) {
	case "Authorization", "Proxy-Authorization":
		return Masked
	case "Cookie":
		pairs := strings.Split(value, ";")
		for i, pair := range pairs {
			pairs[i] = maskPair(pair)
		}
		return strings.Join(pairs, ";")
	case "Set-Cookie":
		first, rest, found := strings.Cut(value, ";")
		if !found {
			return maskPair(first)
		}
		return maskPair(first) + ";" + rest
	}
	return value
}

// maskPair masks the value of one name=value pair, keeping the space
// around it; a pair with no = is all value.
func maskPair(pair string) string {
	lead := pair[:len(pair)-len(strings.TrimLeft(pair, " "))]
	name, _, found := strings.Cut(strings.TrimLeft(pair, " "), "=")
	if !found {
		return lead + Masked
	}
	return lead + name + "=" + Masked
}

// MaskHeaders returns a copy of headers with MaskHeader applied to each,
// or nil for nil.
func MaskHeaders(headers map[string]string) map[string]string {
	if headers == nil {
		return nil
	}
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		out[k] = MaskHeader(k, v)
	}
	return out
}
