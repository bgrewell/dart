package procedure

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/theory/jsonpath"
	"gopkg.in/yaml.v3"
)

// The shapes of names. IDs name procedures, suites, steps, outcomes and
// cases; names name inputs and outputs, which appear in {{...}}
// references; types name actions and assertions.
var (
	idPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	namePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
	typePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)
	// yamlLine finds the line in a yaml.v3 syntax error.
	yamlLine = regexp.MustCompile(`^yaml: line (\d+): (.*)$`)
)

// reservedOutcomes are run results DART reports itself, which a procedure
// cannot name as outcomes.
var reservedOutcomes = []string{"unclassified", "incomplete", "blocked"}

// The keys each mapping accepts.
var (
	procedureKeys  = []string{"version", "kind", "id", "title", "description", "tags", "inputs", "requires", "covers", "defaults", "sessions", "outcomes", "steps"}
	suiteKeys      = []string{"version", "kind", "id", "title", "description", "tags", "cases"}
	envKeys        = []string{"version", "kind", "id", "title", "description", "nodes", "docker", "lxd", "values"}
	inputKeys      = []string{"type", "description", "default", "example", "required", "enum"}
	stepKeys       = []string{"id", "title", "description", "action", "manual", "script", "checkpoint", "assert", "decide", "outputs", "capture", "documentation"}
	checkpointKeys = []string{"name", "nodes", "stateful"}
	decideKeys     = []string{"outcomes", "timeout"}
	outcomeKeys    = []string{"default", "description", "assert", "then"}
	manualKeys     = []string{"instructions", "confirm", "evidence", "timeout", "answers", "mutates", "destructive"}
	evidenceKeys   = []string{"type", "required"}
	scriptKeys     = []string{"run", "playwright", "target", "session", "timeout", "inputs", "retries", "retry_delay", "idempotent", "mutates", "destructive"}
	captureKeys    = []string{"screenshot", "files"}
	docKeys        = []string{"include"}
	defaultsKeys   = []string{"decide_timeout"}
	caseKeys       = []string{"id", "procedure", "inputs", "expect"}
	expectKeys     = []string{"outcome"}
	outputKeys     = []string{"path", "from"}
	// sessionTypePattern is the shape of a session type, such as http.
	sessionTypePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// Parse reads one definition file. It returns a nil document when the file
// is not a procedure or suite at all; issues say why when that is an
// error.
func Parse(path string, data []byte) (*Document, Issues) {
	var issues Issues
	p := &parser{reporter{file: path, issues: &issues}}
	root := p.document(data)
	if root == nil {
		return nil, issues
	}
	kind, ok := p.header(root)
	if !ok {
		return nil, issues
	}
	doc := &Document{Path: path, Kind: kind}
	switch kind {
	case KindProcedure:
		doc.Procedure = p.procedure(root)
	case KindSuite:
		doc.Suite = p.suite(root)
	case KindEnvironment:
		doc.Environment = p.environment(root, data)
	}
	return doc, issues
}

// peekKind returns the kind a file declares, and whether its version is
// the integer this package reads, without reporting anything, so a
// directory walk can tell definitions from other YAML.
func peekKind(data []byte) (kind Kind, hasKind, versionOne bool) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil || len(root.Content) == 0 {
		return "", false, false
	}
	n := resolve(root.Content[0])
	if n.Kind != yaml.MappingNode {
		return "", false, false
	}
	if v := lookup(n, "kind"); v != nil && v.Kind == yaml.ScalarNode {
		kind, hasKind = Kind(v.Value), true
	}
	if v := lookup(n, "version"); v != nil {
		versionOne = v.Kind == yaml.ScalarNode && v.Tag == "!!int" && v.Value == strconv.Itoa(Version)
	}
	return kind, hasKind, versionOne
}

type parser struct {
	reporter
}

// document parses the YAML and returns its top-level mapping.
func (p *parser) document(data []byte) *yaml.Node {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var root yaml.Node
	if err := dec.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			p.errorf(Position{}, "the file is empty")
			return nil
		}
		p.syntaxError(err)
		return nil
	}
	var next yaml.Node
	if err := dec.Decode(&next); err == nil {
		p.errorf(posOf(&next), "a definition file holds one YAML document; split the others into their own files")
	} else if !errors.Is(err, io.EOF) {
		p.syntaxError(err)
	}
	if len(root.Content) == 0 {
		p.errorf(Position{}, "the file is empty")
		return nil
	}
	n := resolve(root.Content[0])
	if n.Kind != yaml.MappingNode {
		p.errorf(posOf(n), "a definition must be a mapping with version, kind and id")
		return nil
	}
	p.expandMerges(n, map[*yaml.Node]bool{})
	return n
}

// expandMerges applies YAML merge keys (<<: *anchor) in place throughout
// the tree, so the rest of the parser sees plain mappings. Keys given
// explicitly win over merged ones, and an earlier merge wins over a later
// one, as the YAML merge key type defines.
func (p *parser) expandMerges(n *yaml.Node, seen map[*yaml.Node]bool) {
	n = resolve(n)
	if n == nil || seen[n] {
		return
	}
	seen[n] = true
	for _, c := range n.Content {
		p.expandMerges(c, seen)
	}
	if n.Kind != yaml.MappingNode {
		return
	}
	var own, merged []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Tag != "!!merge" {
			own = append(own, k, v)
			continue
		}
		v = resolve(v)
		sources := []*yaml.Node{v}
		if v.Kind == yaml.SequenceNode {
			sources = nil
			for _, item := range v.Content {
				sources = append(sources, resolve(item))
			}
		}
		for _, src := range sources {
			if src.Kind != yaml.MappingNode {
				p.errorf(posOf(k), "a merge key (<<) takes a mapping or a list of mappings, not %s", describeNode(src))
				continue
			}
			merged = append(merged, src.Content...)
		}
	}
	if merged == nil {
		return
	}
	have := map[string]bool{}
	for i := 0; i < len(own); i += 2 {
		have[own[i].Value] = true
	}
	for i := 0; i+1 < len(merged); i += 2 {
		if !have[merged[i].Value] {
			have[merged[i].Value] = true
			own = append(own, merged[i], merged[i+1])
		}
	}
	n.Content = own
}

// syntaxError reports a YAML syntax error at the line it names.
func (p *parser) syntaxError(err error) {
	msg := err.Error()
	if m := yamlLine.FindStringSubmatch(msg); m != nil {
		line, _ := strconv.Atoi(m[1]) // the pattern only matches digits
		p.errorf(Position{Line: line, Column: 1}, "invalid YAML: %s", m[2])
		return
	}
	p.errorf(Position{}, "invalid YAML: %s", strings.TrimPrefix(msg, "yaml: "))
}

// header checks version and kind, and returns the kind when the file is a
// definition this package reads.
func (p *parser) header(root *yaml.Node) (Kind, bool) {
	kindNode, versionNode := lookup(root, "kind"), lookup(root, "version")
	if kindNode == nil {
		at := posOf(root)
		if versionNode != nil {
			at = posOf(versionNode)
		}
		p.errorf(at, "missing kind: a definition declares kind: procedure or kind: suite")
		return "", false
	}
	kindStr, ok := p.str(kindNode, "kind")
	if !ok {
		return "", false
	}
	kind := Kind(kindStr)
	switch kind {
	case KindProcedure, KindSuite, KindEnvironment:
	default:
		p.errorf(posOf(kindNode), "unknown kind %q: use procedure, suite or environment", kindStr)
		return "", false
	}
	switch {
	case versionNode == nil:
		p.errorf(posOf(kindNode), "missing version: this DART reads version: %d", Version)
		return "", false
	case versionNode.Tag != "!!int":
		p.errorf(posOf(versionNode), "version must be the number %d", Version)
		return "", false
	case versionNode.Value != strconv.Itoa(Version):
		p.errorf(posOf(versionNode), "unsupported version %s: this DART reads version %d", versionNode.Value, Version)
		return "", false
	}
	return kind, true
}

func (p *parser) procedure(root *yaml.Node) *Procedure {
	f := p.mappingExt(root, "the procedure", procedureKeys, true)
	proc := &Procedure{Pos: posOf(root), root: root}
	proc.ID, proc.IDPos = p.requiredID(f, root, "id", "the procedure")
	proc.Title = p.requiredStr(f, root, "title", "the procedure")
	proc.Description = p.optStr(f, "description")
	proc.Tags = p.optStrList(f, "tags")
	if n := f.val["inputs"]; n != nil {
		proc.Inputs = p.inputs(n)
	}
	if n := f.val["requires"]; n != nil {
		proc.Requires = p.refList(n, "requires", false)
	}
	proc.Covers = p.optStrList(f, "covers")
	if n := f.val["defaults"]; n != nil {
		df := p.mapping(n, "defaults", defaultsKeys)
		if d := df.val["decide_timeout"]; d != nil {
			proc.Defaults.DecideTimeout, _ = p.duration(d, "defaults.decide_timeout", "")
		}
	}
	if n := f.val["sessions"]; n != nil {
		proc.Sessions = p.sessions(n)
	}
	if n := f.val["outcomes"]; n != nil {
		proc.OutcomesPos = posOf(f.key["outcomes"])
		proc.Outcomes = p.outcomes(n)
	} else {
		proc.Outcomes = []*Outcome{{Name: DefaultOutcomeName, Default: true, Implicit: true, Pos: proc.Pos}}
	}
	if n := f.val["steps"]; n != nil {
		proc.Steps = p.steps(n, "steps", false)
		if len(proc.Steps) == 0 && resolve(n).Kind == yaml.SequenceNode {
			p.errorf(posOf(n), "steps is empty: a procedure has at least one step")
		}
	} else {
		p.errorf(posOf(root), "the procedure is missing steps")
	}
	return proc
}

func (p *parser) suite(root *yaml.Node) *Suite {
	f := p.mappingExt(root, "the suite", suiteKeys, true)
	s := &Suite{Pos: posOf(root), root: root}
	s.ID, s.IDPos = p.requiredID(f, root, "id", "the suite")
	s.Title = p.optStr(f, "title")
	s.Description = p.optStr(f, "description")
	s.Tags = p.optStrList(f, "tags")
	n := f.val["cases"]
	if n == nil {
		p.errorf(posOf(root), "the suite is missing cases")
		return s
	}
	n = resolve(n)
	if n.Kind != yaml.SequenceNode {
		p.errorf(posOf(n), "cases must be a list")
		return s
	}
	if len(n.Content) == 0 {
		p.errorf(posOf(n), "cases is empty: a suite has at least one case")
	}
	for _, item := range n.Content {
		if c := p.suiteCase(item); c != nil {
			s.Cases = append(s.Cases, c)
		}
	}
	return s
}

// environment reads an environment's own keys, leaving the legacy blocks
// as they are.
func (p *parser) environment(root *yaml.Node, data []byte) *Environment {
	f := p.mappingExt(root, "the environment", envKeys, true)
	e := &Environment{Pos: posOf(root), root: root, Data: data, Blocks: map[string]*yaml.Node{}}
	e.ID, e.IDPos = p.requiredID(f, root, "id", "the environment")
	e.Title = p.optStr(f, "title")
	e.Description = p.optStr(f, "description")
	for _, k := range EnvironmentBlocks {
		if n := f.val[k]; n != nil {
			e.Blocks[k] = n
		}
	}
	if n := f.val["values"]; n != nil {
		n = resolve(n)
		if n.Kind != yaml.MappingNode {
			p.errorf(posOf(n), "values must be a mapping of names to values, not %s", describeNode(n))
			return e
		}
		p.checkDuplicates(n, "values")
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], resolve(n.Content[i+1])
			switch {
			case !namePattern.MatchString(k.Value):
				p.errorf(posOf(k), "value name %q must start with a letter or _ and hold only letters, digits, _ and -", k.Value)
				continue
			case k.Value == ReservedEnvValue:
				p.errorf(posOf(k), "value name %q is reserved for node facts, env.nodes.<node>.<fact>", k.Value)
				continue
			case v.Kind != yaml.ScalarNode || v.Tag == "!!null":
				p.errorf(posOf(v), "value %q must be a string, number or boolean, not %s", k.Value, describeNode(v))
				continue
			}
			e.Values = append(e.Values, &EnvValue{Name: k.Value, Value: v.Value, Pos: posOf(k), node: v})
		}
	}
	return e
}

func (p *parser) suiteCase(n *yaml.Node) *Case {
	n = resolve(n)
	if n.Kind != yaml.MappingNode {
		p.errorf(posOf(n), "a case must be a mapping with id and procedure")
		return nil
	}
	f := p.mapping(n, "the case", caseKeys)
	c := &Case{Pos: posOf(n)}
	c.ID, c.IDPos = p.requiredID(f, n, "id", "the case")
	what := fmt.Sprintf("case %q", c.ID)
	if pn := f.val["procedure"]; pn != nil {
		if v, ok := p.str(pn, what+" procedure"); ok {
			c.Procedure = Ref{Value: v, Pos: posOf(pn)}
		}
	} else {
		p.errorf(posOf(n), "%s is missing procedure", what)
	}
	if in := f.val["inputs"]; in != nil {
		in = resolve(in)
		if in.Kind != yaml.MappingNode {
			p.errorf(posOf(in), "inputs of %s must be a mapping of input names to values", what)
		} else {
			p.checkDuplicates(in, "inputs of "+what)
			for i := 0; i+1 < len(in.Content); i += 2 {
				k, v := in.Content[i], resolve(in.Content[i+1])
				var val any
				if err := v.Decode(&val); err != nil {
					p.errorf(posOf(v), "input %q of %s: %v", k.Value, what, err)
					continue
				}
				c.Inputs = append(c.Inputs, CaseInput{Name: k.Value, Value: val, Pos: posOf(k), node: v})
			}
		}
	}
	if en := f.val["expect"]; en != nil {
		ef := p.mapping(en, "expect of "+what, expectKeys)
		if on := ef.val["outcome"]; on != nil {
			if v, ok := p.str(on, "expect.outcome of "+what); ok {
				c.Expect = &Expect{Outcome: Ref{Value: v, Pos: posOf(on)}}
			}
		} else if ef.val != nil {
			p.errorf(posOf(f.key["expect"]), "expect of %s is missing outcome", what)
		}
	}
	return c
}

func (p *parser) inputs(n *yaml.Node) []*Input {
	n = resolve(n)
	if n.Kind != yaml.MappingNode {
		p.errorf(posOf(n), "inputs must be a mapping of input names to their definitions")
		return nil
	}
	p.checkDuplicates(n, "inputs")
	var inputs []*Input
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if !namePattern.MatchString(k.Value) {
			p.errorf(posOf(k), "input name %q must start with a letter or _ and hold only letters, digits, _ and -", k.Value)
		}
		inputs = append(inputs, p.input(k.Value, k, v))
	}
	return inputs
}

func (p *parser) input(name string, key, n *yaml.Node) *Input {
	what := fmt.Sprintf("input %q", name)
	in := &Input{Name: name, Pos: posOf(key)}
	f := p.mapping(n, what, inputKeys)
	if f.val == nil {
		return in
	}
	if tn := f.val["type"]; tn != nil {
		if t, ok := p.str(tn, "type of "+what); ok {
			switch InputType(t) {
			case TypeString, TypeInteger, TypeNumber, TypeBoolean, TypeSecret:
				in.Type = InputType(t)
			default:
				p.errorf(posOf(tn), "%s has unknown type %q: use string, integer, number, boolean or secret", what, t)
			}
		}
	} else {
		p.errorf(posOf(key), "%s is missing type", what)
	}
	in.Description = p.optStr(f, "description")
	typed := in.Type != ""
	if dn := f.val["default"]; dn != nil {
		in.HasDefault = true
		if in.Type == TypeSecret {
			p.errorf(posOf(f.key["default"]), "%s is a secret and cannot have a default: secrets are never written in plain text", what)
		} else if typed && p.typedValue(in.Type, dn, "the default of "+what) {
			in.Default = decode(dn)
		}
	}
	if en := f.val["example"]; en != nil {
		in.HasExample = true
		if typed && p.typedValue(in.Type, en, "the example of "+what) {
			in.Example = decode(en)
		}
	}
	in.Required = !in.HasDefault
	if rn := f.val["required"]; rn != nil {
		if b, ok := p.boolean(rn, "required of "+what); ok {
			in.Required = b
		}
	}
	if en := f.val["enum"]; en != nil {
		en = resolve(en)
		switch {
		case en.Kind != yaml.SequenceNode:
			p.errorf(posOf(en), "enum of %s must be a list of values", what)
		case len(en.Content) == 0:
			p.errorf(posOf(en), "enum of %s is empty", what)
		case in.Type == TypeSecret:
			p.errorf(posOf(f.key["enum"]), "%s is a secret and cannot have an enum: it would list secret values in plain text", what)
		default:
			for _, item := range en.Content {
				if typed && p.typedValue(in.Type, item, "an enum value of "+what) {
					in.Enum = append(in.Enum, decode(item))
				}
			}
		}
	}
	if len(in.Enum) > 0 {
		if in.HasDefault && in.Default != nil && !inEnum(in.Type, in.Enum, in.Default) {
			p.errorf(posOf(f.val["default"]), "the default of %s is not one of its enum values", what)
		}
		if in.HasExample && in.Example != nil && !inEnum(in.Type, in.Enum, in.Example) {
			p.errorf(posOf(f.val["example"]), "the example of %s is not one of its enum values", what)
		}
	}
	return in
}

// typedValue reports, and returns false, when n is not a value of type t.
func (p *parser) typedValue(t InputType, n *yaml.Node, what string) bool {
	if err := checkValue(t, resolve(n)); err != nil {
		p.errorf(posOf(n), "%s %v", what, err)
		return false
	}
	return true
}

// checkValue returns an error when n is not a value of type t.
func checkValue(t InputType, n *yaml.Node) error {
	got := describeNode(n)
	ok := false
	if n.Kind == yaml.ScalarNode {
		switch t {
		case TypeString, TypeSecret:
			ok = n.Tag == "!!str"
		case TypeInteger:
			ok = n.Tag == "!!int"
		case TypeNumber:
			ok = n.Tag == "!!int" || n.Tag == "!!float"
		case TypeBoolean:
			ok = n.Tag == "!!bool"
		}
	}
	if ok {
		return nil
	}
	want := map[InputType]string{
		TypeString: "a string", TypeSecret: "a string", TypeInteger: "an integer",
		TypeNumber: "a number", TypeBoolean: "true or false",
	}[t]
	return fmt.Errorf("must be %s (the input's type is %s), not %s", want, t, got)
}

// describeNode names what a node holds, for messages.
func describeNode(n *yaml.Node) string {
	switch n.Kind {
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a list"
	}
	switch n.Tag {
	case "!!str":
		return "a string"
	case "!!int":
		return "an integer"
	case "!!float":
		return "a number"
	case "!!bool":
		return "a boolean"
	case "!!null":
		return "null"
	}
	return n.Tag
}

// inEnum reports whether v is one of enum, comparing numbers by value.
func inEnum(t InputType, enum []any, v any) bool {
	for _, e := range enum {
		if sameValue(t, e, v) {
			return true
		}
	}
	return false
}

func sameValue(t InputType, a, b any) bool {
	if t == TypeNumber {
		x, okX := toFloat(a)
		y, okY := toFloat(b)
		return okX && okY && x == y
	}
	return a == b
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// decode returns a node's value; a node that cannot be decoded gives nil.
func decode(n *yaml.Node) any {
	var v any
	if err := resolve(n).Decode(&v); err != nil {
		return nil
	}
	return v
}

func (p *parser) outcomes(n *yaml.Node) []*Outcome {
	n = resolve(n)
	if n.Kind != yaml.MappingNode {
		p.errorf(posOf(n), "outcomes must be a mapping of outcome names to their definitions")
		return nil
	}
	p.checkDuplicates(n, "outcomes")
	if len(n.Content) == 0 {
		p.errorf(posOf(n), "outcomes is empty: leave it out for the single outcome %q, or name one outcome default: true", DefaultOutcomeName)
	}
	var out []*Outcome
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], resolve(n.Content[i+1])
		o := &Outcome{Name: k.Value, Pos: posOf(k)}
		switch {
		case !idPattern.MatchString(k.Value):
			p.errorf(posOf(k), "outcome name %q must be lowercase letters, digits, ., _ and -, starting with a letter or digit", k.Value)
		case contains(reservedOutcomes, k.Value):
			p.errorf(posOf(k), "outcome name %q is reserved: DART reports a run as %s itself", k.Value, k.Value)
		}
		out = append(out, o)
		if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
			continue
		}
		what := fmt.Sprintf("outcome %q", o.Name)
		f := p.mapping(v, what, outcomeKeys)
		if dn := f.val["default"]; dn != nil {
			o.Default, _ = p.boolean(dn, "default of "+what)
		}
		o.Description = p.optStr(f, "description")
		if an := f.val["assert"]; an != nil {
			o.Assert = p.calls(an, "assert of "+what, "assertion")
		}
		if tn := f.val["then"]; tn != nil {
			o.Then = p.steps(tn, "then of "+what, true)
		}
	}
	return out
}

func (p *parser) steps(n *yaml.Node, what string, then bool) []*Step {
	n = resolve(n)
	if n.Kind != yaml.SequenceNode {
		p.errorf(posOf(n), "%s must be a list of steps", what)
		return nil
	}
	var steps []*Step
	for _, item := range n.Content {
		if s := p.step(item, then); s != nil {
			steps = append(steps, s)
		}
	}
	return steps
}

func (p *parser) step(n *yaml.Node, then bool) *Step {
	n = resolve(n)
	if n.Kind != yaml.MappingNode {
		p.errorf(posOf(n), "a step must be a mapping with id, title and one of action, manual or script")
		return nil
	}
	f := p.mapping(n, "the step", stepKeys)
	s := &Step{Pos: posOf(n), node: n}
	s.ID, s.IDPos = p.requiredID(f, n, "id", "the step")
	what := fmt.Sprintf("step %q", s.ID)
	s.Title = p.requiredStr(f, n, "title", what)
	s.Description = p.optStr(f, "description")

	var kinds []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		switch k := n.Content[i].Value; k {
		case "action", "manual", "script", "checkpoint":
			if len(kinds) > 0 {
				p.errorf(posOf(n.Content[i]), "%s has both %s and %s: a step does exactly one", what, kinds[0], k)
			}
			kinds = append(kinds, k)
		}
	}
	if len(kinds) == 0 {
		p.errorf(posOf(n), "%s needs one of action, manual, script or checkpoint", what)
	}
	if an := f.val["action"]; an != nil {
		s.Action = p.call(an, "the action of "+what, "action", f.key["action"])
	}
	if mn := f.val["manual"]; mn != nil {
		s.Manual = p.manual(mn, f.key["manual"], what)
	}
	if sn := f.val["script"]; sn != nil {
		s.Script = p.script(sn, f.key["script"], what)
	}
	if cn := f.val["checkpoint"]; cn != nil {
		if then {
			p.errorf(posOf(f.key["checkpoint"]), "%s is a then: step and cannot be a checkpoint: a run resumes only along its main steps", what)
		} else {
			s.Checkpoint = p.checkpoint(cn, f.key["checkpoint"], what)
		}
	}
	if an := f.val["assert"]; an != nil {
		s.Assert = p.calls(an, "assert of "+what, "assertion")
	}
	if dn := f.val["decide"]; dn != nil {
		if then {
			p.errorf(posOf(f.key["decide"]), "%s is a then: step and cannot decide: an outcome ends the run, so its steps cannot lead to another", what)
		} else {
			s.Decide = p.decide(dn, f.key["decide"], what)
		}
	}
	if on := f.val["outputs"]; on != nil {
		s.Outputs = p.outputs(on, what)
	}
	if cn := f.val["capture"]; cn != nil {
		s.Capture = p.capture(cn, what)
	}
	if dn := f.val["documentation"]; dn != nil {
		df := p.mapping(dn, "documentation of "+what, docKeys)
		s.Documentation = &Documentation{}
		if in := df.val["include"]; in != nil {
			if b, ok := p.boolean(in, "documentation.include of "+what); ok {
				s.Documentation.Include = &b
			}
		}
	}
	return s
}

func (p *parser) calls(n *yaml.Node, what, noun string) []*Call {
	n = resolve(n)
	if n.Kind != yaml.SequenceNode {
		p.errorf(posOf(n), "%s must be a list of %ss", what, noun)
		return nil
	}
	var calls []*Call
	for _, item := range n.Content {
		if c := p.call(item, "an "+noun+" in "+what, noun, nil); c != nil {
			calls = append(calls, c)
		}
	}
	return calls
}

// call reads an action or an assertion: a type and its parameters.
// call reads an action or an assertion: a type and its parameters. A
// missing type is reported at at, the key the call hangs from, when it has
// one.
func (p *parser) call(n *yaml.Node, what, noun string, at *yaml.Node) *Call {
	n = resolve(n)
	if n.Kind != yaml.MappingNode {
		p.errorf(posOf(n), "%s must be a mapping with a type, such as {type: http.request, ...}", what)
		return nil
	}
	p.checkDuplicates(n, what)
	c := &Call{Pos: posOf(n), Node: n, Params: map[string]any{}}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Value == "type" {
			c.TypePos = posOf(v)
			if t, ok := p.str(v, "the type of "+what); ok {
				if !typePattern.MatchString(t) {
					p.errorf(posOf(v), "%s type %q must be a dotted lowercase name, such as http.request", noun, t)
				}
				c.Type = t
			}
			continue
		}
		c.Params[k.Value] = decode(v)
	}
	if c.TypePos == (Position{}) {
		missingAt := posOf(n)
		if at != nil {
			missingAt = posOf(at)
		}
		p.errorf(missingAt, "%s is missing type", what)
	}
	return c
}

func (p *parser) decide(n, key *yaml.Node, what string) *Decide {
	n = resolve(n)
	d := &Decide{Pos: posOf(n)}
	list := n
	if n.Kind == yaml.MappingNode {
		f := p.mapping(n, "decide of "+what, decideKeys)
		list = f.val["outcomes"]
		if list == nil {
			p.errorf(posOf(key), "decide of %s is missing outcomes", what)
			return d
		}
		if tn := f.val["timeout"]; tn != nil {
			d.Timeout, _ = p.duration(tn, "decide.timeout", " of "+what)
		}
	} else if n.Kind != yaml.SequenceNode {
		p.errorf(posOf(n), "decide of %s must be a list of outcomes, or {outcomes: [...], timeout: 30s}", what)
		return d
	}
	d.Outcomes = p.refList(list, "decide of "+what, true)
	if len(d.Outcomes) == 0 && resolve(list).Kind == yaml.SequenceNode {
		p.errorf(posOf(list), "decide of %s lists no outcomes", what)
	}
	return d
}

func (p *parser) outputs(n *yaml.Node, what string) []Output {
	n = resolve(n)
	if n.Kind != yaml.MappingNode {
		p.errorf(posOf(n), "outputs of %s must be a mapping of names to JSONPath expressions", what)
		return nil
	}
	p.checkDuplicates(n, "outputs of "+what)
	var out []Output
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], resolve(n.Content[i+1])
		if !namePattern.MatchString(k.Value) {
			p.errorf(posOf(k), "output name %q must start with a letter or _ and hold only letters, digits, _ and -", k.Value)
		}
		o := Output{Name: k.Value, Pos: posOf(k)}
		of := fmt.Sprintf("output %q of %s", k.Value, what)
		pathNode := v
		if v.Kind == yaml.MappingNode {
			// The long form: {path: $.status, from: response}
			f := p.mapping(v, of, outputKeys)
			pathNode = f.val["path"]
			if pathNode == nil {
				p.errorf(posOf(v), "%s is missing path", of)
				continue
			}
			if fn := f.val["from"]; fn != nil {
				o.FromPos = posOf(fn)
				if from, ok := p.str(fn, "from of "+of); ok {
					if _, known := OutputViews[from]; !known {
						p.errorf(posOf(fn), "from of %s must be %s, or left out to read the action's JSON document", of, strings.Join(outputViewNames(), " or "))
					}
					o.From = from
				}
			}
		}
		path, ok := p.str(pathNode, of)
		if !ok {
			continue
		}
		if !strings.HasPrefix(path, "$") {
			p.errorf(posOf(pathNode), "%s must be a JSONPath expression starting with $, such as $.ready_at", of)
		} else if _, err := jsonpath.Parse(path); err != nil {
			p.errorf(posOf(pathNode), "%s is not a valid JSONPath expression: %v", of, err)
		}
		o.Path = path
		out = append(out, o)
	}
	return out
}

// outputViewNames returns the names of the output views, sorted.
func outputViewNames() []string {
	names := make([]string, 0, len(OutputViews))
	for k := range OutputViews {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// sessions reads the procedure's sessions: a mapping of session names to
// a type and its parameters.
func (p *parser) sessions(n *yaml.Node) []*Session {
	n = resolve(n)
	if n.Kind != yaml.MappingNode {
		p.errorf(posOf(n), "sessions must be a mapping of session names to sessions, such as {api: {type: http, base_url: ...}}")
		return nil
	}
	p.checkDuplicates(n, "sessions")
	var out []*Session
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], resolve(n.Content[i+1])
		if !namePattern.MatchString(k.Value) {
			p.errorf(posOf(k), "session name %q must start with a letter or _ and hold only letters, digits, _ and -", k.Value)
		}
		what := fmt.Sprintf("session %q", k.Value)
		if v.Kind != yaml.MappingNode {
			p.errorf(posOf(v), "%s must be a mapping with a type, such as {type: http, base_url: ...}", what)
			continue
		}
		p.checkDuplicates(v, what)
		s := &Session{Name: k.Value, Node: v, Pos: posOf(k), Params: map[string]any{}}
		for j := 0; j+1 < len(v.Content); j += 2 {
			pk, pv := v.Content[j], v.Content[j+1]
			if pk.Value == "type" {
				s.TypePos = posOf(pv)
				if t, ok := p.str(pv, "the type of "+what); ok {
					if !sessionTypePattern.MatchString(t) {
						p.errorf(posOf(pv), "%s type %q must be a lowercase name, such as http", what, t)
					}
					s.Type = t
				}
				continue
			}
			s.Params[pk.Value] = decode(pv)
		}
		if s.TypePos == (Position{}) {
			p.errorf(posOf(k), "%s is missing type", what)
		}
		out = append(out, s)
	}
	return out
}

func (p *parser) capture(n *yaml.Node, what string) *Capture {
	f := p.mapping(n, "capture of "+what, captureKeys)
	c := &Capture{Pos: posOf(n)}
	if sn := f.val["screenshot"]; sn != nil {
		c.Screenshot = p.screenshot(sn, what)
	}
	if fn := f.val["files"]; fn != nil {
		for _, r := range p.refList(fn, "capture.files of "+what, true) {
			c.Files = append(c.Files, r.Value)
		}
	}
	return c
}

// screenshot parses capture.screenshot: a name, or a mapping with a name
// and the screenshot's parameters.
func (p *parser) screenshot(n *yaml.Node, what string) *Screenshot {
	n = resolve(n)
	sc := &Screenshot{Call: &Call{Type: CaptureScreenshot, Pos: posOf(n), TypePos: posOf(n), Params: map[string]any{}}}
	nameNode := n
	if n.Kind == yaml.MappingNode {
		p.checkDuplicates(n, "capture.screenshot of "+what)
		sc.Call.Node = n
		nameNode = nil
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Value == "name" {
				nameNode = v
				continue
			}
			sc.Call.Params[k.Value] = decode(v)
		}
		if nameNode == nil {
			p.errorf(posOf(n), "capture.screenshot of %s is missing name", what)
			return sc
		}
	}
	v, ok := p.str(nameNode, "capture.screenshot of "+what)
	if !ok {
		return sc
	}
	sc.Name, sc.NamePos = v, posOf(nameNode)
	if !idPattern.MatchString(v) {
		p.errorf(posOf(nameNode), "screenshot name %q must be lowercase letters, digits, ., _ and -, starting with a letter or digit", v)
	}
	return sc
}

// checkpoint reads a checkpoint: its name, the nodes it snapshots, and
// whether it saves their memory.
func (p *parser) checkpoint(n, key *yaml.Node, what string) *Checkpoint {
	f := p.mapping(n, "checkpoint of "+what, checkpointKeys)
	c := &Checkpoint{Pos: posOf(n)}
	if f.val == nil {
		return c
	}
	c.Name = p.requiredStr(f, key, "name", "checkpoint of "+what)
	if nn := f.val["name"]; nn != nil {
		c.NamePos = posOf(nn)
	}
	if nn := f.val["nodes"]; nn != nil {
		c.Nodes = p.refList(nn, "checkpoint.nodes of "+what, true)
		if len(c.Nodes) == 0 && resolve(nn).Kind == yaml.SequenceNode {
			p.errorf(posOf(nn), "checkpoint.nodes of %s is empty: name the nodes to snapshot", what)
		}
	} else {
		p.errorf(posOf(key), "checkpoint of %s is missing nodes: name the environment's nodes to snapshot", what)
	}
	if b := p.optBool(f, "stateful", "checkpoint.stateful of "+what); b != nil {
		c.Stateful = *b
	}
	return c
}

func (p *parser) manual(n, key *yaml.Node, what string) *Manual {
	f := p.mapping(n, "manual of "+what, manualKeys)
	m := &Manual{Pos: posOf(n)}
	if f.val == nil {
		return m
	}
	m.Instructions = p.requiredStr(f, key, "instructions", "manual of "+what)
	m.Confirm = p.optStr(f, "confirm")
	if tn := f.val["timeout"]; tn != nil {
		m.Timeout, _ = p.duration(tn, "manual.timeout", " of "+what)
	}
	if en := f.val["evidence"]; en != nil {
		en = resolve(en)
		if en.Kind != yaml.SequenceNode {
			p.errorf(posOf(en), "manual.evidence of %s must be a list", what)
		} else {
			for _, item := range en.Content {
				ef := p.mapping(item, "evidence of "+what, evidenceKeys)
				if ef.val == nil {
					continue
				}
				ev := Evidence{Pos: posOf(item)}
				ev.Type = p.requiredStr(ef, resolve(item), "type", "evidence of "+what)
				if rn := ef.val["required"]; rn != nil {
					ev.Required, _ = p.boolean(rn, "evidence.required of "+what)
				}
				m.Evidence = append(m.Evidence, ev)
			}
		}
	}
	if an := f.val["answers"]; an != nil {
		an = resolve(an)
		if an.Kind != yaml.MappingNode {
			p.errorf(posOf(an), "manual.answers of %s must be a mapping of answers to outcomes, such as {\"no\": install-failed}", what)
		} else {
			p.checkDuplicates(an, "manual.answers of "+what)
			for i := 0; i+1 < len(an.Content); i += 2 {
				k, v := an.Content[i], an.Content[i+1]
				if k.Value == "" {
					p.errorf(posOf(k), "manual.answers of %s has an empty answer", what)
				}
				if o, ok := p.str(v, fmt.Sprintf("the outcome for answer %q of %s", k.Value, what)); ok {
					m.Answers = append(m.Answers, Answer{Answer: k.Value, Outcome: Ref{Value: o, Pos: posOf(v)}, Pos: posOf(k)})
				}
			}
		}
	}
	m.Mutates = p.optBool(f, "mutates", "manual.mutates of "+what)
	m.Destructive = p.optBool(f, "destructive", "manual.destructive of "+what)
	return m
}

func (p *parser) script(n, key *yaml.Node, what string) *Script {
	f := p.mapping(n, "script of "+what, scriptKeys)
	s := &Script{Pos: posOf(n)}
	if f.val == nil {
		return s
	}
	s.Run = p.optStr(f, "run")
	if rn := f.val["run"]; rn != nil {
		s.RunPos = posOf(rn)
	}
	s.Playwright = p.optStr(f, "playwright")
	if pn := f.val["playwright"]; pn != nil {
		s.PlaywrightPos = posOf(pn)
	}
	switch _, hasRun := f.val["run"]; {
	case hasRun && f.val["playwright"] != nil:
		p.errorf(posOf(f.key["playwright"]), "script of %s has both run and playwright: give exactly one", what)
	case !hasRun && f.val["playwright"] == nil:
		p.errorf(posOf(key), "script of %s needs run or playwright", what)
	}
	s.Target = p.optStr(f, "target")
	if tn := f.val["target"]; tn != nil {
		s.TargetPos = posOf(tn)
	}
	s.Session = p.optStr(f, "session")
	if sn := f.val["session"]; sn != nil {
		s.SessionPos = posOf(sn)
	}
	if tn := f.val["timeout"]; tn != nil {
		s.Timeout, _ = p.duration(tn, "script.timeout", " of "+what)
	}
	if rn := f.val["retries"]; rn != nil {
		rn = resolve(rn)
		s.RetriesPos = posOf(rn)
		n, err := strconv.Atoi(rn.Value)
		if rn.Kind != yaml.ScalarNode || rn.Tag != "!!int" || err != nil || n < 0 {
			p.errorf(posOf(rn), "script.retries of %s must be a whole number, 0 or more", what)
		} else {
			s.Retries = n
		}
	}
	if dn := f.val["retry_delay"]; dn != nil {
		s.RetryDelay, _ = p.duration(dn, "script.retry_delay", " of "+what)
	}
	if in := f.val["inputs"]; in != nil {
		in = resolve(in)
		if in.Kind != yaml.MappingNode {
			p.errorf(posOf(in), "script.inputs of %s must be a mapping", what)
		} else {
			p.checkDuplicates(in, "script.inputs of "+what)
			s.Inputs = map[string]any{}
			for i := 0; i+1 < len(in.Content); i += 2 {
				s.Inputs[in.Content[i].Value] = decode(in.Content[i+1])
			}
		}
	}
	s.Idempotent = p.optBool(f, "idempotent", "script.idempotent of "+what)
	s.Mutates = p.optBool(f, "mutates", "script.mutates of "+what)
	s.Destructive = p.optBool(f, "destructive", "script.destructive of "+what)
	for _, flag := range []struct {
		name string
		val  *bool
	}{{"idempotent", s.Idempotent}, {"mutates", s.Mutates}, {"destructive", s.Destructive}} {
		if flag.val == nil && f.val[flag.name] == nil {
			p.errorf(posOf(key), "script of %s is missing the safety flag %s: script steps declare idempotent, mutates and destructive, as DART cannot infer them", what, flag.name)
		}
	}
	return s
}

// fields are a mapping's values and keys by name.
type fields struct {
	val map[string]*yaml.Node
	key map[string]*yaml.Node
}

// mapping reads n as a mapping that accepts the allowed keys, reporting a
// non-mapping, duplicate keys and unknown keys. It returns empty fields
// when n is not a mapping.
func (p *parser) mapping(n *yaml.Node, what string, allowed []string) fields {
	return p.mappingExt(n, what, allowed, false)
}

// mappingExt is mapping that, with extensions set, also accepts and
// ignores keys starting with x-. A document's top level allows them, as a
// place to define YAML anchors.
func (p *parser) mappingExt(n *yaml.Node, what string, allowed []string, extensions bool) fields {
	n = resolve(n)
	if n.Kind != yaml.MappingNode {
		p.errorf(posOf(n), "%s must be a mapping, not %s", what, describeNode(n))
		return fields{}
	}
	f := fields{val: map[string]*yaml.Node{}, key: map[string]*yaml.Node{}}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if _, dup := f.key[k.Value]; dup {
			p.errorf(posOf(k), "duplicate key %q in %s", k.Value, what)
			continue
		}
		f.key[k.Value] = k
		if extensions && strings.HasPrefix(k.Value, "x-") {
			continue
		}
		if !contains(allowed, k.Value) {
			p.errorf(posOf(k), "unknown key %q in %s (allowed: %s)", k.Value, what, strings.Join(allowed, ", "))
			continue
		}
		f.val[k.Value] = v
	}
	return f
}

// checkDuplicates reports keys that appear twice in a free-form mapping.
func (p *parser) checkDuplicates(n *yaml.Node, what string) {
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if seen[k.Value] {
			p.errorf(posOf(k), "duplicate key %q in %s", k.Value, what)
		}
		seen[k.Value] = true
	}
}

// str reads a string scalar.
func (p *parser) str(n *yaml.Node, what string) (string, bool) {
	n = resolve(n)
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		p.errorf(posOf(n), "%s must be a string, not %s", what, describeNode(n))
		return "", false
	}
	return n.Value, true
}

func (p *parser) boolean(n *yaml.Node, what string) (bool, bool) {
	n = resolve(n)
	if n.Kind != yaml.ScalarNode || n.Tag != "!!bool" {
		p.errorf(posOf(n), "%s must be true or false, not %s", what, describeNode(n))
		return false, false
	}
	return n.Value == "true", true
}

// duration reads a positive Go duration such as 30s, 15m or 2h. field
// names the key, such as script.timeout, and of the step it belongs to,
// such as ` of step "s"`, or is empty.
func (p *parser) duration(n *yaml.Node, field, of string) (time.Duration, bool) {
	n = resolve(n)
	if n.Kind == yaml.ScalarNode && (n.Tag == "!!int" || n.Tag == "!!float") {
		p.errorf(posOf(n), "%s %q%s has no unit: use a duration such as %ss, %sm or %sh", field, n.Value, of, n.Value, n.Value, n.Value)
		return 0, false
	}
	s, ok := p.str(n, field+of)
	if !ok {
		return 0, false
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		p.errorf(posOf(n), "%s %q%s is not a duration: use a number and a unit, such as 30s, 15m or 2h", field, s, of)
		return 0, false
	}
	if d <= 0 {
		p.errorf(posOf(n), "%s %q%s must be longer than zero", field, s, of)
		return 0, false
	}
	return d, true
}

// refList reads a list of strings; nonEmpty rejects empty strings.
func (p *parser) refList(n *yaml.Node, what string, nonEmpty bool) []Ref {
	n = resolve(n)
	if n.Kind != yaml.SequenceNode {
		p.errorf(posOf(n), "%s must be a list", what)
		return nil
	}
	var out []Ref
	for _, item := range n.Content {
		v, ok := p.str(item, "an entry of "+what)
		if !ok {
			continue
		}
		if nonEmpty && v == "" {
			p.errorf(posOf(item), "%s has an empty entry", what)
			continue
		}
		out = append(out, Ref{Value: v, Pos: posOf(item)})
	}
	return out
}

func (p *parser) requiredID(f fields, n *yaml.Node, key, what string) (string, Position) {
	v := f.val[key]
	if v == nil {
		if f.val != nil {
			p.errorf(posOf(n), "%s is missing %s", what, key)
		}
		return "", posOf(n)
	}
	s, ok := p.str(v, what+" "+key)
	if !ok {
		return "", posOf(v)
	}
	if !idPattern.MatchString(s) {
		p.errorf(posOf(v), "%s %s %q must be lowercase letters, digits, ., _ and -, starting with a letter or digit", what, key, s)
	}
	return s, posOf(v)
}

func (p *parser) requiredStr(f fields, n *yaml.Node, key, what string) string {
	v := f.val[key]
	if v == nil {
		if f.val != nil {
			p.errorf(posOf(n), "%s is missing %s", what, key)
		}
		return ""
	}
	s, ok := p.str(v, what+" "+key)
	if ok && strings.TrimSpace(s) == "" {
		p.errorf(posOf(v), "%s %s is empty", what, key)
	}
	return s
}

func (p *parser) optStr(f fields, key string) string {
	v := f.val[key]
	if v == nil {
		return ""
	}
	s, _ := p.str(v, key)
	return s
}

func (p *parser) optStrList(f fields, key string) []string {
	v := f.val[key]
	if v == nil {
		return nil
	}
	var out []string
	for _, r := range p.refList(v, key, true) {
		out = append(out, r.Value)
	}
	return out
}

func (p *parser) optBool(f fields, key, what string) *bool {
	v := f.val[key]
	if v == nil {
		return nil
	}
	b, ok := p.boolean(v, what)
	if !ok {
		return nil
	}
	return &b
}

// resolve follows an alias to the node it names.
func resolve(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

// lookup returns the value of key in mapping n, or nil.
func lookup(n *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return resolve(n.Content[i+1])
		}
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
