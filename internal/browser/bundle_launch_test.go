//go:build !windows

package browser

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A bundle's helper runs with the bundle's node and browsers: what it
// was started with is what a fake node wrote down.
func TestDriverRunsBundle(t *testing.T) {
	root := t.TempDir()
	bundle := makeBundle(t, filepath.Join(root, "bundle"), true, false)
	seen := filepath.Join(root, "seen")
	node := BundleNode(bundle, "linux")
	require.NoError(t, os.MkdirAll(filepath.Dir(node), 0o755))
	require.NoError(t, os.WriteFile(node, []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then echo v22.7.0; exit 0; fi\n"+
		"echo \"$0 PLAYWRIGHT_BROWSERS_PATH=$PLAYWRIGHT_BROWSERS_PATH\" > "+seen+"\nexit 3\n"), 0o755))

	d := New(Options{BrowserDir: bundle, KillGrace: 300 * time.Millisecond, Env: append(os.Environ(), "PLAYWRIGHT_BROWSERS_PATH=/elsewhere")})
	require.Error(t, d.Call(context.Background(), "echo", nil, time.Second, nil))
	data, err := os.ReadFile(seen)
	require.NoError(t, err)
	assert.Equal(t, node+" PLAYWRIGHT_BROWSERS_PATH="+filepath.Join(bundle, BundleBrowsersDir), strings.TrimSpace(string(data)))
	assert.Equal(t, bundle, d.Resolution().Bundle)

	// Not a bundle: the environment's PLAYWRIGHT_BROWSERS_PATH stays
	bare := makeBundle(t, filepath.Join(root, "bare"), false, false)
	fake := filepath.Join(root, "node")
	require.NoError(t, os.WriteFile(fake, []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then echo v22.7.0; exit 0; fi\n"+
		"echo \"PLAYWRIGHT_BROWSERS_PATH=$PLAYWRIGHT_BROWSERS_PATH\" > "+seen+"\nexit 3\n"), 0o755))
	d = New(Options{Node: fake, PlaywrightDir: bare, KillGrace: 300 * time.Millisecond, Env: append(os.Environ(), "PLAYWRIGHT_BROWSERS_PATH=/elsewhere")})
	require.Error(t, d.Call(context.Background(), "echo", nil, time.Second, nil))
	data, err = os.ReadFile(seen)
	require.NoError(t, err)
	assert.Equal(t, "PLAYWRIGHT_BROWSERS_PATH=/elsewhere", strings.TrimSpace(string(data)))
}

// The helper says where it found Playwright, which the provenance names
// as a source.
func TestDriverSource(t *testing.T) {
	d := New(Options{PlaywrightDir: "/pw", BrowserDir: "/b", ManagedDir: "/m"})
	assert.Nil(t, d.Provenance())
	for from, want := range map[string]string{"/b": SourceEnv, "/m": SourceManaged, "/proc-dir": SourceNodeResolution, "": ""} {
		d.info = &Info{Protocol: 1, Node: "22.1.0", Playwright: "1.65.2", PlaywrightFrom: from}
		assert.Equal(t, want, d.Provenance().Source, from)
	}
}
