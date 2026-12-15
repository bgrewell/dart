//go:build !windows

package browser

import (
	"archive/zip"
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// evidencePage has a text field at a known place, a box of a known size,
// a page taller than the viewport, and a script that logs and throws.
const evidencePage = `<!DOCTYPE html><html><head><title>Evidence</title>
<style>body{margin:0;background:#fff} #token{position:absolute;left:20px;top:20px;width:200px;height:40px;font-size:30px;border:0;background:#fff;color:#000}
#box{position:absolute;left:20px;top:100px;width:100px;height:50px;background:#00f} #tall{height:1000px}</style></head>
<body><label for="token">Token</label><input id="token" type="text"><div id="box"></div><div id="tall"></div>
<script>console.log("hello from the page"); setTimeout(() => { throw new Error("the page broke") }, 0);</script>
</body></html>`

func evidenceSite(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("X-Secret-Header", "never-recorded")
		_, _ = io.WriteString(w, evidencePage)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type madeFile struct {
	Path  string `json:"path"`
	URL   string `json:"url"`
	Title string `json:"title"`
}

// takePNG takes a screenshot file from the helper and decodes it.
func takePNG(t *testing.T, d *Driver, f madeFile) image.Image {
	t.Helper()
	data := take(t, d, f.Path)
	img, err := png.Decode(bytes.NewReader(data))
	require.NoError(t, err)
	return img
}

func take(t *testing.T, d *Driver, path string) []byte {
	t.Helper()
	r, err := d.TakeFile(path)
	require.NoError(t, err)
	data, err := io.ReadAll(r)
	require.NoError(t, err)
	require.NoError(t, r.Close())
	_, err = os.Stat(path)
	assert.True(t, os.IsNotExist(err), "a taken file is removed")
	return data
}

func magenta(img image.Image, x, y int) bool {
	r, g, b, _ := img.At(x, y).RGBA()
	return r>>8 > 240 && g>>8 < 20 && b>>8 > 240
}

// Screenshots: of the viewport at the device scale, of the whole page,
// of an element, and with a field masked; the DOM; the console, page
// errors and requests; a trace.
func TestRealHelperEvidence(t *testing.T) {
	d, _ := realDriver(t)
	srv := evidenceSite(t)
	ctx := context.Background()
	timeout := 20 * time.Second
	ms := timeout.Milliseconds()
	require.NoError(t, d.Call(ctx, "open", map[string]any{"session": "ui", "viewport": map[string]any{"width": 400, "height": 300},
		"device_scale_factor": 2, "color_scheme": "dark", "reduced_motion": "reduce", "trace": true, "timeout_ms": ms}, timeout, nil))
	require.NoError(t, d.Call(ctx, "goto", map[string]any{"session": "ui", "url": srv.URL + "/?q=1", "timeout_ms": ms}, timeout, nil))
	require.NoError(t, d.Call(ctx, "fill", map[string]any{"session": "ui", "target": map[string]any{"label": "Token"}, "value": "visible-secret", "secret": true, "timeout_ms": ms}, timeout, nil))

	var shot madeFile
	require.NoError(t, d.Call(ctx, "screenshot", map[string]any{"session": "ui", "timeout_ms": ms}, timeout, &shot))
	assert.Equal(t, "Evidence", shot.Title)
	plain := takePNG(t, d, shot)
	assert.Equal(t, image.Rect(0, 0, 800, 600), plain.Bounds(), "the viewport, at device scale 2")

	require.NoError(t, d.Call(ctx, "screenshot", map[string]any{"session": "ui", "mask": []any{map[string]any{"label": "Token"}}, "timeout_ms": ms}, timeout, &shot))
	masked := takePNG(t, d, shot)
	// The field is 200x40 at (20,20): (240,80) in device pixels is its
	// middle
	assert.True(t, magenta(masked, 240, 80), "the masked field is covered")
	assert.False(t, magenta(plain, 240, 80), "the field shows without a mask")
	differ := 0
	for x := 40; x < 440; x += 4 {
		for y := 40; y < 120; y += 4 {
			if plain.At(x, y) != masked.At(x, y) {
				differ++
			}
		}
	}
	assert.Greater(t, differ, 1000, "the field's region differs from its unmasked render")
	assert.Equal(t, plain.At(600, 500), masked.At(600, 500), "the rest of the page does not")

	require.NoError(t, d.Call(ctx, "screenshot", map[string]any{"session": "ui", "full_page": true, "timeout_ms": ms}, timeout, &shot))
	full := takePNG(t, d, shot)
	assert.Equal(t, 800, full.Bounds().Dx())
	assert.GreaterOrEqual(t, full.Bounds().Dy(), 2000, "the whole page, past the viewport")

	require.NoError(t, d.Call(ctx, "screenshot", map[string]any{"session": "ui", "target": map[string]any{"css": "#box"}, "timeout_ms": ms}, timeout, &shot))
	box := takePNG(t, d, shot)
	assert.Equal(t, image.Rect(0, 0, 200, 100), box.Bounds(), "the element alone")
	r, g, b, _ := box.At(100, 50).RGBA()
	assert.Equal(t, []uint32{0, 0, 255}, []uint32{r >> 8, g >> 8, b >> 8})

	var page madeFile
	require.NoError(t, d.Call(ctx, "content", map[string]any{"session": "ui"}, timeout, &page))
	html := string(take(t, d, page.Path))
	assert.Contains(t, html, `<input id="token" type="text"`)
	assert.NotContains(t, html, "visible-secret", "what was typed is the field's value, not its markup")
	assert.Equal(t, srv.URL+"/?q=1", page.URL)

	var ev struct {
		Console []map[string]any `json:"console"`
		Network []map[string]any `json:"network"`
	}
	require.Eventually(t, func() bool {
		var more struct {
			Console []map[string]any `json:"console"`
			Network []map[string]any `json:"network"`
		}
		require.NoError(t, d.Call(ctx, "events", map[string]any{"session": "ui"}, timeout, &more))
		ev.Console = append(ev.Console, more.Console...)
		ev.Network = append(ev.Network, more.Network...)
		return len(ev.Console) >= 2
	}, 5*time.Second, 100*time.Millisecond)
	var texts []string
	for _, c := range ev.Console {
		texts = append(texts, c["level"].(string)+": "+c["text"].(string))
		assert.NotEmpty(t, c["time"])
	}
	assert.Contains(t, texts, "log: hello from the page")
	assert.Contains(t, texts, "error: the page broke")
	require.NotEmpty(t, ev.Network)
	req := ev.Network[0]
	assert.Equal(t, "GET", req["method"])
	assert.Equal(t, srv.URL+"/?q=1", req["url"])
	assert.EqualValues(t, 200, req["status"])
	assert.Equal(t, "document", req["resource_type"])
	assert.Contains(t, req, "duration_ms")
	for _, n := range ev.Network {
		for k := range n {
			assert.Contains(t, []string{"time", "method", "url", "status", "resource_type", "duration_ms", "failure"}, k, "no headers, no bodies")
		}
	}
	var again struct {
		Console []any `json:"console"`
	}
	require.NoError(t, d.Call(ctx, "events", map[string]any{"session": "ui"}, timeout, &again))
	assert.Empty(t, again.Console, "events are handed over once")

	var closed struct {
		Trace string `json:"trace"`
	}
	require.NoError(t, d.Call(ctx, "close", map[string]any{"session": "ui", "keep_trace": true}, timeout, &closed))
	require.NotEmpty(t, closed.Trace)
	trace := take(t, d, closed.Trace)
	zr, err := zip.NewReader(bytes.NewReader(trace), int64(len(trace)))
	require.NoError(t, err, "a trace is a zip")
	assert.NotEmpty(t, zr.File)

	// A trace not kept is not written
	require.NoError(t, d.Call(ctx, "open", map[string]any{"session": "other", "trace": true, "timeout_ms": ms}, timeout, nil))
	closed.Trace = ""
	require.NoError(t, d.Call(ctx, "close", map[string]any{"session": "other", "keep_trace": false}, timeout, &closed))
	assert.Empty(t, closed.Trace)
	entries, err := os.ReadDir(d.proc.dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.HasPrefix(e.Name(), "trace-"), e.Name())
	}
}

// The helper's files are taken only from its own directory.
func TestRealTakeFileStaysInTheHelperDir(t *testing.T) {
	d, _ := realDriver(t)
	_, err := d.TakeFile("/etc/passwd")
	assert.EqualError(t, err, "the browser helper is not running")
	require.NoError(t, d.Call(context.Background(), "hello", map[string]any{"protocol": Protocol}, 10*time.Second, nil))
	outside := filepath.Join(t.TempDir(), "x.png")
	require.NoError(t, os.WriteFile(outside, []byte("x"), 0o600))
	for _, name := range []string{outside, filepath.Join(d.proc.dir, "..", filepath.Base(d.proc.dir)+"x", "a.png"), filepath.Join(d.proc.dir, "missing.png")} {
		_, err := d.TakeFile(name)
		assert.Error(t, err, name)
	}
	_, err = os.Stat(outside)
	assert.NoError(t, err, "a file outside is left alone")
}
