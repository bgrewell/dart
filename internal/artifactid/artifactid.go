// Package artifactid holds the naming rules for artifacts: which ids are
// allowed, how a name becomes a slug, and how an id produced on several
// nodes is told apart. It imports nothing from DART, so both the
// configuration loader and the artifact store can apply the same rules.
package artifactid

import (
	"fmt"
	"regexp"
	"strings"
)

var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Validate reports whether id can name an artifact: ASCII letters, digits,
// '.', '_' and '-', starting with a letter or digit, so it can never contain a
// path separator or climb out of the artifacts directory with "..".
func Validate(id string) error {
	if !idRe.MatchString(id) || strings.Contains(id, "..") {
		return fmt.Errorf("invalid artifact id %q: use letters, digits, '.', '_' and '-', starting with a letter or digit", id)
	}
	return nil
}

// Slugify lowercases s and replaces every run of characters other than
// ASCII letters and digits with a single '-', trimming leading and trailing
// dashes. It returns "" when s has no letters or digits.
func Slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
			continue
		}
		dash = true
	}
	return b.String()
}

// Name returns the artifact id for base produced on node. A step or test
// written for one node keeps base unchanged, so ids stay stable for tools
// that look for them; one expanded across several nodes gets "-<node>"
// appended so each node's copy is distinct.
func Name(base, node string, expanded bool) string {
	if !expanded {
		return base
	}
	return base + "-" + node
}
