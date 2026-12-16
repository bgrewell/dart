package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/bgrewell/dart/internal/procedure"
)

// CheckpointAction is the internal action a checkpoint step runs: it
// snapshots the step's nodes.
const CheckpointAction = "checkpoint.take"

// CheckpointCall is the checkpoint.take call a checkpoint step runs.
func CheckpointCall(s *procedure.Step) *procedure.Call {
	c := s.Checkpoint
	nodes := make([]any, 0, len(c.Nodes))
	for _, n := range c.Nodes {
		nodes = append(nodes, n.Value)
	}
	return &procedure.Call{Type: CheckpointAction, Params: map[string]any{"name": c.Name, "nodes": nodes, "stateful": c.Stateful}, Pos: c.Pos, TypePos: c.Pos}
}

// CheckpointVersion is the version of the checkpoint file's format.
const CheckpointVersion = 1

// CheckpointState is what a checkpoint saves of the run, beside its
// nodes' snapshots, so a later run can resume after it: the definition
// of every step up to it, the inputs, and the outputs so far. It holds
// no secret: outputs are redacted, and a secret is hashed as the
// reference that names it, never as its value.
type CheckpointState struct {
	Version   int       `json:"version"`
	Name      string    `json:"name"`
	RunID     string    `json:"run_id"`
	Procedure string    `json:"procedure"`
	Taken     time.Time `json:"taken"`
	// Step is the checkpoint step's id, and Index its position among the
	// main steps, from 0.
	Step  string `json:"step"`
	Index int    `json:"index"`
	// Nodes are the nodes it snapshotted, and Stateful whether their
	// memory too.
	Nodes    []string `json:"nodes"`
	Stateful bool     `json:"stateful"`
	// Environment is the environment's id; empty when the run had none.
	Environment string `json:"environment,omitempty"`
	// Steps are the main steps up to and including the checkpoint, each
	// with the digest of its definition.
	Steps []StepDigest `json:"steps"`
	// Inputs are the digests of the inputs' values, but for secret
	// inputs, which SecretInputs names.
	Inputs       map[string]string `json:"inputs"`
	SecretInputs []string          `json:"secret_inputs,omitempty"`
	// Outputs are the steps' outputs so far, by step, redacted.
	Outputs map[string]map[string]any `json:"outputs"`
	// Unrecorded names, as step.output, the outputs that held a secret:
	// their values were redacted, so a resumed run cannot have them.
	Unrecorded []string `json:"unrecorded_outputs,omitempty"`
	// Later are the checkpoints after this one, whose snapshots a resumed
	// run may replace.
	Later []string `json:"later_checkpoints,omitempty"`
	// Values are the env and os values the steps up to the checkpoint
	// refer to, each with the first step that does and its digest.
	Values []ValueDigest `json:"values,omitempty"`
	// NodeDefinitions are the digests of the checkpointed nodes'
	// definitions in the environment, by node.
	NodeDefinitions map[string]*NodeDigest `json:"node_definitions,omitempty"`
}

// ValueDigest is an env or os value a step refers to, and its digest: of
// the value, or, for one that holds a secret, of the reference alone, so
// a secret's value never reaches the record.
type ValueDigest struct {
	Ref    string `json:"ref"`
	Step   string `json:"step"`
	Digest string `json:"digest"`
	// Secret is set when the value held a secret, so only its reference
	// was hashed.
	Secret bool `json:"secret,omitempty"`
}

// NodeDigest is the digest of a node's definition in its environment,
// and of each of its parts, such as options.image, to say what changed.
type NodeDigest struct {
	Digest string            `json:"digest"`
	Parts  map[string]string `json:"parts,omitempty"`
}

// StepDigest is a step and the digest of its definition.
type StepDigest struct {
	ID     string `json:"id"`
	Digest string `json:"digest"`
}

// WithCheckpoints saves the state of the run at each checkpoint step
// once it has taken its snapshots. A save that fails fails the step.
func WithCheckpoints(save func(*CheckpointState) error) ExecutorOption {
	return func(e *Executor) { e.saveCheckpoint = save }
}

// DigestStep returns the digest of a step's definition: the step as
// written, with references to inputs that are not secrets replaced by
// their values, and every other reference, a secret's or an input of
// type secret included, kept as written. A script step's digest covers
// its script file's contents, at scriptPath, too.
func DigestStep(proc *procedure.Procedure, s *procedure.Step, inputs map[string]any, scriptPath string) (string, error) {
	doc := map[string]any{"definition": withInputs(proc, s.Definition(), inputs)}
	if scriptPath != "" {
		sum, err := fileDigest(scriptPath)
		if err != nil {
			return "", fmt.Errorf("step %q: reading its script: %w", s.ID, err)
		}
		doc["script"] = sum
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// withInputs returns v with the references to inputs that are not
// secrets, in its strings, replaced by their values.
func withInputs(proc *procedure.Procedure, v any, inputs map[string]any) any {
	switch t := v.(type) {
	case string:
		return inputText(proc, t, inputs)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = withInputs(proc, val, inputs)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = withInputs(proc, val, inputs)
		}
		return out
	}
	return v
}

// inputText replaces the plain inputs' references in s. A string whose
// template does not parse is kept as it is.
func inputText(proc *procedure.Procedure, s string, inputs map[string]any) string {
	if !strings.Contains(s, "{{") {
		return s
	}
	parts, err := procedure.ParseTemplate(s)
	if err != nil {
		return s
	}
	var b strings.Builder
	for i, p := range parts {
		end := len(s)
		if i+1 < len(parts) {
			end = parts[i+1].Offset
		}
		raw := s[p.Offset:end]
		if p.IsRef {
			if name, ok := strings.CutPrefix(p.Ref, "input."); ok {
				in := proc.Input(name)
				if val, bound := inputs[name]; bound && in != nil && in.Type != procedure.TypeSecret {
					b.WriteString(text(val))
					continue
				}
			}
		}
		b.WriteString(raw)
	}
	return b.String()
}

// DigestInputs returns the digests of the inputs that are not secrets,
// and the names of those that are.
func DigestInputs(proc *procedure.Procedure, inputs map[string]any) (map[string]string, []string) {
	out := map[string]string{}
	var secret []string
	for name, val := range inputs {
		if in := proc.Input(name); in != nil && in.Type == procedure.TypeSecret {
			secret = append(secret, name)
			continue
		}
		data, err := json.Marshal(val)
		if err != nil {
			data = []byte(fmt.Sprint(val))
		}
		sum := sha256.Sum256(data)
		out[name] = "sha256:" + hex.EncodeToString(sum[:])
	}
	sort.Strings(secret)
	return out, secret
}

// checkpointState is the state to save after the checkpoint step at
// index of the plan's main steps.
func (e *Executor) checkpointState(plan *Plan, index int, nodes []string) (*CheckpointState, error) {
	ps := plan.Steps[index]
	c := ps.Step.Checkpoint
	st := &CheckpointState{Version: CheckpointVersion, Name: c.Name, RunID: e.runID, Procedure: plan.Procedure.ID, Taken: e.now().UTC(),
		Step: ps.Step.ID, Index: index, Nodes: nodes, Stateful: c.Stateful, Outputs: map[string]map[string]any{}}
	if e.env != nil {
		st.Environment = e.env.ID()
	}
	steps, err := DigestSteps(plan, index, e.resolver.Inputs)
	if err != nil {
		return nil, err
	}
	st.Steps = steps
	st.Inputs, st.SecretInputs = DigestInputs(plan.Procedure, e.resolver.Inputs)
	st.Values = DigestValues(plan, index, e.resolver, e.redactor)
	for _, p := range plan.Steps[:index] {
		raw := e.resolver.outputs[p.Step.ID]
		if len(raw) == 0 {
			continue
		}
		red := map[string]any{}
		for _, name := range sortedKeys(raw) {
			v := e.redactor.Value(raw[name])
			if !reflect.DeepEqual(v, raw[name]) {
				st.Unrecorded = append(st.Unrecorded, p.Step.ID+"."+name)
			}
			red[name] = v
		}
		st.Outputs[p.Step.ID] = red
	}
	for _, p := range plan.Steps[index+1:] {
		if p.Step.Checkpoint != nil {
			st.Later = append(st.Later, p.Step.Checkpoint.Name)
		}
	}
	return st, nil
}

// DigestValues returns the digests of the env and os values the plan's
// main steps up to and including the one at index refer to, in the order
// they are first referred to. A node fact, env.nodes.*, is the node's
// own, not the definition's, and is left out. A value that cannot be
// resolved is hashed as unset; one that holds a secret, as its reference.
func DigestValues(plan *Plan, index int, r *Resolver, red *Redactor) []ValueDigest {
	var out []ValueDigest
	seen := map[string]bool{}
	for _, ps := range plan.Steps[:index+1] {
		for _, ref := range templateRefs(ps.Step.Definition()) {
			ns, rest, _ := strings.Cut(ref, ".")
			if (ns != "env" && ns != "os") || seen[ref] || strings.HasPrefix(rest, procedure.ReservedEnvValue+".") {
				continue
			}
			seen[ref] = true
			out = append(out, digestValue(ref, ps.Step.ID, r, red))
		}
	}
	return out
}

func digestValue(ref, step string, r *Resolver, red *Redactor) ValueDigest {
	d := ValueDigest{Ref: ref, Step: step}
	v, err := r.lookup(ref)
	payload := "value:" + text(v)
	switch {
	case err != nil:
		payload = "unset"
	case red.String(text(v)) != text(v):
		d.Secret, payload = true, "secret:"+ref
	}
	sum := sha256.Sum256([]byte(payload))
	d.Digest = "sha256:" + hex.EncodeToString(sum[:])
	return d
}

// DigestSteps returns the digests of the plan's main steps up to and
// including the one at index, with inputs as bound.
func DigestSteps(plan *Plan, index int, inputs map[string]any) ([]StepDigest, error) {
	var out []StepDigest
	for _, p := range plan.Steps[:index+1] {
		d, err := DigestStep(plan.Procedure, p.Step, inputs, p.scriptPath())
		if err != nil {
			return nil, err
		}
		out = append(out, StepDigest{ID: p.Step.ID, Digest: d})
	}
	return out, nil
}

// scriptPath is the host path of a script step's script; "" for any
// other step.
func (ps *PlanStep) scriptPath() string {
	if ps.Step.Script == nil || ps.Call == nil {
		return ""
	}
	path, _ := ps.Call.Params["path"].(string)
	return path
}

// CheckpointObservation is what a checkpoint step observes: its name,
// nodes and whether it saved their memory, as its JSON document.
func CheckpointObservation(name string, nodes []string, stateful bool) *Observation {
	list := make([]any, 0, len(nodes))
	for _, n := range nodes {
		list = append(list, n)
	}
	return &Observation{Kind: "checkpoint", Document: map[string]any{"name": name, "nodes": list, "stateful": stateful}, HasDocument: true}
}
