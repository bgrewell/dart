package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValidCheckpointName(t *testing.T) {
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"base", true},
		{"v1.2_post-install", true},
		{"0", true},
		{strings.Repeat("a", 63), true},
		{strings.Repeat("a", 64), false},
		{"", false},
		{"-base", false},
		{".base", false},
		{"has space", false},
		{"a/b", false},
		{"{{input.x}}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.ok, ValidCheckpointName(tc.name))
		})
	}
}
