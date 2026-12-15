//go:build !windows

package browser

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeEnv names the fake helper's mode; the test binary is the fake
// helper when it is set.
const fakeEnv = "DART_FAKE_BROWSER_HELPER"

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeEnv); mode != "" {
		fakeHelper(mode)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeHelper speaks the protocol as mode says.
func fakeHelper(mode string) {
	if strings.Contains(mode, "ignore-term") {
		signal.Ignore(syscall.SIGTERM)
	}
	if strings.Contains(mode, "child") {
		// A process in a group of its own, as Playwright starts a browser,
		// that names the helper's directory (TMPDIR) on its command line
		child := exec.Command("sleep", "300", os.Getenv("TMPDIR"))
		child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := child.Start(); err == nil {
			_ = os.WriteFile(filepath.Join(os.Getenv("TMPDIR"), "child.pid"), []byte(fmt.Sprint(child.Process.Pid)), 0o600)
		}
	}
	fmt.Fprintln(os.Stderr, "fake helper started, mode", mode)
	out := json.NewEncoder(os.Stdout)
	var mu sync.Mutex
	reply := func(v any) {
		mu.Lock()
		defer mu.Unlock()
		_ = out.Encode(v)
	}
	s := bufio.NewScanner(os.Stdin)
	for s.Scan() {
		var req struct {
			ID     int64          `json:"id"`
			Op     string         `json:"op"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal(s.Bytes(), &req); err != nil {
			continue
		}
		fmt.Fprintln(os.Stderr, "op", req.Op)
		switch {
		case req.Op == "hello":
			info := map[string]any{"protocol": 1, "node": "22.1.0", "playwright": "1.65.2", "playwright_package": "playwright",
				"playwright_dir": "/x/node_modules/playwright", "capabilities": []string{"hello", "open", "echo", "shutdown"}}
			switch {
			case strings.Contains(mode, "old-node"):
				info["node"] = "18.20.0"
			case strings.Contains(mode, "old-playwright"):
				info["playwright"] = "1.60.0"
			case strings.Contains(mode, "new-playwright"):
				info["playwright"] = "1.70.1"
			case strings.Contains(mode, "no-playwright"):
				delete(info, "playwright")
				info["playwright_error"] = "Playwright was not found (looked from /p, /w)"
			case strings.Contains(mode, "protocol-2"):
				info["protocol"] = 2
			case strings.Contains(mode, "garbage-hello"):
				fmt.Println("this is not JSON")
				continue
			case strings.Contains(mode, "die-at-hello"):
				fmt.Fprintln(os.Stderr, "fatal: cannot start")
				os.Exit(3)
			}
			if search, ok := req.Params["search"]; ok {
				fmt.Fprintf(os.Stderr, "search %v\n", search)
			}
			reply(map[string]any{"id": req.ID, "result": info})
		case req.Op == "shutdown":
			if strings.Contains(mode, "ignore-shutdown") {
				continue
			}
			reply(map[string]any{"id": req.ID, "result": map[string]any{}})
			return
		case strings.Contains(mode, "crash"):
			fmt.Fprintln(os.Stderr, "boom: the browser went away")
			os.Exit(7)
		case strings.Contains(mode, "hang"):
			// never answers
		case req.Op == "echo":
			reply(map[string]any{"id": req.ID, "result": req.Params})
		case req.Op == "fail":
			reply(map[string]any{"id": req.ID, "error": map[string]any{"code": "timeout", "message": "locator.click: Timeout 50ms exceeded"}})
		default:
			reply(map[string]any{"id": req.ID, "error": map[string]any{"code": "unsupported", "message": "this helper does not support " + req.Op}})
		}
	}
}

// safeLog is a log the tests read.
type safeLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *safeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *safeLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func fakeDriver(t *testing.T, mode string) (*Driver, *safeLog) {
	t.Helper()
	log := &safeLog{}
	d := New(Options{Log: log, KillGrace: 300 * time.Millisecond, PlaywrightDir: "/pw", SearchDirs: []string{"/p", "/w", "/p"},
		Env: append(os.Environ(), fakeEnv+"="+mode, "DEBUG=pw:*")})
	d.opts.command = func(string) *exec.Cmd { return exec.Command(os.Args[0], "-test.run=^$") }
	t.Cleanup(func() { _ = d.Close(context.Background()) })
	return d, log
}

func TestDriverCallsAndShutsDown(t *testing.T) {
	d, log := fakeDriver(t, "ok")
	assert.False(t, d.Started())
	var out map[string]any
	require.NoError(t, d.Call(context.Background(), "echo", map[string]any{"a": 1}, time.Second, &out))
	assert.Equal(t, map[string]any{"a": float64(1)}, out)
	assert.True(t, d.Supports("open"))
	assert.False(t, d.Supports("screenshot"))

	err := d.Call(context.Background(), "screenshot", nil, time.Second, nil)
	var he *Error
	require.ErrorAs(t, err, &he)
	assert.Equal(t, "unsupported", he.Code)

	err = d.Call(context.Background(), "fail", nil, time.Second, nil)
	require.ErrorAs(t, err, &he)
	assert.Equal(t, "timeout", he.Code)

	d.AddBrowser(BrowserVersion{Engine: "chromium", Version: "140.0"})
	d.AddBrowser(BrowserVersion{Engine: "chromium", Version: "140.0"})
	p := d.Provenance()
	require.NotNil(t, p)
	assert.Equal(t, "1.65.2", p.Version)
	assert.Equal(t, "22.1.0", p.Node)
	assert.Equal(t, []BrowserVersion{{Engine: "chromium", Version: "140.0"}}, p.Browsers)
	assert.Len(t, p.Helper, 64)

	dir := d.proc.dir
	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	script, err := os.Stat(filepath.Join(dir, "helper.mjs"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), script.Mode().Perm())

	require.NoError(t, d.Close(context.Background()))
	_, err = os.Stat(dir)
	assert.True(t, os.IsNotExist(err), "the helper's directory is removed")
	assert.Contains(t, log.String(), "search [map[dir:/pw exact:true] map[dir:/p] map[dir:/w]]", "the search order, deduplicated")
	assert.NotContains(t, log.String(), "DEBUG", "debug variables are not passed on")

	err = d.Call(context.Background(), "echo", nil, time.Second, nil)
	require.ErrorAs(t, err, &he)
	assert.Equal(t, "exited", he.Code)
}

func TestDriverNeverStartedCloses(t *testing.T) {
	d := New(Options{})
	assert.NoError(t, d.Close(context.Background()))
	assert.Nil(t, d.Provenance())
}

func TestDriverHello(t *testing.T) {
	tests := []struct {
		mode string
		want string
	}{
		{"old-node", "browser steps need Node 20 or later; the helper runs on Node 18.20.0"},
		{"old-playwright", "browser steps need Playwright 1.65.0 or later (tested with 1.65.x); found 1.60.0 in /x/node_modules/playwright"},
		{"no-playwright", "Playwright was not found (looked from /p, /w): " + SetupHint},
		{"protocol-2", "the browser helper speaks protocol 2, not 1"},
		{"die-at-hello", "the browser helper exited: exit status 3"},
	}
	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			d, _ := fakeDriver(t, tt.mode)
			err := d.Call(context.Background(), "echo", nil, time.Second, nil)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			assert.Nil(t, d.Provenance())
			// The failure is kept: the helper is not started again
			assert.Equal(t, err, d.Call(context.Background(), "echo", nil, time.Second, nil))
		})
	}
}

func TestDriverAcceptsNewerPlaywrightWithANote(t *testing.T) {
	d, log := fakeDriver(t, "new-playwright")
	require.NoError(t, d.Call(context.Background(), "echo", nil, time.Second, nil))
	assert.Contains(t, log.String(), "Playwright 1.70.1 is newer than the 1.65.x DART is tested with")
}

func TestDriverGarbageHelloTimesOutAndStops(t *testing.T) {
	d, log := fakeDriver(t, "garbage-hello")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	err := d.Call(ctx, "echo", nil, time.Second, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "context deadline exceeded")
	assert.Contains(t, log.String(), "a line that is not an answer: this is not JSON")
}

func TestDriverCrashMidCall(t *testing.T) {
	d, _ := fakeDriver(t, "crash")
	err := d.Call(context.Background(), "click", nil, 5*time.Second, nil)
	var he *Error
	require.ErrorAs(t, err, &he)
	assert.Equal(t, "exited", he.Code)
	assert.Contains(t, err.Error(), "the browser helper exited: exit status 7")
	assert.Contains(t, err.Error(), "boom: the browser went away", "the error carries the helper's last log lines")
}

func TestDriverHangStopsTheHelper(t *testing.T) {
	d, _ := fakeDriver(t, "hang")
	start := time.Now()
	// A short wait stands in for the op's timeout and the slack
	require.NoError(t, d.start(context.Background()))
	_, err := d.proc.call(context.Background(), "click", nil, 200*time.Millisecond)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "did not answer click within 200ms; the browser helper was stopped")
	assert.Less(t, time.Since(start), 5*time.Second)
	select {
	case <-d.proc.dead:
	default:
		t.Fatal("the helper still runs")
	}
}

func TestDriverCancelStopsTheHelper(t *testing.T) {
	d, _ := fakeDriver(t, "hang")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()
	err := d.Call(ctx, "click", nil, time.Minute, nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.Canceled), err.Error())
	assert.Contains(t, err.Error(), "the browser helper was stopped")
}

// A helper that ignores SIGTERM is killed, with the browser it left in a
// group of its own.
func TestDriverKillsAHelperThatIgnoresTERMAndItsBrowser(t *testing.T) {
	if _, err := os.Stat("/proc"); err != nil {
		t.Skip("the sweep needs /proc")
	}
	d, _ := fakeDriver(t, "ignore-term,ignore-shutdown,child")
	require.NoError(t, d.Call(context.Background(), "echo", nil, time.Second, nil))
	dir := d.proc.dir
	var pid int
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(filepath.Join(dir, "child.pid"))
		if err != nil {
			return false
		}
		_, err = fmt.Sscan(string(data), &pid)
		return err == nil
	}, 5*time.Second, 20*time.Millisecond)
	require.NoError(t, syscall.Kill(pid, 0), "the child runs")

	start := time.Now()
	require.NoError(t, d.Close(context.Background()))
	assert.Less(t, time.Since(start), 15*time.Second)
	assert.Eventually(t, func() bool {
		return syscall.Kill(pid, 0) != nil || isZombie(pid)
	}, 5*time.Second, 50*time.Millisecond, "the child is gone")
}

// isZombie reports whether pid has ended and waits for its parent.
func isZombie(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	fields := strings.Fields(string(data))
	return len(fields) > 2 && fields[2] == "Z"
}

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"1.65.0", "1.65.0", 0},
		{"1.65.2", "1.65.0", 1},
		{"1.64.9", "1.65.0", -1},
		{"1.100.0", "1.65.0", 1},
		{"2.0.0", "1.99.99", 1},
		{"1.65.0-beta-1", "1.65.0", 0},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, compareVersions(tt.a, tt.b), tt.a+" vs "+tt.b)
	}
	assert.False(t, newer("1.65.9"))
	assert.True(t, newer("1.66.0"))
}

func TestNodeMajor(t *testing.T) {
	n, ok := nodeMajor("v22.11.0\n")
	assert.True(t, ok)
	assert.Equal(t, 22, n)
	_, ok = nodeMajor("node")
	assert.False(t, ok)
}

func TestCheckNode(t *testing.T) {
	err := checkNode(context.Background(), filepath.Join(t.TempDir(), "no-node"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), SetupHint)
	old := filepath.Join(t.TempDir(), "node")
	require.NoError(t, os.WriteFile(old, []byte("#!/bin/sh\necho v18.19.0\n"), 0o700))
	err = checkNode(context.Background(), old)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "browser steps need Node 20 or later; "+old+" is v18.19.0 (set DART_NODE to another node)")
}

func TestHelperEnv(t *testing.T) {
	env := helperEnv([]string{"PATH=/bin", "DEBUG=pw:api", "PWDEBUG=1", "TMPDIR=/tmp", "NODE_DEBUG=x", "PLAYWRIGHT_BROWSERS_PATH=/b"}, "/d")
	assert.Equal(t, []string{"PATH=/bin", "PLAYWRIGHT_BROWSERS_PATH=/b", "TMPDIR=/d"}, env)
}

func TestLastLines(t *testing.T) {
	l := &lastLines{}
	for i := 0; i < 12; i++ {
		_, _ = fmt.Fprintf(l, "line %d\n", i)
	}
	_, _ = l.Write([]byte("partial"))
	assert.Equal(t, "line 4\nline 5\nline 6\nline 7\nline 8\nline 9\nline 10\nline 11", l.String())
}
