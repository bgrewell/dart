package procedure

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestArticle(t *testing.T) {
	for kind, want := range map[string]string{
		"cli": "a cli", "http": "an http", "script": "a script", "manual": "a manual", "api": "an api", "": "a",
	} {
		assert.Equal(t, want, article(kind), kind)
	}
}
