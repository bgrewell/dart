package procedure

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const schemaPath = "../../docs/schema/procedure-v1.json"

// compileSchema loads the published schema.
func compileSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	c := jsonschema.NewCompiler()
	data, err := os.ReadFile(schemaPath)
	require.NoError(t, err)
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	require.NoError(t, err)
	require.NoError(t, c.AddResource("procedure-v1.json", doc))
	s, err := c.Compile("procedure-v1.json")
	require.NoError(t, err)
	return s
}

// schemaErrors validates the first YAML document of each file under path
// against the schema and returns the failures by file.
func schemaErrors(t *testing.T, s *jsonschema.Schema, path string) map[string]error {
	t.Helper()
	var files []string
	info, err := os.Stat(path)
	require.NoError(t, err)
	if info.IsDir() {
		entries, err := os.ReadDir(path)
		require.NoError(t, err)
		for _, e := range entries {
			if !e.IsDir() {
				files = append(files, filepath.Join(path, e.Name()))
			}
		}
	} else {
		files = []string{path}
	}
	failures := map[string]error{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		require.NoError(t, err)
		// Only what dart validate reads as a definition, not the other
		// YAML that shares a directory with it
		if kind, _, versionOne := peekKind(data); !versionOne && kind != KindProcedure && kind != KindSuite && kind != KindEnvironment {
			continue
		}
		var v any
		if err := yaml.NewDecoder(bytes.NewReader(data)).Decode(&v); err != nil {
			// Such as a duplicate key, which a YAML-to-JSON load refuses
			// before any schema sees the document
			failures[f] = err
			continue
		}
		js, err := json.Marshal(v)
		require.NoError(t, err, f)
		inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(js))
		require.NoError(t, err, f)
		if err := s.Validate(inst); err != nil {
			failures[f] = err
		}
	}
	return failures
}

// The schema accepts the plan's examples and the other valid fixtures.
func TestSchemaAcceptsThePlanExamples(t *testing.T) {
	s := compileSchema(t)
	assert.Empty(t, schemaErrors(t, s, "testdata/plan"))
	assert.Empty(t, schemaErrors(t, s, "testdata/valid"))
}

// The schema rejects the structural mistakes the parser rejects, and
// accepts the fixtures whose mistakes only the validator can see, so the
// two cannot drift apart unnoticed.
func TestSchemaAgreesWithTheParser(t *testing.T) {
	s := compileSchema(t)
	for _, tc := range invalidCases {
		t.Run(tc.path, func(t *testing.T) {
			failures := schemaErrors(t, s, filepath.Join("testdata/invalid", tc.path))
			if tc.schemaRejects {
				assert.NotEmpty(t, failures, "the schema accepts a definition the parser rejects with %q", tc.message)
				return
			}
			var msgs []string
			for f, err := range failures {
				msgs = append(msgs, f+": "+err.Error())
			}
			assert.Empty(t, msgs, "the schema rejects a definition whose only mistake is semantic: %s", strings.Join(msgs, "\n"))
		})
	}
}
