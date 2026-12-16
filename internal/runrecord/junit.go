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
// procedure and one testcase per step, named "<id>: <title>", or
// "<outcome>/<id>: <title>" for an outcome's then: steps, with the
// procedure's id as classname. A failed step's failure lists its failed
// assertions with what was expected and found; an errored or
// unclassified step's error carries the step's error; a skipped step is
// skipped, and so is a blocked manual step, with why. The default outcome's final check, when it has assertions, is
// one more testcase, "<outcome>: final check". It reads only the result,
// so it renders a results.json read back as well.
func RenderJUnit(res *engine.RunResult) ([]byte, error) {
	suite := junitTestsuite{
		Name:      report.SanitizeXML(res.Procedure),
		Time:      seconds(res.DurationMS),
		Timestamp: res.Started.UTC().Format("2006-01-02T15:04:05Z"),
	}
	add := func(tc junitTestcase) {
		suite.Tests++
		switch {
		case tc.Failure != nil:
			suite.Failures++
		case tc.Error != nil:
			suite.Errors++
		case tc.Skipped != nil:
			suite.Skipped++
		}
		suite.Testcases = append(suite.Testcases, tc)
	}
	for _, s := range res.Steps {
		name := s.ID + ": " + s.Title
		if s.Outcome != "" {
			name = s.Outcome + "/" + name
		}
		tc := junitTestcase{
			Name:      report.SanitizeXML(name),
			Classname: report.SanitizeXML(res.Procedure),
			Time:      seconds(s.DurationMS),
		}
		switch s.Status {
		case engine.StepFailed:
			tc.Failure = &junitMessage{Message: "checks failed", Body: report.SanitizeXML(failedAssertions(s.Assertions))}
		case engine.StepError:
			tc.Error = &junitMessage{Message: report.SanitizeXML(firstLine(s.Error)), Body: report.SanitizeXML(stepError(s))}
		case engine.StepUnclassified:
			tc.Error = &junitMessage{Message: "unclassified", Body: report.SanitizeXML(s.Error)}
		case engine.StepSkipped:
			tc.Skipped = &junitMessage{Message: "an earlier step did not pass"}
		case engine.StepResumed:
			// Not run here: the run this one resumed from ran it
			tc.Skipped = &junitMessage{Message: "resumed: ran in the run this one resumed from"}
		case engine.StepBlocked:
			// Not run, rather than broken: the run's exit code, 4, still
			// fails the job
			tc.Skipped = &junitMessage{Message: "blocked: needs a person", Body: report.SanitizeXML(s.Error)}
		}
		add(tc)
	}
	if len(res.Assertions) > 0 {
		tc := junitTestcase{
			Name:      report.SanitizeXML(res.Outcome + ": final check"),
			Classname: report.SanitizeXML(res.Procedure),
			Time:      seconds(0),
		}
		var errs []string
		for _, a := range res.Assertions {
			if a.Status == engine.StepError {
				errs = append(errs, fmt.Sprintf("%s: %s", a.Type, a.Message))
			}
		}
		switch body := failedAssertions(res.Assertions); {
		case len(errs) > 0:
			tc.Error = &junitMessage{Message: report.SanitizeXML(firstLine(errs[0])), Body: report.SanitizeXML(strings.Join(errs, "\n"))}
		case body != "":
			tc.Failure = &junitMessage{Message: "checks failed", Body: report.SanitizeXML(body)}
		}
		add(tc)
	}
	data, err := xml.MarshalIndent(suite, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), append(data, '\n')...), nil
}

// RenderSuiteJUnit renders a suite run's result as JUnit XML: one
// testsuite for the suite and one testcase per case, named by its id,
// with the suite's id as classname. A case that failed its expectation
// is a failure saying why; one whose run errored, was refused or was
// unclassified is an error; one canceled before it ran is skipped.
func RenderSuiteJUnit(res *engine.SuiteResult) ([]byte, error) {
	suite := junitTestsuite{
		Name:      report.SanitizeXML(res.Suite),
		Time:      seconds(res.DurationMS),
		Timestamp: res.Started.UTC().Format("2006-01-02T15:04:05Z"),
	}
	for _, c := range res.Cases {
		tc := junitTestcase{
			Name:      report.SanitizeXML(c.ID),
			Classname: report.SanitizeXML(res.Suite),
			Time:      seconds(c.DurationMS),
		}
		suite.Tests++
		body := report.SanitizeXML(caseDetail(c))
		switch {
		case c.Status == engine.RunCanceled && c.RunDir == "":
			tc.Skipped = &junitMessage{Message: "the suite was canceled before the case ran"}
			suite.Skipped++
		case c.Passed():
		case c.Refused:
			tc.Error = &junitMessage{Message: "refused by pre-flight", Body: body}
			suite.Errors++
		case c.Status == engine.RunFailed || c.Status == engine.RunPassed:
			tc.Failure = &junitMessage{Message: report.SanitizeXML(CaseMismatch(c)), Body: body}
			suite.Failures++
		default:
			tc.Error = &junitMessage{Message: report.SanitizeXML(CaseMismatch(c)), Body: body}
			suite.Errors++
		}
		suite.Testcases = append(suite.Testcases, tc)
	}
	data, err := xml.MarshalIndent(suite, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), append(data, '\n')...), nil
}

// CaseMismatch says, in a line, why a case did not meet its expectation:
// the outcome and status it ended with against the outcome expected.
func CaseMismatch(c *engine.CaseResult) string {
	outcome := c.Outcome
	if outcome == "" {
		outcome = "no outcome"
	} else {
		outcome = "outcome " + outcome
	}
	return fmt.Sprintf("ended with %s, status %s (expected outcome %s, status passed)", outcome, c.Status, c.ExpectedOutcome)
}

// caseDetail is a case's error and where its record is.
func caseDetail(c *engine.CaseResult) string {
	var lines []string
	if c.Error != "" {
		lines = append(lines, c.Error)
	}
	if c.RunDir != "" {
		lines = append(lines, "run record: "+c.RunDir)
	}
	return strings.Join(lines, "\n")
}

func seconds(ms int64) string {
	return fmt.Sprintf("%.3f", float64(ms)/1000)
}

// failedAssertions lists the failed assertions, one per line.
func failedAssertions(list []*engine.AssertionResult) string {
	var lines []string
	for _, a := range list {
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
