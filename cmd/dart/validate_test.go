package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/bgrewell/dart/internal/exitcode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const procedureTestdata = "../../internal/procedure/testdata/"

func TestRunValidate(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout []string
		wantStderr string
	}{
		{
			name:     "the plan's examples are valid, with warnings",
			args:     []string{procedureTestdata + "plan"},
			wantCode: exitcode.Passed,
			wantStdout: []string{
				`plan/deployments-create.yaml:23:5: warning: requires "system.healthy"`,
				`plan/authentication-login.yaml:30:13: warning: unknown action type "browser.fill": this build of DART cannot run it`,
				"valid: 5 procedures, 1 suite; 0 errors, 21 warnings",
			},
		},
		{
			name:     "an invalid definition, with the format flag after the path",
			args:     []string{procedureTestdata + "invalid/zero-duration.yaml", "--format", "text"},
			wantCode: exitcode.Usage,
			wantStdout: []string{
				`invalid/zero-duration.yaml:10:16: error: script.timeout "0s" of step "wait" must be longer than zero`,
				"invalid: 1 procedure, 0 suites; 1 error, 0 warnings",
			},
		},
		{
			name:       "an unknown format",
			args:       []string{"--format", "xml", "x"},
			wantCode:   exitcode.Usage,
			wantStderr: `dart validate: unknown format "xml": use text or json`,
		},
		{
			name:       "an unknown flag",
			args:       []string{"--strict", "x"},
			wantCode:   exitcode.Usage,
			wantStderr: "dart validate: -strict",
		},
		{
			name:       "no paths",
			args:       nil,
			wantCode:   exitcode.Usage,
			wantStderr: "dart validate: no paths given",
		},
		{
			name:       "help",
			args:       []string{"--help"},
			wantCode:   exitcode.Passed,
			wantStdout: []string{"Usage: dart validate [--format text|json] <path>..."},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runValidate(tt.args, &stdout, &stderr)
			assert.Equal(t, tt.wantCode, code)
			for _, want := range tt.wantStdout {
				assert.Contains(t, stdout.String(), want)
			}
			if tt.wantStderr != "" {
				assert.True(t, strings.HasPrefix(stderr.String(), tt.wantStderr), stderr.String())
			} else {
				assert.Empty(t, stderr.String())
			}
		})
	}
}

func TestRunValidateJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runValidate([]string{"--format", "json", procedureTestdata + "invalid/requires-cycle", procedureTestdata + "plan"}, &stdout, &stderr)
	assert.Equal(t, exitcode.Usage, code)
	assert.Empty(t, stderr.String())

	var report validateReport
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &report))
	assert.False(t, report.Valid)
	assert.Equal(t, 7, report.Procedures)
	assert.Equal(t, 1, report.Suites)
	assert.Equal(t, 1, report.Errors)
	// Two unresolved requires, and the browser and ssh types the plan's
	// examples use, which this build does not provide
	assert.Equal(t, 21, report.Warnings)
	require.Len(t, report.Issues, 22)
	assert.Equal(t, issueReport{
		File:     procedureTestdata + "invalid/requires-cycle/b.yaml",
		Line:     6,
		Column:   5,
		Severity: "error",
		Message:  "requires cycle: cycle.a -> cycle.b -> cycle.a",
	}, report.Issues[0])
}

// Only known subcommands are dispatched; anything else goes to the
// flag-only invocation unchanged.
func TestLookupSubcommand(t *testing.T) {
	for _, tt := range []struct {
		arg  string
		want bool
	}{
		{"validate", true},
		{"-c", false},
		{"suite.yaml", false},
		{"run", true},
		{"test", false},
	} {
		_, ok := lookupSubcommand(tt.arg)
		assert.Equal(t, tt.want, ok, tt.arg)
	}
}

func TestValidateSummary(t *testing.T) {
	assert.Equal(t, "valid: 1 procedure, 2 suites; 0 errors, 1 warning", validateSummary(1, 2, 0, 1))
	assert.Equal(t, "invalid: 0 procedures, 1 suite; 3 errors, 0 warnings", validateSummary(0, 1, 3, 0))
}
