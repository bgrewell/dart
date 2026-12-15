//go:build !windows

package actions

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// logs keeps a step's logs in memory.
type logs struct {
	mu    sync.Mutex
	files map[string]string
}

func (l *logs) AddLog(name string, r io.Reader) (string, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.files == nil {
		l.files = map[string]string{}
	}
	l.files[name] = string(data)
	return "logs/s." + name + ".log", nil
}

// writeScript writes body as an executable script and returns its path.
func writeScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.sh")
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	return p
}

func scriptAction(t *testing.T, sleeps *[]time.Duration) *engine.Action {
	t.Helper()
	local := localNode()
	opts := Options{
		// "remote" is this host too, reached the way a remote node is:
		// the script is pushed through commands, into /tmp
		Nodes:     map[string]ifaces.Node{LocalTarget: local, "remote": local},
		KillGrace: 300 * time.Millisecond,
		Sleep: func(_ context.Context, d time.Duration) error {
			if sleeps != nil {
				*sleeps = append(*sleeps, d)
			}
			return nil
		},
	}
	a, ok := registry(t, opts).LookupAction(engine.ScriptAction)
	require.True(t, ok)
	return a
}

// The script gets its inputs on stdin and the run's environment, runs
// in its own directory, and its one JSON object is the step's document.
func TestScriptContract(t *testing.T) {
	body := `#!/bin/sh
set -eu
input=$(cat)
here=$(pwd)
[ -f ./input.json ] || exit 9
[ "$(stat -c %a .)" = 700 ] || exit 10
[ "$(stat -c %a input.json)" = 600 ] || exit 11
echo "to stderr" >&2
printf '{"input": %s, "run": "%s", "step": "%s", "artifacts": %s, "dir": "%s"}\n' "$input" "$DART_RUN_ID" "$DART_STEP_ID" "$([ -n "${DART_ARTIFACTS_DIR:-}" ] && echo true || echo false)" "$here"
`
	for _, target := range []string{LocalTarget, "remote"} {
		t.Run(target, func(t *testing.T) {
			a := scriptAction(t, nil)
			l := &logs{}
			obs, err := a.Run(context.Background(), engine.StepContext{RunID: "run-1", StepID: "s", Logs: l},
				engine.Params{"run": "s.sh", "path": writeScript(t, body), "target": target,
					"inputs": map[string]any{"name": "campus", "count": 3, "on": true, "list": []any{"a"}}})
			require.NoError(t, err)
			require.True(t, obs.HasDocument)
			doc := obs.Document.(map[string]any)
			assert.Equal(t, map[string]any{"name": "campus", "count": float64(3), "on": true, "list": []any{"a"}}, doc["input"])
			assert.Equal(t, "run-1", doc["run"])
			assert.Equal(t, "s", doc["step"])
			assert.Equal(t, false, doc["artifacts"], "no record, so no artifacts directory")
			assert.Equal(t, "script", obs.Kind)
			assert.Equal(t, 0, obs.Script.ExitCode)
			require.Len(t, obs.Script.Attempts, 1)
			assert.Equal(t, "to stderr\n", l.files["stderr"])
			assert.Equal(t, "logs/s.stderr.log", obs.Script.StderrLog)
			// The directory is gone
			_, err = os.Stat(doc["dir"].(string))
			assert.True(t, os.IsNotExist(err), "the script's directory was left: %s", doc["dir"])
		})
	}
}

// A large script reaches a remote node whole, in several chunks.
func TestScriptPushedInChunks(t *testing.T) {
	filler := strings.Repeat("# filler line to make the script big\n", 3000)
	body := "#!/bin/sh\n" + filler + "echo '{\"size\": '\"$(wc -c < ./script)\"'}'\n"
	obs, err := scriptAction(t, nil).Run(context.Background(), engine.StepContext{StepID: "s"},
		engine.Params{"run": "s.sh", "path": writeScript(t, body), "target": "remote"})
	require.NoError(t, err)
	assert.Equal(t, float64(len(body)), obs.Document.(map[string]any)["size"])
}

func TestScriptOutputMustBeOneObject(t *testing.T) {
	tests := []struct {
		name, body, want string
		claim            string
		doc              map[string]any
	}{
		{name: "an object with whitespace", body: "printf '\\n  {\"a\": 1}  \\n\\n'", doc: map[string]any{"a": float64(1)}},
		{name: "a claim stays in the document", body: `echo '{"outcome": "degraded", "a": 1}'`, claim: "degraded", doc: map[string]any{"outcome": "degraded", "a": float64(1)}},
		{name: "a claim that is not a string is not a claim", body: `echo '{"outcome": 3}'`, doc: map[string]any{"outcome": float64(3)}},
		{name: "nothing", body: "true", want: "script s.sh: invalid output: it printed nothing on stdout, where it must print one JSON object"},
		{name: "whitespace", body: "echo '   '", want: "script s.sh: invalid output: it printed nothing on stdout, where it must print one JSON object"},
		{name: "not JSON", body: "echo ready", want: "script s.sh: invalid output: its stdout is not JSON (invalid character 'r' looking for beginning of value), where it must be one JSON object:\nready"},
		{name: "an array", body: "echo '[1, 2]'", want: "script s.sh: invalid output: its stdout is JSON but not an object, where it must be one JSON object:\n[1, 2]"},
		{name: "two objects", body: `echo '{"a": 1}'; echo '{"b": 2}'`, want: "script s.sh: invalid output: its stdout has more after the first JSON value, where it must be one JSON object:\n{\"a\": 1}\n{\"b\": 2}"},
		{name: "a non-zero exit", body: "echo partial; echo broken >&2; exit 3", want: "script s.sh failed: command failed with exit code 3: broken"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs, err := scriptAction(t, nil).Run(context.Background(), engine.StepContext{StepID: "s"},
				engine.Params{"run": "s.sh", "path": writeScript(t, "#!/bin/sh\n"+tt.body+"\n")})
			if tt.want != "" {
				require.Error(t, err)
				assert.Equal(t, tt.want, err.Error())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.doc, obs.Document)
			assert.Equal(t, tt.claim, obs.Claim)
		})
	}
}

func TestScriptRefusals(t *testing.T) {
	a := scriptAction(t, nil)
	_, err := a.Run(context.Background(), engine.StepContext{StepID: "s"},
		engine.Params{"run": "s.sh", "path": writeScript(t, "echo '{}'\n")})
	assert.EqualError(t, err, "script s.sh has no shebang line, such as #!/bin/sh: DART runs it as a program, so its first line must say what runs it")
	_, err = a.Run(context.Background(), engine.StepContext{StepID: "s"},
		engine.Params{"run": "s.sh", "path": writeScript(t, "#!/bin/sh\necho '{}'\n"), "target": "nowhere"})
	assert.EqualError(t, err, "node nowhere is not defined: the run has no environment; pass --env with one that defines it")
	_, err = a.Run(context.Background(), engine.StepContext{StepID: "s"},
		engine.Params{"run": "s.sh", "path": filepath.Join(t.TempDir(), "gone.sh")})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reading script s.sh")
}

// A failing script is tried again, up to its retries, with the delay
// between tries; every try is recorded.
func TestScriptRetries(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "n")
	// Fails twice, then prints an object
	body := `#!/bin/sh
n=$(cat ` + counter + ` 2>/dev/null || echo 0); n=$((n+1)); echo $n > ` + counter + `
echo "try $n" >&2
case $n in 1) exit 4 ;; 2) echo nope ;; *) echo '{"tries": '$n'}' ;; esac
`
	var sleeps []time.Duration
	l := &logs{}
	// Each try is reported as it ends, before the delay
	var reported []string
	onAttempt := func(a engine.Attempt, retry bool) {
		reported = append(reported, fmt.Sprintf("%d retry=%t sleeps=%d", a.Attempt, retry, len(sleeps)))
	}
	obs, err := scriptAction(t, &sleeps).Run(context.Background(), engine.StepContext{StepID: "s", Logs: l, Attempt: onAttempt},
		engine.Params{"run": "s.sh", "path": writeScript(t, body), "retries": 3, "retry_delay": "2s"})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"tries": float64(3)}, obs.Document)
	require.Len(t, obs.Script.Attempts, 3)
	assert.Equal(t, 4, *obs.Script.Attempts[0].ExitCode)
	assert.Contains(t, obs.Script.Attempts[0].Error, "exit code 4")
	assert.Equal(t, 0, *obs.Script.Attempts[1].ExitCode)
	assert.Contains(t, obs.Script.Attempts[1].Error, "invalid output")
	assert.Empty(t, obs.Script.Attempts[2].Error)
	assert.Equal(t, []time.Duration{2 * time.Second, 2 * time.Second}, sleeps)
	assert.Equal(t, []string{"1 retry=true sleeps=0", "2 retry=true sleeps=1", "3 retry=false sleeps=2"}, reported)
	assert.Equal(t, "--- attempt 1 ---\ntry 1\n--- attempt 2 ---\ntry 2\n--- attempt 3 ---\ntry 3\n", l.files["stderr"])

	// Out of retries, the last try's error is the step's
	require.NoError(t, os.Remove(counter))
	sleeps = nil
	reported = nil
	_, err = scriptAction(t, &sleeps).Run(context.Background(), engine.StepContext{StepID: "s", Attempt: onAttempt},
		engine.Params{"run": "s.sh", "path": writeScript(t, body), "retries": 1})
	require.Error(t, err)
	assert.Equal(t, "script s.sh: invalid output: its stdout is not JSON (invalid character 'o' in literal null (expecting 'u')), where it must be one JSON object:\nnope (after 2 tries)", err.Error())
	assert.Len(t, sleeps, 1)
	assert.Equal(t, []string{"1 retry=true sleeps=0", "2 retry=false sleeps=1"}, reported, "the last try is not retried")
}

// A script that runs past its timeout is killed, with what it started,
// and the timeout is retried like any failure.
func TestScriptTimeout(t *testing.T) {
	pids := filepath.Join(t.TempDir(), "pids")
	body := "#!/bin/sh\nsleep 30 & echo $! >> " + pids + "\nwait\n"
	obs, err := scriptAction(t, nil).Run(context.Background(), engine.StepContext{StepID: "s"},
		engine.Params{"run": "s.sh", "path": writeScript(t, body), "timeout": "300ms", "retries": 1})
	require.Error(t, err)
	assert.Equal(t, "timed out after 300ms; the process group was killed (after 2 tries)", err.Error())
	require.Len(t, obs.Script.Attempts, 2)
	assert.Nil(t, obs.Script.Attempts[0].ExitCode)
	gone(t, startedPIDs(t, pids, 2))
}
