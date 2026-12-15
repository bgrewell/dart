//go:build !windows

package browser

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A browser server of another Playwright version refuses the connection,
// as Playwright's run-server does, with 428 and the two versions: the
// helper says so in a sentence that names both.
func TestHelperConnectVersionMismatch(t *testing.T) {
	d, _ := realDriver(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusPreconditionRequired)
		_, _ = w.Write([]byte("Playwright version mismatch:\n  - server version: v1.70\n  - client version: v1.65\n"))
	}))
	defer srv.Close()
	endpoint := "ws" + strings.TrimPrefix(srv.URL, "http") + "/"
	timeout := 30 * time.Second
	err := d.Call(context.Background(), "open", map[string]any{"session": "ui", "connect": endpoint, "timeout_ms": timeout.Milliseconds()}, timeout, nil)
	var he *Error
	require.ErrorAs(t, err, &he)
	assert.Equal(t, "version", he.Code)
	assert.Equal(t, "the browser server at "+endpoint+" runs Playwright 1.70, but DART's browser helper uses Playwright 1.65: they must be the same version; "+
		"run the server with the Playwright DART uses, or point DART at the server's (dart browser check says which DART uses)", he.Message)

	// Any other failure to connect keeps Playwright's own message
	err = d.Call(context.Background(), "open", map[string]any{"session": "ui2", "connect": "ws://127.0.0.1:1/", "timeout_ms": 5000}, timeout, nil)
	require.ErrorAs(t, err, &he)
	assert.NotEqual(t, "version", he.Code)
	assert.Contains(t, he.Message, "ECONNREFUSED")
}

// The helper says where each engine's browser is, and whether it is
// there, for dart browser check, and where it found Playwright.
func TestHelperBrowsers(t *testing.T) {
	d, _ := realDriver(t)
	var res struct {
		BrowsersPath string `json:"browsers_path"`
		Engines      map[string]struct {
			Executable string `json:"executable"`
			Installed  bool   `json:"installed"`
		} `json:"engines"`
	}
	require.NoError(t, d.Call(context.Background(), "browsers", map[string]any{}, 30*time.Second, &res))
	require.Contains(t, res.Engines, "chromium")
	assert.True(t, res.Engines["chromium"].Installed, "CI installs chromium")
	assert.NotEmpty(t, res.Engines["chromium"].Executable)
	assert.Contains(t, res.Engines, "firefox")
	assert.Equal(t, d.opts.PlaywrightDir, d.Info().PlaywrightFrom)
	source, envVar := d.Source()
	assert.Equal(t, [2]string{SourceEnv, "DART_PLAYWRIGHT_DIR"}, [2]string{source, envVar})
}
