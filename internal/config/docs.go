package config

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/bgrewell/dart/internal/artifactid"
)

// ReservedDocIDs are names DART itself writes in the artifacts directory,
// which no doc id may take.
var ReservedDocIDs = []string{"manifest.json"}

// docKeys are the keys a doc block accepts.
var docKeys = []string{"id", "title", "caption", "section"}

// DocConfig describes a step or test for documentation built from a run:
// the manifest entry for it carries these fields alongside the artifacts
// the step or test produced.
type DocConfig struct {
	// ID names the entry and the directory its collected files go in. It
	// is required, follows the artifact id rules, and is unique across the
	// suite once a step or test written for several nodes gets "-<node>".
	ID      string `json:"id" yaml:"id"`
	Title   string `json:"title,omitempty" yaml:"title"`
	Caption string `json:"caption,omitempty" yaml:"caption"`
	Section string `json:"section,omitempty" yaml:"section"`

	// Loc is where the doc block is written; KeyLocs where each key is.
	Loc     SourceLocation            `json:"-" yaml:"-"`
	KeyLocs map[string]SourceLocation `json:"-" yaml:"-"`
	// unknown lists keys other than docKeys, in the order written, so
	// validation can reject them with a located error.
	unknown []string
}

// UnmarshalYAML decodes a doc block, recording its keys' lines and any
// unknown keys for validateDocs, which has the file name for the error.
func (d *DocConfig) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("yaml: line %d: doc must be a mapping with %s", value.Line, strings.Join(docKeys, ", "))
	}
	d.Loc = SourceLocation{Line: value.Line, Column: value.Column}
	d.KeyLocs = map[string]SourceLocation{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		key, val := value.Content[i], value.Content[i+1]
		d.KeyLocs[key.Value] = SourceLocation{Line: key.Line, Column: key.Column}
		var target *string
		switch key.Value {
		case "id":
			target = &d.ID
		case "title":
			target = &d.Title
		case "caption":
			target = &d.Caption
		case "section":
			target = &d.Section
		default:
			d.unknown = append(d.unknown, key.Value)
			continue
		}
		if val.Kind != yaml.ScalarNode {
			return fmt.Errorf("yaml: line %d: doc %s must be a string", val.Line, key.Value)
		}
		*target = val.Value
	}
	return nil
}

// keyLoc is where key is written in the doc block, in file, falling back
// to the block itself.
func (d *DocConfig) keyLoc(file, key string) SourceLocation {
	loc, ok := d.KeyLocs[key]
	if !ok {
		loc = d.Loc
	}
	// Without the file (no path given, or !!load_from shifted the lines)
	// a line number would point at nothing
	if loc.Line == 0 || file == "" {
		return SourceLocation{}
	}
	loc.File = file
	return loc
}

// DocID returns the entry id of a doc block on a step or test run on node:
// the block's id, with "-<node>" when the step or test was expanded across
// several nodes, the same rule as screenshot names.
func DocID(doc *DocConfig, node string, expanded bool) string {
	if doc == nil {
		return ""
	}
	return artifactid.Name(doc.ID, node, expanded)
}

// docOwner is one step or test carrying a doc block, before expansion.
type docOwner struct {
	what  string
	doc   *DocConfig
	nodes []string
	// expands is false for entries that run once for all their nodes
	expands bool
	file    string
}

// validateDocs checks every doc block: only known keys, an id that is a
// valid artifact id, and ids unique across setup, tests and teardown after
// multi-node expansion.
func validateDocs(cfg *Configuration) error {
	var owners []docOwner
	for _, step := range cfg.Setup {
		owners = append(owners, docOwner{fmt.Sprintf("setup step %q", step.Name), step.Doc, step.Node, len(step.Node) > 1, step.Loc.File})
	}
	for _, test := range cfg.Tests {
		owners = append(owners, docOwner{fmt.Sprintf("test %q", test.Name), test.Doc, test.Node,
			test.Type != TypeConsistency && len(test.Node) > 1, test.Loc.File})
	}
	for _, step := range cfg.Teardown {
		owners = append(owners, docOwner{fmt.Sprintf("teardown step %q", step.Name), step.Doc, step.Node, len(step.Node) > 1, step.Loc.File})
	}

	first := map[string]string{}
	for _, o := range owners {
		if o.doc == nil {
			continue
		}
		if len(o.doc.unknown) > 0 {
			key := o.doc.unknown[0]
			return &ConfigError{
				Message:  fmt.Sprintf("unknown key %q in doc of %s (allowed: %s)", key, o.what, strings.Join(docKeys, ", ")),
				Location: o.doc.keyLoc(o.file, key),
			}
		}
		if o.doc.ID == "" {
			return &ConfigError{
				Message:  fmt.Sprintf("doc of %s has no id; id names its manifest entry and is required", o.what),
				Location: o.doc.keyLoc(o.file, ""),
			}
		}
		if err := artifactid.Validate(o.doc.ID); err != nil {
			return &ConfigError{
				Message:  fmt.Sprintf("doc id of %s: %v", o.what, err),
				Location: o.doc.keyLoc(o.file, "id"),
			}
		}
		ids := []string{o.doc.ID}
		if o.expands {
			ids = ids[:0]
			for _, node := range o.nodes {
				ids = append(ids, DocID(o.doc, node, true))
			}
		}
		for _, id := range ids {
			if slices.Contains(ReservedDocIDs, id) {
				return &ConfigError{
					Message:  fmt.Sprintf("doc id %q of %s is reserved: DART writes the run's %s under that name", id, o.what, id),
					Location: o.doc.keyLoc(o.file, "id"),
				}
			}
			if prev, dup := first[id]; dup {
				return &ConfigError{
					Message:  fmt.Sprintf("doc id %q of %s is already used by %s; doc ids must be unique across the suite", id, o.what, prev),
					Location: o.doc.keyLoc(o.file, "id"),
				}
			}
			first[id] = o.what
		}
	}
	return nil
}
