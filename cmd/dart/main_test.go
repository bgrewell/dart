package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/config"
	"github.com/stretchr/testify/assert"
)

func TestArtifactsDir(t *testing.T) {
	custom := "out/run-1"
	empty := ""
	tests := []struct {
		name       string
		flags      *CmdlineFlags
		want       string
		wantPrefix string
	}{
		{name: "flag overrides the default", flags: &CmdlineFlags{ArtifactsDir: &custom}, want: custom},
		{name: "empty flag keeps the default", flags: &CmdlineFlags{ArtifactsDir: &empty}, wantPrefix: filepath.Join("dart-artifacts", "my-suite-")},
		{name: "no flags (check mode)", flags: nil, wantPrefix: filepath.Join("dart-artifacts", "my-suite-")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := artifactsDir(&config.Configuration{Suite: "My Suite"}, tt.flags)
			if tt.want != "" {
				assert.Equal(t, tt.want, got)
				return
			}
			assert.True(t, strings.HasPrefix(got, tt.wantPrefix), got)
		})
	}
}

func TestArtifactStoreUsesTheFlag(t *testing.T) {
	dir := "out/run-2"
	assert.Equal(t, dir, ArtifactStore(&config.Configuration{Suite: "s"}, &CmdlineFlags{ArtifactsDir: &dir}).Dir())
}
