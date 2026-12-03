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
}

// NewTerminal prints to writer, with color if asked.
func NewTerminal(writer io.Writer, hasColor bool) *Terminal {
	return &Terminal{writer: writer, hasColor: hasColor}
}

// ObserveHealthyRun prints what the action does when nothing goes wrong.
func (t *Terminal) ObserveHealthyRun(run experiment.HealthyRun) {
	t.printLine("%s %s", t.paint(styleBold, "Healthy run"), run.Answer)
	t.printLine("%s", t.paint(styleDim, describeHealthyRun(run)))
	t.printLine("")
}

// ObserveCrash prints one crash and what it left behind.
func (t *Terminal) ObserveCrash(crash experiment.Crash) {
	for i, step := range crash.Moment.Steps {
		marker := "  "
		if i == 0 {
			marker = fmt.Sprintf("%2d", crash.Number)
		}

		t.printLine("%s  %s", t.paint(styleDim, marker), truncate(condense(step)))
	}

	t.printLine("    %s", t.paintOutcome(crash.Outcome))

	for _, problem := range describeProblems(crash) {
		t.printLine("      %s", strings.ReplaceAll(problem, "\n", "\n      "))
	}

	t.printLine("")
}

// PrintVerdict prints the last line of an experiment.
func (t *Terminal) PrintVerdict(findings experiment.Findings) {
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
		return t.paint(styleRed, "✗ did not start again")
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
