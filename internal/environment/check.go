package environment

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/procedure"
	"github.com/bgrewell/dart/pkg/nodetypes"
	"gopkg.in/yaml.v3"
)

// LocalNode is the node procedures run on when they name no target. An
// environment has it implicitly unless it defines a node of that name,
// which must then be of type local.
const LocalNode = "local"

// Checker checks environments' nodes, docker and lxd blocks with the
// legacy configuration reader and the checks --check makes, which need no
// connection. It implements procedure.EnvironmentChecker.
type Checker struct{}

// CheckEnvironment returns every problem with env's legacy blocks.
func (Checker) CheckEnvironment(path string, env *procedure.Environment) procedure.Issues {
	if hasReferences(env) {
		// Reported by dart validate already; the legacy reader would
		// substitute them by other rules
		return nil
	}
	cfg, err := Configuration(path, env)
	if err != nil {
		return procedure.Issues{issue(path, err)}
	}
	var issues procedure.Issues
	if err := nodetypes.ValidateNodeSet(cfg.Nodes, nodetypes.NodeSetOptions{HasLxdPlatform: cfg.Lxd != nil}); err != nil {
		issues = append(issues, issue(path, err))
	}
	for _, n := range cfg.Nodes {
		switch {
		case !nodetypes.IsKnownNodeType(n.Type):
			issues = append(issues, issue(path, &config.ConfigError{Message: fmt.Sprintf("unknown node type %q", n.Type), Location: n.TypeLoc}))
			continue
		case n.Name == LocalNode && n.Type != "local":
			issues = append(issues, issue(path, &config.ConfigError{Message: fmt.Sprintf("node %q must be of type local: procedures run on it when they name no target", LocalNode), Location: n.TypeLoc}))
		}
		if err := nodetypes.ValidateNodeOptions(n); err != nil {
			issues = append(issues, issue(path, &config.ConfigError{Message: fmt.Sprintf("node %q: %v", n.Name, err), Location: n.Loc}))
		}
	}
	return issues
}

// issue turns a configuration error into an issue of path, at its
// position when it has one.
func issue(path string, err error) procedure.Issue {
	i := procedure.Issue{File: path, Severity: procedure.SeverityError, Message: err.Error()}
	var cfgErr *config.ConfigError
	if errors.As(err, &cfgErr) {
		i.Message = cfgErr.Message
		if cfgErr.Location.File == "" || filepath.Clean(cfgErr.Location.File) == filepath.Clean(path) {
			i.Pos = procedure.Position{Line: cfgErr.Location.Line, Column: cfgErr.Location.Column}
		} else {
			i.Message = fmt.Sprintf("%s (in %s, line %d)", cfgErr.Message, cfgErr.Location.File, cfgErr.Location.Line)
		}
	}
	return i
}

// hasReferences reports whether a legacy block of env holds {{.
func hasReferences(env *procedure.Environment) bool {
	var found func(n *yaml.Node, depth int) bool
	found = func(n *yaml.Node, depth int) bool {
		if n == nil || depth > 64 {
			return false
		}
		if n.Kind == yaml.ScalarNode && strings.Contains(n.Value, "{{") {
			return true
		}
		for _, c := range n.Content {
			if found(c, depth+1) {
				return true
			}
		}
		return n.Alias != nil && found(n.Alias, depth+1)
	}
	for _, n := range env.Blocks {
		if found(n, 0) {
			return true
		}
	}
	return false
}

// ownKeys are the environment's keys the legacy reader does not read.
var ownKeys = []string{"version", "kind", "id", "title", "description", "values"}

// Configuration reads env's nodes, docker and lxd blocks with the legacy
// configuration reader, from a copy of the file with the environment's
// own keys commented out, so positions stay those of the file and
// !!load_from works as in a suite.
func Configuration(path string, env *procedure.Environment) (*config.Configuration, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	data, err := legacyCopy(env.Data)
	if err != nil {
		return nil, err
	}
	return config.ParseConfigurationWithVars(data, filepath.Dir(abs), nil, path)
}

// legacyCopy comments out the lines of the environment's own top-level
// keys, leaving the rest, and every line number, as it is.
func legacyCopy(data []byte) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("an environment must be a mapping")
	}
	root := doc.Content[0]
	lines := bytes.SplitAfter(data, []byte("\n"))
	type span struct {
		key        string
		start, end int // 1-based lines, end exclusive
	}
	var spans []span
	for i := 0; i+1 < len(root.Content); i += 2 {
		spans = append(spans, span{key: root.Content[i].Value, start: root.Content[i].Line})
	}
	for i := range spans {
		spans[i].end = len(lines) + 1
		if i+1 < len(spans) {
			spans[i].end = spans[i+1].start
		}
		if spans[i].end <= spans[i].start {
			// Two keys on one line, as in a flow mapping: nothing can be
			// commented out alone
			return nil, errors.New("write the environment as a block mapping, one top-level key per line")
		}
	}
	for _, s := range spans {
		own := false
		for _, k := range ownKeys {
			own = own || s.key == k
		}
		if !own {
			continue
		}
		for l := s.start; l < s.end && l-1 < len(lines); l++ {
			lines[l-1] = append([]byte("#"), lines[l-1]...)
		}
	}
	return bytes.Join(lines, nil), nil
}
