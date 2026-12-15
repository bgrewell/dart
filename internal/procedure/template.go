package procedure

import "strings"

// EscapeHint is added to reference errors: Docker and other Go templates
// use {{ }} in commands too, and \{{ is the way to write them.
const EscapeHint = `(write \{{ for a literal {{)`

// TemplatePart is a piece of a string value: literal text, or a {{...}}
// reference.
type TemplatePart struct {
	// Literal is the text of a literal part, with \{{ already turned into
	// {{.
	Literal string
	// Ref is the trimmed expression of a reference, such as input.name.
	Ref   string
	IsRef bool
	// Raw is the reference as written, braces included.
	Raw string
	// Offset is where the part starts in the string, in bytes.
	Offset int
}

// TemplateError is a malformed template, such as an unterminated {{.
type TemplateError struct {
	Offset  int
	Message string
}

func (e *TemplateError) Error() string { return e.Message }

// ParseTemplate splits a string value into literal parts and references.
// Every {{ starts a reference that runs to the next }}, unless it is
// written \{{, which is a literal {{. A {{ with no }} after it is an
// error. The engine resolves values with the same rules that dart validate
// checks them with.
func ParseTemplate(s string) ([]TemplatePart, error) {
	var parts []TemplatePart
	var lit strings.Builder
	litStart := 0
	flush := func() {
		if lit.Len() > 0 {
			parts = append(parts, TemplatePart{Literal: lit.String(), Offset: litStart})
			lit.Reset()
		}
	}
	for i := 0; i < len(s); {
		switch {
		case strings.HasPrefix(s[i:], `\{{`):
			if lit.Len() == 0 {
				litStart = i
			}
			lit.WriteString("{{")
			i += 3
		case strings.HasPrefix(s[i:], "{{"):
			end := strings.Index(s[i+2:], "}}")
			if end < 0 {
				return nil, &TemplateError{Offset: i, Message: "unterminated {{: a reference ends with }} " + EscapeHint}
			}
			flush()
			raw := s[i : i+2+end+2]
			parts = append(parts, TemplatePart{Ref: strings.TrimSpace(s[i+2 : i+2+end]), IsRef: true, Raw: raw, Offset: i})
			i += len(raw)
		default:
			if lit.Len() == 0 {
				litStart = i
			}
			lit.WriteByte(s[i])
			i++
		}
	}
	flush()
	return parts, nil
}

// HasReferences reports whether s holds a {{...}} reference, or a {{ that
// would be one, rather than only escaped \{{ text.
func HasReferences(s string) bool {
	parts, err := ParseTemplate(s)
	if err != nil {
		return true
	}
	for _, p := range parts {
		if p.IsRef {
			return true
		}
	}
	return false
}

// Unescape returns s with every \{{ turned into {{, for a string with no
// references.
func Unescape(s string) string {
	return strings.ReplaceAll(s, `\{{`, "{{")
}
