package formatters

import "time"

type Formatter interface {
	SetTaskColumnWidth(width int)
	SetTestColumnWidth(width int)
	SetNodeNameWidth(width int)
	StartTask(task, nodeName, status string) TaskCompleter
	StartTest(id, name, nodeName string) TestCompleter
	PrintHeader(header string)
	PrintResults(pass, fail, skipped, ran int, elapsed time.Duration)
	PrintPass(name string, details interface{})
	PrintFail(name string, details interface{})
	PrintSkip(name string, reason string)
	PrintEmpty()
	PrintError(err error)
	// PrintNote prints an informational line, such as what a run kept.
	PrintNote(message string)
}

type TaskCompleter interface {
	Update(status string)
	Complete()
	Fail()
	Error()
}

// TaskSkipper is implemented by task completers that can show a task as
// skipped. Callers fall back to Complete for completers without it.
type TaskSkipper interface {
	Skip()
}

type TestCompleter interface {
	Update(status string)
	Complete(passed []bool)
	Passed()
	Skip()
	Fail()
	Error()
}
