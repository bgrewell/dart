// Package jsonpath evaluates RFC 9535 JSONPath queries, such as
// $[*].name, against decoded JSON documents. It wraps one library so the
// rest of DART depends on this small API rather than on the library.
package jsonpath

import (
	"fmt"

	"github.com/theory/jsonpath"
)

// Path is a parsed JSONPath query.
type Path struct {
	path *jsonpath.Path
	src  string
}

// Parse parses an RFC 9535 JSONPath query.
func Parse(expr string) (*Path, error) {
	p, err := jsonpath.Parse(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid JSONPath %q: %w", expr, err)
	}
	return &Path{path: p, src: expr}, nil
}

// Select returns every value the query matches in doc, a document decoded
// by encoding/json (maps, slices, float64, string, bool and nil).
func (p *Path) Select(doc any) []any {
	return []any(p.path.Select(doc))
}

// String returns the query as written.
func (p *Path) String() string { return p.src }

// Singular reports whether the path is a singular query (RFC 9535,
// 2.3.5.1): one made of name and index selectors only, which matches at
// most one value.
func (p *Path) Singular() bool { return p.path.Query().Singular() != nil }
