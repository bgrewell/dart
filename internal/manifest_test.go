package internal

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/artifacts"
	"github.com/bgrewell/dart/internal/config"
	"github.com/bgrewell/dart/internal/execution"
	"github.com/bgrewell/dart/internal/formatters"
	"github.com/bgrewell/dart/internal/report"
	"github.com/bgrewell/dart/pkg/ifaces"
	"github.com/bgrewell/dart/pkg/nodetypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readManifest loads dir/manifest.json.
func readManifest(t *testing.T, dir string) artifacts.Manifest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, artifacts.ManifestFile))
	require.NoError(t, err)
	var m artifacts.Manifest
	require.NoError(t, json.Unmarshal(data, &m))
	return m
}

type entrySummary struct {
	Order  int
	Phase  artifacts.Phase
	Name   string
	Status artifacts.Status
	Reason string
	DocID  string
	Paths  []string
}

func summarize(entries []artifacts.Entry) []entrySummary {
	out := []entrySummary{}
	for _, e := range entries {
		s := entrySummary{Order: e.Order, Phase: e.Phase, Name: e.Name, Status: e.Status, Reason: e.SkipReason}
		if e.Doc != nil {
			s.DocID = e.Doc.ID
		}
		for _, f := range e.Artifacts {
			s.Paths = append(s.Paths, f.Path+" "+string(f.Kind)+"/"+string(f.Source))
		}
		out = append(out, s)
	}
	return out
}

// A run on a local node: entries for documented items and items that
// produced files, in run order across the phases, with the files collected
// and the same entries in the JSON report.
func TestControllerWritesManifest(t *testing.T) {
	work := t.TempDir()
	outside := filepath.Join(work, "elsewhere")
	require.NoError(t, os.Mkdir(outside, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "trace.zip"), []byte("zip"), 0o644))

	node := nodetypes.NewLocalNode("host", nil, "")
	f := &controllerFixture{nodes: map[string]ifaces.Node{"host": node}, formatter: &recordingFormatter{},
		configs: []*config.NodeConfig{{Name: "host"}}}

	setup := []*config.StepConfig{
		{Name: "plain", Node: config.NodeReference{"host"},
			Step: config.StepDetails{Type: "execute", Options: map[string]interface{}{"command": "true"}}},
		{Name: "documented", Node: config.NodeReference{"host"}, Doc: &config.DocConfig{ID: "install", Title: "Install"},
			Step: config.StepDetails{Type: "execute", Options: map[string]interface{}{"command": "true"}}},
		{Name: "Write report", Node: config.NodeReference{"host"},
			Step: config.StepDetails{Type: "execute", Options: map[string]interface{}{
				"command":   `printf 'r' > "$DART_ARTIFACTS_DIR/report.txt"`,
				"artifacts": []interface{}{filepath.Join(outside, "*.zip")},
			}}},
	}
	tests := []*config.TestConfig{
		{Name: "check", Node: config.NodeReference{"host"}, Type: "execute", Doc: &config.DocConfig{ID: "check", Caption: "It fails"},
			Options: map[string]interface{}{
				"command":  `printf 'log' > "$DART_ARTIFACTS_DIR/out.log"; echo no`,
				"evaluate": map[string]interface{}{"match": "yes"},
			}},
	}
	teardown := []*config.StepConfig{
		{Name: "bye", Node: config.NodeReference{"host"}, Doc: &config.DocConfig{ID: "bye"},
			Step: config.StepDetails{Type: "execute", Options: map[string]interface{}{"command": "true"}}},
	}

	dir := filepath.Join(work, "artifacts")
	reportPath := filepath.Join(work, "report.json")
	tc := NewTestController("suite", nil, f.nodes, f.configs, setup, teardown, tests,
		false, false, false, false, false, false, "", "", f.formatter)
	tc.SetArtifactStore(artifacts.NewDirStore(dir))
	tc.SetReports([]report.Spec{{Format: "json", Path: reportPath}})
	require.Error(t, tc.Run(), "the test fails")

	m := readManifest(t, dir)
	assert.Equal(t, artifacts.ManifestVersion, m.ManifestVersion)
	assert.Equal(t, "suite", m.Suite)
	assert.Equal(t, 1, m.Iteration)
	want := []entrySummary{
		{Order: 2, Phase: artifacts.PhaseSetup, Name: "documented", Status: artifacts.StatusPassed, DocID: "install"},
		{Order: 3, Phase: artifacts.PhaseSetup, Name: "Write report", Status: artifacts.StatusPassed,
			Paths: []string{"write-report-3/report.txt file/execute", "write-report-3/trace.zip file/execute"}},
		{Order: 4, Phase: artifacts.PhaseTest, Name: "check", Status: artifacts.StatusFailed, DocID: "check",
			Paths: []string{"check/out.log file/execute"}},
		{Order: 5, Phase: artifacts.PhaseTeardown, Name: "bye", Status: artifacts.StatusPassed, DocID: "bye"},
	}
	assert.Equal(t, want, summarize(m.Entries))
	data, err := os.ReadFile(filepath.Join(dir, "check", "out.log"))
	require.NoError(t, err)
	assert.Equal(t, "log", string(data))

	var r report.Report
	raw, err := os.ReadFile(reportPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &r))
	assert.Equal(t, dir, r.ArtifactsDir)
	assert.Equal(t, want, summarize(r.Artifacts))
}

// A suite with no doc blocks and no files leaves nothing on disk, and its
// report has no artifacts fields.
func TestControllerNoEntriesNoDirectory(t *testing.T) {
	work := t.TempDir()
	node := nodetypes.NewLocalNode("host", nil, "")
	f := &controllerFixture{nodes: map[string]ifaces.Node{"host": node}, formatter: &recordingFormatter{},
		configs: []*config.NodeConfig{{Name: "host"}}}
	dir := filepath.Join(work, "artifacts")
	reportPath := filepath.Join(work, "report.json")
	tc := f.controller([]*config.TestConfig{execTest("t", "host", "true", nil)})
	tc.SetArtifactStore(artifacts.NewDirStore(dir))
	tc.SetReports([]report.Spec{{Format: "json", Path: reportPath}})
	require.NoError(t, tc.Run())
	assert.NoDirExists(t, dir)
	raw, err := os.ReadFile(reportPath)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), `"artifacts`)
}

// An aborted run still writes its manifest, with the failed step.
func TestControllerManifestAfterAbort(t *testing.T) {
	node := nodetypes.NewLocalNode("host", nil, "")
	f := &controllerFixture{nodes: map[string]ifaces.Node{"host": node}, formatter: &recordingFormatter{},
		configs: []*config.NodeConfig{{Name: "host"}}}
	setup := []*config.StepConfig{{Name: "breaks", Node: config.NodeReference{"host"},
		Step: config.StepDetails{Type: "execute", Options: map[string]interface{}{
			"command": `printf 'why' > "$DART_ARTIFACTS_DIR/why.txt"; exit 3`}}}}
	dir := filepath.Join(t.TempDir(), "artifacts")
	tc := NewTestController("suite", nil, f.nodes, f.configs, setup, nil, []*config.TestConfig{execTest("t", "host", "true", nil)},
		false, false, false, false, false, false, "", "", f.formatter)
	tc.SetArtifactStore(artifacts.NewDirStore(dir))
	require.Error(t, tc.Run())
	m := readManifest(t, dir)
	assert.Equal(t, []entrySummary{{Order: 1, Phase: artifacts.PhaseSetup, Name: "breaks", Status: artifacts.StatusFailed,
		Paths: []string{"breaks-1/why.txt file/execute"}}}, summarize(m.Entries))
}

// Steps a resumed run skips keep their entries, marked skipped with the
// reason; skipped tests too.
func TestControllerManifestSkipEntries(t *testing.T) {
	f := newResumeFixture()
	f.setup[0].Doc = &config.DocConfig{ID: "before"}
	f.setup[1].Doc = f.setup[0].Doc
	f.setup[0].Expanded, f.setup[1].Expanded = true, true
	f.setup[4].Doc = &config.DocConfig{ID: "after"}
	// The mock nodes answer exact commands; the capture's wrapping and its
	// listing call carry a random directory name
	f.nodes["vm"] = &unwrappingResumable{f.nodes["vm"].(*resumableNode)}
	f.nodes["plain"] = &unwrappingNode{f.nodes["plain"].(*trackingNode)}
	skipped := execTest("skipped", "vm", "true", nil)
	skipped.SkipIf = "true"
	skipped.Doc = &config.DocConfig{ID: "skipped"}
	tc := f.controller(true, CleanupCreated, []*config.TestConfig{skipped})
	dir := filepath.Join(t.TempDir(), "artifacts")
	tc.SetArtifactStore(artifacts.NewDirStore(dir))
	require.NoError(t, tc.Run())

	got := summarize(readManifest(t, dir).Entries)
	assert.Equal(t, []entrySummary{
		{Order: 1, Phase: artifacts.PhaseSetup, Name: "before", Status: artifacts.StatusSkipped, Reason: "resumed from checkpoint installed", DocID: "before-vm"},
		{Order: 2, Phase: artifacts.PhaseSetup, Name: "before", Status: artifacts.StatusSkipped, Reason: "resumed from checkpoint installed", DocID: "before-ct"},
		{Order: 5, Phase: artifacts.PhaseSetup, Name: "after", Status: artifacts.StatusPassed, DocID: "after"},
		{Order: 7, Phase: artifacts.PhaseTest, Name: "skipped", Status: artifacts.StatusSkipped, Reason: "skip_if condition met: true", DocID: "skipped"},
	}, got)
}

// unwrapCapture runs command on exec without the capture's prefix, and
// answers the capture's listing call with no files.
func unwrapCapture(command string, exec func(string) (*execution.ExecutionResult, error)) (*execution.ExecutionResult, error) {
	const marker = "export DART_ARTIFACTS_DIR; "
	if i := strings.Index(command, marker); i >= 0 {
		return exec(command[i+len(marker):])
	}
	if strings.HasPrefix(command, "[ -d ") {
		return &execution.ExecutionResult{Stdout: strings.NewReader(""), Stderr: strings.NewReader("")}, nil
	}
	return exec(command)
}

type unwrappingResumable struct{ *resumableNode }

func (n *unwrappingResumable) Execute(command string, opts ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	return unwrapCapture(command, func(c string) (*execution.ExecutionResult, error) { return n.resumableNode.Execute(c, opts...) })
}

type unwrappingNode struct{ *trackingNode }

func (n *unwrappingNode) Execute(command string, opts ...execution.ExecutionOption) (*execution.ExecutionResult, error) {
	return unwrapCapture(command, func(c string) (*execution.ExecutionResult, error) { return n.trackingNode.Execute(c, opts...) })
}

// An artifacts pattern that matches nothing fails the test like a failed
// check: reported as a failure, recorded as fail and failed, and the run
// goes on to the next test.
func TestControllerMissedPatternFailsTheTest(t *testing.T) {
	work := t.TempDir()
	node := nodetypes.NewLocalNode("host", nil, "")
	f := &controllerFixture{nodes: map[string]ifaces.Node{"host": node}, formatter: &recordingFormatter{},
		configs: []*config.NodeConfig{{Name: "host"}}}
	missing := filepath.Join(work, "nonexistent-*.zzz")
	tests := []*config.TestConfig{
		{Name: "glob doc", Node: config.NodeReference{"host"}, Type: "execute", Doc: &config.DocConfig{ID: "gd"},
			Options: map[string]interface{}{
				"command":   `echo kept > "$DART_ARTIFACTS_DIR/kept.txt"`,
				"artifacts": []interface{}{missing},
				"evaluate":  map[string]interface{}{"exit_code": 0},
			}},
		execTest("next test", "host", "true", map[string]interface{}{"exit_code": 0}),
	}
	dir := filepath.Join(work, "artifacts")
	reportPath := filepath.Join(work, "r.json")
	tc := f.controller(tests)
	tc.SetArtifactStore(artifacts.NewDirStore(dir))
	tc.SetReports([]report.Spec{{Format: "json", Path: reportPath}})
	err := tc.Run()
	require.Error(t, err)
	assert.Equal(t, "1 tests failed", err.Error(), "a failed test, not an aborting error")

	var r report.Report
	raw, readErr := os.ReadFile(reportPath)
	require.NoError(t, readErr)
	require.NoError(t, json.Unmarshal(raw, &r))
	require.Len(t, r.Tests, 2, "the next test still ran")
	assert.Equal(t, report.StatusFail, r.Tests[0].Status)
	require.Len(t, r.Tests[0].Failures, 1)
	assert.Contains(t, r.Tests[0].Failures[0], `artifacts: artifacts pattern "`+missing+`" matched no files on node host`)
	assert.Equal(t, report.StatusPass, r.Tests[1].Status)

	m := readManifest(t, dir)
	require.Len(t, m.Entries, 1)
	assert.Equal(t, artifacts.StatusFailed, m.Entries[0].Status)
	require.Len(t, m.Entries[0].Artifacts, 1, "what was there is still collected")
	assert.Equal(t, "gd/kept.txt", m.Entries[0].Artifacts[0].Path)

	assert.Equal(t, []string{"artifacts"}, f.formatter.fails, "the console shows the failed artifacts check")
}

// A doc id keeps its exact directory even when an earlier entry without a
// doc would have generated the same name; that entry gets "-2" instead.
func TestControllerDocIDsKeepTheirDirectory(t *testing.T) {
	node := nodetypes.NewLocalNode("host", nil, "")
	f := &controllerFixture{nodes: map[string]ifaces.Node{"host": node}, formatter: &recordingFormatter{},
		configs: []*config.NodeConfig{{Name: "host"}}}
	write := func(name, content string, doc *config.DocConfig) *config.TestConfig {
		return &config.TestConfig{Name: name, Node: config.NodeReference{"host"}, Type: "execute", Doc: doc,
			Options: map[string]interface{}{"command": `echo ` + content + ` > "$DART_ARTIFACTS_DIR/f.txt"`,
				"evaluate": map[string]interface{}{"exit_code": 0}}}
	}
	tests := []*config.TestConfig{
		write("first", "a", &config.DocConfig{ID: "first"}),
		write("write report", "a", nil),
		write("slugclash", "b", &config.DocConfig{ID: "write-report-2"}),
	}
	dir := filepath.Join(t.TempDir(), "artifacts")
	tc := f.controller(tests)
	tc.SetArtifactStore(artifacts.NewDirStore(dir))
	require.NoError(t, tc.Run())

	got := summarize(readManifest(t, dir).Entries)
	require.Len(t, got, 3)
	assert.Equal(t, []string{"first/f.txt file/execute"}, got[0].Paths)
	assert.Equal(t, []string{"write-report-2-2/f.txt file/execute"}, got[1].Paths)
	assert.Equal(t, []string{"write-report-2/f.txt file/execute"}, got[2].Paths)
	data, err := os.ReadFile(filepath.Join(dir, "write-report-2", "f.txt"))
	require.NoError(t, err)
	assert.Equal(t, "b\n", string(data))
}

// shotStep is a step that saves a screenshot and carries a doc block.
type shotStep struct {
	title, node, shot string
	doc               *config.DocConfig
}

func (s *shotStep) Run(formatters.TaskCompleter) error { return nil }
func (s *shotStep) Title() string                      { return s.title }
func (s *shotStep) NodeName() string                   { return s.node }
func (s *shotStep) DocItem() (*config.DocConfig, bool) { return s.doc, false }
func (s *shotStep) ArtifactRefs() []artifacts.Ref {
	if s.shot == "" {
		return nil
	}
	return []artifacts.Ref{{ID: s.shot, Owner: fmt.Sprintf("step %q", s.title)}}
}

func TestCheckArtifactNamesDocAgainstScreenshots(t *testing.T) {
	tests := []struct {
		name    string
		steps   []ifaces.Step
		wantErr string
	}{
		{"distinct", []ifaces.Step{&shotStep{title: "a", node: "n", shot: "boot"},
			&shotStep{title: "b", node: "n", doc: &config.DocConfig{ID: "boot"}}}, ""},
		{"doc id is a screenshot's file name", []ifaces.Step{&shotStep{title: "a", node: "n", shot: "boot"},
			&shotStep{title: "b", node: "n", doc: &config.DocConfig{ID: "boot.png"}}},
			`doc id "boot.png" of step "b" is the file name of screenshot "boot" in step "a"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckArtifactNames(tt.steps, nil, nil)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
