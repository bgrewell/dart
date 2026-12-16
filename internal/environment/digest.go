package environment

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/procedure"
)

// NodeDigests returns the digest of each named node's definition in the
// environment's nodes block, with a digest of each of its parts: its
// top-level keys, and each key of its options, as options.<key>, to say
// what changed. A node's block holds no references, which an environment
// refuses, so the definition as written is the one a run uses. A name the
// environment does not define is an error.
func NodeDigests(env *procedure.Environment, names []string) (map[string]*engine.NodeDigest, error) {
	defs, err := nodeDefinitions(env)
	if err != nil {
		return nil, err
	}
	out := map[string]*engine.NodeDigest{}
	for _, name := range names {
		def, ok := defs[name]
		if !ok {
			return nil, fmt.Errorf("environment %s defines no node %s", env.ID, name)
		}
		d := &engine.NodeDigest{Digest: digest(def), Parts: map[string]string{}}
		for k, v := range def {
			if k == "name" {
				continue
			}
			if opts, isMap := v.(map[string]any); isMap && k == "options" {
				for ok, ov := range opts {
					d.Parts["options."+ok] = digest(ov)
				}
				continue
			}
			d.Parts[k] = digest(v)
		}
		out[name] = d
	}
	return out, nil
}

// ChangedParts lists the parts of a node's definition that differ
// between was and now, sorted: those changed, added or removed.
func ChangedParts(was, now *engine.NodeDigest) []string {
	var out []string
	for k, v := range was.Parts {
		if now.Parts[k] != v {
			out = append(out, k)
		}
	}
	for k := range now.Parts {
		if _, had := was.Parts[k]; !had {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// DescribeChange says how a node's definition changed, for a message.
func DescribeChange(was, now *engine.NodeDigest) string {
	parts := ChangedParts(was, now)
	if len(parts) == 0 {
		return "its definition differs"
	}
	return "changed: " + strings.Join(parts, ", ")
}

// nodeDefinitions decodes the nodes block, by node name.
func nodeDefinitions(env *procedure.Environment) (map[string]map[string]any, error) {
	out := map[string]map[string]any{}
	n := env.Blocks["nodes"]
	if n == nil {
		return out, nil
	}
	var list []map[string]any
	if err := n.Decode(&list); err != nil {
		return nil, fmt.Errorf("reading the nodes of environment %s: %w", env.ID, err)
	}
	for _, def := range list {
		if name, ok := def["name"].(string); ok {
			out[name] = def
		}
	}
	return out, nil
}

// digest is the SHA-256 of v as JSON, whose maps are sorted by key.
func digest(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		data = []byte(fmt.Sprint(v))
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
