package report

import (
	"fmt"
	"io"
	"strings"

	"github.com/nasserwahbeh/halfdone/internal/experiment"
)

const (
	maxStepWidth = 96

	styleReset  = "\x1b[0m"
	styleBold   = "\x1b[1m"
	styleDim    = "\x1b[2m"
	styleRed    = "\x1b[31m"
	styleGreen  = "\x1b[32m"
	styleYellow = "\x1b[33m"
)

// Terminal prints progress as it happens.
type Terminal struct {
	writer   io.Writer
	hasColor bool

	// showsFaults and showsProcesses are set once there is more than one of either to tell apart.
	showsFaults    bool
	showsProcesses bool
	lastNumber     int
}

// NewTerminal prints to writer, with color if asked.
func NewTerminal(writer io.Writer, hasColor bool) *Terminal {
	return &Terminal{writer: writer, hasColor: hasColor}
}

// ObserveHealthyRun prints what the action does when nothing goes wrong.
func (t *Terminal) ObserveHealthyRun(run experiment.HealthyRun) {
	t.showsFaults = len(run.Faults) > 1
	t.showsProcesses = len(run.Processes) > 1

	t.printLine("%s %s", t.paint(styleBold, "Healthy run"), run.Answer)
	t.printLine("%s", t.paint(styleDim, describeHealthyRun(run)))
	t.printLine("")
}

// ObserveCrash prints one crash and what it left behind. A step tried with several faults is printed once, above
// all of them.
func (t *Terminal) ObserveCrash(crash experiment.Crash) {
	if crash.Number != t.lastNumber {
		if t.lastNumber != 0 && t.showsFaults {
			t.printLine("")
		}

		t.printStep(crash)
		t.lastNumber = crash.Number
	}

	outcome := t.paintOutcome(crash.Outcome)
	indent := "      "

	if t.showsFaults {
		outcome = fmt.Sprintf("%-11s %s", crash.Fault, outcome)
		indent += strings.Repeat(" ", 12)
	}

	t.printLine("    %s", outcome)

	for _, problem := range describeProblems(crash) {
		t.printLine("%s%s", indent, strings.ReplaceAll(problem, "\n", "\n"+indent))
	}

	if !t.showsFaults {
		t.printLine("")
	}
}

func (t *Terminal) printStep(crash experiment.Crash) {
	for i, step := range crash.Moment.Steps {
		marker := "  "
		if i == 0 {
			marker = fmt.Sprintf("%2d", crash.Number)
		}

		line := truncate(condense(step))
		if i == 0 && t.showsProcesses {
			line += t.paint(styleDim, " · "+crash.Moment.Process)
		}

		t.printLine("%s  %s", t.paint(styleDim, marker), line)
	}
}

// PrintVerdict prints the last line of an experiment.
func (t *Terminal) PrintVerdict(findings experiment.Findings) {
	if t.showsFaults {
		t.printLine("")
	}

	style := styleGreen
	if findings.CountFailures() > 0 {
		style = styleRed
	}

	t.printLine("%s", t.paint(styleBold+style, describeVerdict(findings)))
}

func (t *Terminal) paintOutcome(outcome experiment.Outcome) string {
	switch outcome {
	case experiment.Recovered:
		return t.paint(styleGreen, "✓ recovered")
	case experiment.Damaged:
		return t.paint(styleRed, "✗ damaged")
	case experiment.Stuck:
		return t.paint(styleRed, "✗ stuck")
	default:
		return t.paint(styleYellow, "? never got here")
	}
}

func (t *Terminal) paint(style, text string) string {
	if !t.hasColor {
		return text
	}

	return style + text + styleReset
}

func (t *Terminal) printLine(format string, arguments ...any) {
	_, _ = fmt.Fprintf(t.writer, format+"\n", arguments...)
}

func describeHealthyRun(run experiment.HealthyRun) string {
	description := countNoun(len(run.Moments), "permanent step", "permanent steps")

	if len(run.Processes) > 1 {
		description += " across " + strings.Join(run.Processes, ", ")
	}

	if len(run.Faults) > 1 {
		description += ", each tried with " + joinFaults(run.Faults)
	}

	if count := countSignatures(run.Background); count > 0 {
		description += ", leaving out " + countNoun(count, "step", "steps") + " the system takes on its own"
	}

	if len(run.Uncompared) > 0 {
		description += ", not comparing " + strings.Join(run.Uncompared, ", ")
	}

	return description
}

func truncate(text string) string {
	runes := []rune(text)
	if len(runes) <= maxStepWidth {
		return text
	}

	return string(runes[:maxStepWidth-1]) + "…"
}
