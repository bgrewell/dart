package artifacts

import (
	"fmt"

	"github.com/bgrewell/dart/internal/config"
)

// Ref is an artifact a configured step or test may save, known at
// construction time.
type Ref struct {
	// ID is the artifact id, already resolved with Name.
	ID string
	// Owner describes what saves it, e.g. `test "login"`.
	Owner string
	// Loc is where the artifact is configured.
	Loc config.SourceLocation
}

// Producer is implemented by steps and tests that save artifacts.
type Producer interface {
	ArtifactRefs() []Ref
}

// CheckUnique reports the first artifact id claimed twice among items, in
// order, as a ConfigError at the second claim. Items that are not Producers
// are ignored. Catching this before the run matters: a collision found by
// the store itself surfaces only when the second save happens, possibly
// hours into a run.
func CheckUnique(items ...any) error {
	first := map[string]Ref{}
	for _, item := range items {
		p, ok := item.(Producer)
		if !ok {
			continue
		}
		for _, ref := range p.ArtifactRefs() {
			if prev, dup := first[ref.ID]; dup {
				return &config.ConfigError{
					Message: fmt.Sprintf("artifact %q in %s is already saved by %s; screenshot ids must be unique across the suite",
						ref.ID, ref.Owner, prev.Owner),
					Location: ref.Loc,
				}
			}
			first[ref.ID] = ref
		}
	}
	return nil
}
