package runrecord

import (
	"encoding/xml"
	"fmt"
	"strings"

	"github.com/bgrewell/dart/internal/engine"
	"github.com/bgrewell/dart/internal/report"
)

// The JUnit subset legacy reports use, which GitHub, GitLab and Jenkins
// understand.
type junitTestsuite struct {
	XMLName   xml.Name        `xml:"testsuite"`
	Name      string          `xml:"name,attr"`
	Tests     int             `xml:"tests,attr"`
	Failures  int             `xml:"failures,attr"`
	Errors    int             `xml:"errors,attr"`
	Skipped   int             `xml:"skipped,attr"`
	Time      string          `xml:"time,attr"`
	Timestamp string          `xml:"timestamp,attr"`
	Testcases []junitTestcase `xml:"testcase"`
}

type junitTestcase struct {
	Name      string        `xml:"name,attr"`
	Classname string        `xml:"classname,attr"`
	Time      string        `xml:"time,attr"`
	Failure   *junitMessage `xml:"failure,omitempty"`
	Error     *junitMessage `xml:"error,omitempty"`
	Skipped   *junitMessage `xml:"skipped,omitempty"`
}

type junitMessage struct {
	Message string `xml:"message,attr"`
	Body    string `xml:",chardata"`
}

// RenderJUnit renders a run's result as JUnit XML: one testsuite for the
// procedure and one testcase per step, named "<id>: <title>", with the
// procedure's id as classname. A failed step's failure lists its failed
// assertions with what was expected and found; an errored step's error
// carries the step's error; a skipped step is skipped. It reads only the
// result, so it renders a results.json read back as well.
func RenderJUnit(res *engine.RunResult) ([]byte, error) {
	counts := res.Counts()
	suite := junitTestsuite{
		Name:      report.SanitizeXML(res.Procedure),
		Tests:     len(res.Steps),
		Failures:  counts[engine.StepFailed],
		Errors:    counts[engine.StepError],
		Skipped:   counts[engine.StepSkipped],
		Time:      seconds(res.DurationMS),
		Timestamp: res.Started.UTC().Format("2006-01-02T15:04:05Z"),
	}
	for _, s := range res.Steps {
		tc := junitTestcase{
			Name:      report.SanitizeXML(s.ID + ": " + s.Title),
			Classname: report.SanitizeXML(res.Procedure),
			Time:      seconds(s.DurationMS),
		}
		switch s.Status {
		case engine.StepFailed:
			tc.Failure = &junitMessage{Message: "checks failed", Body: report.SanitizeXML(failedAssertions(s))}
		case engine.StepError:
			tc.Error = &junitMessage{Message: report.SanitizeXML(firstLine(s.Error)), Body: report.SanitizeXML(stepError(s))}
		case engine.StepSkipped:
			tc.Skipped = &junitMessage{Message: "an earlier step did not pass"}
		}
		suite.Testcases = append(suite.Testcases, tc)
	}
	data, err := xml.MarshalIndent(suite, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), append(data, '\n')...), nil
}

func seconds(ms int64) string {
	return fmt.Sprintf("%.3f", float64(ms)/1000)
}

// failedAssertions lists a step's failed assertions, one per line.
func failedAssertions(s *engine.StepResult) string {
	var lines []string
	for _, a := range s.Assertions {
		if a.Status != engine.StepFailed {
			continue
		}
		name := a.Type
		if a.Implicit {
			name += " (implicit)"
		}
		line := fmt.Sprintf("%s: expected %s, got %s", name, a.Expected, a.Actual)
		if a.Message != "" {
			line += "\n  " + strings.ReplaceAll(a.Message, "\n", "\n  ")
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// stepError is a step's error, with any assertion that could not be
// evaluated.
func stepError(s *engine.StepResult) string {
	lines := []string{}
	if s.Error != "" {
		lines = append(lines, s.Error)
	}
	for _, a := range s.Assertions {
		if a.Status == engine.StepError {
			lines = append(lines, fmt.Sprintf("%s: %s", a.Type, a.Message))
		}
	}
	return strings.Join(lines, "\n")
}

func firstLine(s string) string {
	if s == "" {
		return "error"
	}
	line, _, _ := strings.Cut(s, "\n")
	return line
}
