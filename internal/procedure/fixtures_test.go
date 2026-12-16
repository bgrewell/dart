package procedure

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// invalidCase is a broken definition, or a directory of them, with the
// error it must produce. schemaRejects says whether the published JSON
// Schema catches it too; the rest need references or counting that a
// schema cannot express.
type invalidCase struct {
	path          string
	line          int
	message       string
	schemaRejects bool
}

var invalidCases = []invalidCase{
	{"answer-not-in-decide.yaml", 16, `answer "off" of step "boot" maps to outcome "no-power", which the step's decide does not list`, false},
	{"assert-only-step.yaml", 6, `step "check" needs one of action, manual, script or checkpoint`, true},
	{"bad-duration.yaml", 6, `defaults.decide_timeout "15" has no unit`, true},
	{"bad-id.yaml", 3, `id "Deployments.Create" must be lowercase`, true},
	{"decide-default.yaml", 9, `names the default outcome "success"`, false},
	{"decide-duplicate.yaml", 13, `lists outcome "broken" twice`, true},
	{"decide-empty.yaml", 9, `decide of step "go" lists no outcomes`, true},
	{"decide-on-then.yaml", 13, `step "inspect" is a then: step and cannot decide`, true},
	{"decide-undefined-outcome.yaml", 9, `names outcome "quota-exceeded", which is not defined`, false},
	{"default-with-then.yaml", 6, `outcome "done" is the default and cannot have then: steps`, true},
	{"duplicate-case-id", 8, `case id "valid" is already used at line 5`, false},
	{"duplicate-key.yaml", 5, `duplicate key "title"`, true},
	{"duplicate-procedure-id", 3, `id "cycle.a" is already defined in`, false},
	{"duplicate-step-id.yaml", 10, `step id "check" is already used at line 14`, false},
	{"flag-string.yaml", 11, `script.mutates of step "wait" must be true or false, not a string`, true},
	{"identical-asserts.yaml", 18, `outcomes "full" and "quota" have the same assertions`, false},
	{"input-type.yaml", 8, `the default of input "count" must be an integer`, true},
	{"kind-environment.yaml", 4, `values must be a mapping of names to values`, true},
	{"kind-unknown.yaml", 2, `unknown kind "scenario"`, true},
	{"later-step-output.yaml", 10, `refers to step "second", which does not run before this point`, false},
	{"missing-safety-flag.yaml", 8, `script of step "wait" is missing the safety flag mutates`, true},
	{"missing-version.yaml", 1, `missing version`, true},
	{"multi-document.yaml", 9, `a definition file holds one YAML document`, false},
	{"nested-extension-key.yaml", 9, `unknown key "x-note" in the step`, true},
	{"no-default.yaml", 5, `no outcome is the default`, false},
	{"outcome-later-output.yaml", 14, `{{steps.persist.outputs.id}} in step "check-left-behind": the steps namespace refers to step "persist", which does not run before outcome "quota-exceeded" is reached: its earliest decision point is step "create"`, false},
	{"outcome-without-assertions.yaml", 7, `outcome "broken" has no assertions, but action step "go" decides it`, false},
	{"requires-cycle", 6, `requires cycle: cycle.a -> cycle.b -> cycle.a`, false},
	{"reserved-outcome.yaml", 7, `outcome name "unclassified" is reserved`, true},
	{"secret-default.yaml", 8, `input "password" is a secret and cannot have a default`, true},
	{"steps-empty.yaml", 5, `steps is empty`, true},
	{"suite-missing-input", 5, `case "valid" does not give input "password", which procedure "auth.login" requires`, false},
	{"suite-unknown-outcome", 9, `expects outcome "account-disabled", which procedure "auth.login" does not define`, false},
	{"two-defaults.yaml", 7, `outcome "fine" is a second default`, false},
	{"two-kinds-step.yaml", 9, `step "both" has both action and script`, true},
	{"unterminated-reference.yaml", 10, `in step "run": unterminated {{: a reference ends with }} (write \{{ for a literal {{)`, false},
	{"kind-typo-in-directory", 2, `unknown kind "proceedure"`, true},
	{"kind-missing-in-directory", 1, `missing kind`, true},
	{"version-missing-in-directory", 2, `missing version`, true},
	{"decide-without-own-assertions.yaml", 14, `step "check" decides outcomes but has no assertions of its own`, false},
	{"undeclared-input.yaml", 12, `{{ input.nmae }} in step "fill": the input namespace has no input "nmae"`, false},
	{"unknown-key.yaml", 9, `unknown key "retries" in the step`, true},
	{"unknown-namespace.yaml", 10, `unknown namespace "vars"`, false},
	{"unknown-procedure.yaml", 6, `unknown procedure "authentication.login" in case "one"`, false},
	{"version-string.yaml", 1, `version must be the number 1`, true},
	{"session-undeclared.yaml", 10, `step "go" uses session "wbe", which the procedure does not declare under sessions:`, false},
	{"session-browser.yaml", 6, `session "browser" is of type http, but the name browser is the default browser session's: declare it as type browser, or use another name`, false},
	{"session-missing-type.yaml", 6, `session "web" is missing type`, true},
	{"output-bad-view.yaml", 10, `from of output "code" of step "go" must be response`, true},
	{"zero-duration.yaml", 10, `script.timeout "0s" of step "wait" must be longer than zero`, false},
}

// The plan's examples (8.2, 8.3 with its login procedure, 8.5, and 8.6
// and 8.7 wrapped in procedures) validate as a set. The only warnings are
// the prerequisites of 8.2, which name no loaded procedure.
func TestPlanExamplesValidate(t *testing.T) {
	set, issues := Check([]string{"testdata/plan"})
	assert.False(t, issues.HasErrors(), "%v", issues)
	var warnings []string
	for _, i := range issues {
		warnings = append(warnings, i.String())
	}
	assert.Equal(t, []string{
		`testdata/plan/deployments-create.yaml:23:5: warning: requires "system.healthy", which is not a loaded procedure: it is not checked`,
		`testdata/plan/deployments-create.yaml:24:5: warning: requires "session.authenticated", which is not a loaded procedure: it is not checked`,
	}, warnings)
	procs, suites := set.Count()
	assert.Equal(t, 5, procs)
	assert.Equal(t, 1, suites)
}

// Each broken definition is rejected with the expected error at the
// expected line.
func TestInvalidDefinitions(t *testing.T) {
	for _, tc := range invalidCases {
		t.Run(tc.path, func(t *testing.T) {
			_, issues := Check([]string{filepath.Join("testdata/invalid", tc.path)})
			require.True(t, issues.HasErrors(), "no error: %v", issues)
			for _, i := range issues {
				if i.Severity == SeverityError && i.Pos.Line == tc.line && strings.Contains(i.Message, tc.message) {
					return
				}
			}
			t.Errorf("want an error at line %d containing %q, got:\n%s", tc.line, tc.message, render(issues))
		})
	}
}

func render(issues Issues) string {
	var b strings.Builder
	for _, i := range issues {
		b.WriteString(i.String() + "\n")
	}
	return b.String()
}

// Definitions that use the less common corners of the format, next to
// other YAML a directory walk must skip.
func TestValidFixtures(t *testing.T) {
	set, issues := Check([]string{"testdata/valid"})
	assert.Empty(t, issues)
	procs, _ := set.Count()
	assert.Equal(t, 2, procs)
}
