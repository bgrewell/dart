package actions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/internal/helpers"
	"github.com/bgrewell/dart/pkg/ifaces"
)

// The environment a script step's script runs with, beside the
// artifacts directory.
const (
	RunIDEnvVar  = "DART_RUN_ID"
	StepIDEnvVar = "DART_STEP_ID"
)

// The names of the script and its input in the step's directory on the
// target.
const (
	scriptName = "script"
	inputName  = "input.json"
)

// pushChunk bounds each chunk of a file written through commands, well
// below the kernel's 128 KiB limit on one argument.
const pushChunk = 32 * 1024

// scriptRun is the internal action script steps run: their script, pushed
// to a new directory on the target, run with its inputs as JSON on stdin.
// Its stdout is one JSON object, which is the step's document.
func scriptRun(nodes map[string]ifaces.Node, k killer, sleep func(context.Context, time.Duration) error) engine.Action {
	return engine.Action{
		Name:        engine.ScriptAction,
		Internal:    true,
		Description: "Run a script step's script on a node. Its stdout is one JSON object: the step's document.",
		Observes:    "script",
		Params: []engine.Param{
			{Name: "run", Type: engine.ParamString, Required: true, Description: "The script, as the definition names it."},
			{Name: "path", Type: engine.ParamString, Required: true, Description: "Where the script is on this host."},
			{Name: "target", Type: engine.ParamString, Description: "The node to run on (default local)."},
			{Name: "timeout", Type: engine.ParamDuration, Description: "How long each try may take."},
			{Name: "inputs", Type: engine.ParamAny, Description: "The script's inputs, sent as JSON on stdin."},
			{Name: "retries", Type: engine.ParamInt, Description: "How many more times to try a script that failed."},
			{Name: "retry_delay", Type: engine.ParamDuration, Description: "How long to wait between tries."},
		},
		Run: func(ctx context.Context, step engine.StepContext, p engine.Params) (*engine.Observation, error) {
			s, err := newScriptRun(nodes, p)
			if err != nil {
				return nil, err
			}
			return s.run(ctx, k, sleep, step)
		},
		Preflight: func(p engine.Params, pending map[string]bool) []error {
			if pending["target"] {
				return nil
			}
			target, err := p.String("target", LocalTarget)
			if err != nil {
				return []error{err}
			}
			if _, ok := nodes[target]; !ok {
				return []error{undefinedNode(target)}
			}
			return nil
		},
	}
}

// scriptStep is one script step's run.
type scriptStep struct {
	name, path, target string
	node               ifaces.Node
	timeout            time.Duration
	retries            int
	delay              time.Duration
	input              []byte
	body               []byte
}

func newScriptRun(nodes map[string]ifaces.Node, p engine.Params) (*scriptStep, error) {
	s := &scriptStep{}
	var err error
	if s.name, err = p.String("run", ""); err != nil {
		return nil, err
	}
	if s.path, err = p.String("path", ""); err != nil {
		return nil, err
	}
	if s.target, err = p.String("target", LocalTarget); err != nil {
		return nil, err
	}
	if s.timeout, err = p.Duration("timeout", 0); err != nil {
		return nil, err
	}
	if s.retries, err = p.Int("retries", 0); err != nil {
		return nil, err
	}
	if s.delay, err = p.Duration("retry_delay", time.Second); err != nil {
		return nil, err
	}
	inputs := p["inputs"]
	if inputs == nil {
		inputs = map[string]any{}
	}
	if _, ok := inputs.(map[string]any); !ok {
		return nil, errors.New("script.inputs must be a mapping")
	}
	if s.input, err = json.Marshal(inputs); err != nil {
		return nil, fmt.Errorf("encoding the script's inputs as JSON: %w", err)
	}
	var ok bool
	if s.node, ok = nodes[s.target]; !ok {
		return nil, undefinedNode(s.target)
	}
	if s.path == "" {
		return nil, fmt.Errorf("script %s was not found beside the procedure", s.name)
	}
	if s.body, err = os.ReadFile(s.path); err != nil {
		return nil, fmt.Errorf("reading script %s: %w", s.name, err)
	}
	if !bytes.HasPrefix(s.body, []byte("#!")) {
		return nil, fmt.Errorf("script %s has no shebang line, such as #!/bin/sh: DART runs it as a program, so its first line must say what runs it", s.name)
	}
	if s.local() && runtime.GOOS == "windows" {
		return nil, errors.New("script steps cannot run on the local node on Windows: they need a POSIX shell")
	}
	return s, nil
}

func (s *scriptStep) local() bool { return s.target == LocalTarget }

// errInvalidOutput is a script whose stdout is not one JSON object.
var errInvalidOutput = errors.New("invalid output")

// run tries the script until a try succeeds or the retries are spent.
// Each try runs in a new directory, removed when it ends.
func (s *scriptStep) run(ctx context.Context, k killer, sleep func(context.Context, time.Duration) error, step engine.StepContext) (*engine.Observation, error) {
	rec := &engine.ScriptRecord{Run: s.name, Target: s.target, Attempts: []engine.Attempt{}}
	obs := &engine.Observation{Kind: "script", Script: rec}
	files, err := openFiles(step, s.node, s.target, s.local())
	if err != nil {
		return nil, err
	}
	var stderrLog bytes.Buffer
	start := time.Now()
	var lastErr error
	for attempt := 1; ; attempt++ {
		a, doc, stderr, err := s.try(ctx, k, step, files, attempt)
		rec.Attempts = append(rec.Attempts, a)
		if len(stderr) > 0 {
			if s.retries > 0 {
				fmt.Fprintf(&stderrLog, "--- attempt %d ---\n", attempt)
			}
			stderrLog.Write(stderr)
		}
		if a.ExitCode != nil {
			rec.ExitCode = *a.ExitCode
		}
		lastErr = err
		// Only a script that failed, timed out or printed no object is
		// tried again: not one DART could not start
		retry := err != nil && (a.ExitCode != nil || errors.Is(err, errTimeout)) && attempt <= s.retries && ctx.Err() == nil
		if step.Attempt != nil {
			step.Attempt(a, retry)
		}
		if err == nil {
			s.document(obs, doc)
			break
		}
		if !retry {
			break
		}
		if sleep(ctx, s.delay) != nil {
			break
		}
	}
	rec.DurationMS = time.Since(start).Milliseconds()
	missed, collectErr := files.finish()
	obs.CaptureMissed = missed
	if stderrLog.Len() > 0 && step.Logs != nil {
		name, err := step.Logs.AddLog("stderr", &stderrLog)
		if err != nil {
			collectErr = errors.Join(collectErr, fmt.Errorf("storing the script's stderr: %w", err))
		}
		rec.StderrLog = name
	}
	if lastErr != nil {
		if len(rec.Attempts) > 1 {
			lastErr = fmt.Errorf("%w (after %d tries)", lastErr, len(rec.Attempts))
		}
		return obs, lastErr
	}
	return obs, collectErr
}

// document makes the script's object the step's document. A top-level
// "outcome" key is the script's claim of an outcome.
func (s *scriptStep) document(obs *engine.Observation, doc map[string]any) {
	obs.Document, obs.HasDocument = doc, true
	if claim, ok := doc["outcome"].(string); ok {
		obs.Claim = claim
	}
}

// try runs the script once. It returns the try's record, the script's
// object when the try succeeded, what the script wrote on stderr, and why
// the try failed.
func (s *scriptStep) try(ctx context.Context, k killer, step engine.StepContext, files *stepFiles, n int) (engine.Attempt, map[string]any, []byte, error) {
	a := engine.Attempt{Attempt: n}
	start := time.Now()
	defer func() { a.DurationMS = time.Since(start).Milliseconds() }()
	fail := func(err error) (engine.Attempt, map[string]any, []byte, error) {
		a.Error = err.Error()
		a.DurationMS = time.Since(start).Milliseconds()
		return a, nil, nil, err
	}

	dir, cleanup, err := s.push()
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		return fail(err)
	}
	env := map[string]string{RunIDEnvVar: step.RunID, StepIDEnvVar: step.StepID}
	command := buildCommand(fmt.Sprintf("./%s < %s", scriptName, inputName), env, dir)
	result, err := k.execute(ctx, s.node, files.wrap(command), s.timeout, s.local())
	if err == nil && files != nil {
		err = files.capture.SetupError(result)
	}
	if err != nil {
		return fail(err)
	}
	stdout, err := result.StdoutBytes()
	if err != nil {
		return fail(fmt.Errorf("reading stdout: %w", err))
	}
	stderr, err := result.StderrBytes()
	if err != nil {
		return fail(fmt.Errorf("reading stderr: %w", err))
	}
	code := result.ExitCode
	a.ExitCode = &code
	if code != 0 {
		excerpt := execution.Excerpt(strings.TrimSpace(string(stderr)))
		if excerpt == "" {
			excerpt = execution.Excerpt(strings.TrimSpace(string(stdout)))
		}
		err := errors.New(execution.ExitFailure(code, excerpt))
		a.Error = err.Error()
		a.DurationMS = time.Since(start).Milliseconds()
		return a, nil, stderr, fmt.Errorf("script %s failed: %w", s.name, err)
	}
	doc, err := oneObject(stdout)
	if err != nil {
		err = fmt.Errorf("script %s: %w", s.name, err)
		a.Error = err.Error()
		a.DurationMS = time.Since(start).Milliseconds()
		return a, nil, stderr, err
	}
	a.DurationMS = time.Since(start).Milliseconds()
	return a, doc, stderr, nil
}

// oneObject parses a script's stdout, which must be exactly one JSON
// object, with any whitespace around it.
func oneObject(stdout []byte) (map[string]any, error) {
	excerpt := func() string {
		return execution.Excerpt(strings.TrimSpace(string(stdout)))
	}
	if len(bytes.TrimSpace(stdout)) == 0 {
		return nil, fmt.Errorf("%w: it printed nothing on stdout, where it must print one JSON object", errInvalidOutput)
	}
	dec := json.NewDecoder(bytes.NewReader(stdout))
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("%w: its stdout is not JSON (%v), where it must be one JSON object:\n%s", errInvalidOutput, err, excerpt())
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: its stdout has more after the first JSON value, where it must be one JSON object:\n%s", errInvalidOutput, excerpt())
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: its stdout is JSON but not an object, where it must be one JSON object:\n%s", errInvalidOutput, excerpt())
	}
	return obj, nil
}

// push makes a new directory on the target, readable by its owner alone,
// and writes the script (mode 700) and its input (mode 600) into it. The
// cleanup it returns removes the directory, and is set whenever the
// directory may exist.
func (s *scriptStep) push() (string, func(), error) {
	if s.local() {
		dir, err := os.MkdirTemp("", "dart-script-")
		if err != nil {
			return "", nil, fmt.Errorf("creating the script's directory: %w", err)
		}
		cleanup := func() { _ = os.RemoveAll(dir) }
		if err := os.WriteFile(filepath.Join(dir, scriptName), s.body, 0o700); err != nil {
			return "", cleanup, fmt.Errorf("writing the script: %w", err)
		}
		if err := os.WriteFile(filepath.Join(dir, inputName), s.input, 0o600); err != nil {
			return "", cleanup, fmt.Errorf("writing the script's input: %w", err)
		}
		return dir, cleanup, nil
	}
	random := make([]byte, 12)
	if _, err := rand.Read(random); err != nil {
		return "", nil, fmt.Errorf("naming the script's directory: %w", err)
	}
	dir := "/tmp/dart-script-" + hex.EncodeToString(random)
	if err := s.exec(fmt.Sprintf("umask 077 && mkdir %s", helpers.ShellQuote(dir))); err != nil {
		return "", nil, fmt.Errorf("creating the script's directory on %s: %w", s.target, err)
	}
	cleanup := func() { _ = s.exec("rm -rf " + helpers.ShellQuote(dir)) }
	if err := s.write(path.Join(dir, scriptName), s.body, 0o700); err != nil {
		return "", cleanup, fmt.Errorf("writing the script on %s: %w", s.target, err)
	}
	if err := s.write(path.Join(dir, inputName), s.input, 0o600); err != nil {
		return "", cleanup, fmt.Errorf("writing the script's input on %s: %w", s.target, err)
	}
	return dir, cleanup, nil
}

// write writes a file on the target: through the node's file API when it
// has one, else in base64 chunks through commands.
func (s *scriptStep) write(p string, data []byte, mode uint32) error {
	if w, ok := s.node.(ifaces.FileWriter); ok {
		return w.WriteFile(p, data, mode)
	}
	q := helpers.ShellQuote(p)
	if err := s.exec(fmt.Sprintf("umask 077 && : > %s && chmod %o %s", q, mode, q)); err != nil {
		return err
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	for start := 0; start < len(encoded); start += pushChunk {
		end := min(start+pushChunk, len(encoded))
		if err := s.exec(fmt.Sprintf("printf '%%s' %s | base64 -d >> %s", encoded[start:end], q)); err != nil {
			return err
		}
	}
	return nil
}

// exec runs a housekeeping command on the target, which must exit 0.
func (s *scriptStep) exec(cmd string) error {
	r, err := ifaces.ExecuteWithTimeout(s.node, cmd, killCallTimeout)
	if err != nil {
		return err
	}
	if r == nil {
		return errors.New("the node returned no result")
	}
	if r.ExitCode != 0 {
		out, _ := r.StderrBytes()
		return errors.New(execution.ExitFailure(r.ExitCode, execution.Excerpt(strings.TrimSpace(string(out)))))
	}
	return nil
}

// sleepContext waits for d, or until ctx is canceled.
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
