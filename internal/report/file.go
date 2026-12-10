package report

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"strings"
	"time"

	"github.com/nasserwahbeh/halfdone/internal/experiment"
	"github.com/nasserwahbeh/halfdone/internal/state"
	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

const timestampLayout = "2 January 2006, 15:04"

var (
	//go:embed page.html
	pageSource string

	//go:embed page.css
	pageStyle string

	pageTemplate = template.Must(template.New("page").Parse(pageSource))
)

type page struct {
	Style      template.CSS
	Action     string
	Verdict    string
	Answer     string
	Steps      []step
	Uncompared []string
	StartedAt  string
	Duration   string
}

type step struct {
	Summary    string
	OtherCount int
	IsOutside  bool
	// Statements is only set when the summary does not already show everything.
	Statements []string
	Outcome    string
	Label      string
	// Fault names the fault when several were tried, and Process the process that took the step when there are several.
	Fault      string
	Process    string
	Cut        string
	IsSelected bool
	Aftermath  string
	Answer     string
	Problems   []string
	Rows       []differingRows
}

// differingRows is one table's worth of rows that should not be the way they are.
type differingRows struct {
	Table   string
	Columns []string
	Rows    []differingRow
}

type differingRow struct {
	Kind  state.DifferenceKind
	Cells []differingCell
}

type differingCell struct {
	Value    string
	Expected string
	IsWrong  bool
	IsNull   bool
}

// WriteJSON writes the findings for other programs to read.
func WriteJSON(writer io.Writer, findings experiment.Findings) error {
	encoder := json.NewEncoder(writer)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)

	if err := encoder.Encode(findings); err != nil {
		return fmt.Errorf("write JSON report: %w", err)
	}

	return nil
}

// WriteHTML writes a page that needs no scripts or network, so it opens from a CI artifact or an email.
func WriteHTML(writer io.Writer, findings experiment.Findings) error {
	if err := pageTemplate.Execute(writer, describePage(findings)); err != nil {
		return fmt.Errorf("write HTML report: %w", err)
	}

	return nil
}

func describePage(findings experiment.Findings) page {
	steps := make([]step, 0, len(findings.Crashes))
	selected := 0

	for i, crash := range findings.Crashes {
		steps = append(steps, describeStep(crash, findings.HealthyRun))

		if isFailure(crash.Outcome) && !isFailure(findings.Crashes[selected].Outcome) {
			selected = i
		}
	}

	if len(steps) > 0 {
		steps[selected].IsSelected = true
	}

	return page{
		Style:      template.CSS(pageStyle),
		Action:     findings.Action,
		Verdict:    describeVerdict(findings),
		Answer:     findings.HealthyRun.Answer,
		Steps:      steps,
		Uncompared: findings.HealthyRun.Uncompared,
		StartedAt:  findings.StartedAt.Format(timestampLayout),
		Duration:   findings.Duration.Round(time.Second).String(),
	}
}

func describeStep(crash experiment.Crash, run experiment.HealthyRun) step {
	summary := condense(crash.Moment.Steps[0])
	described := step{
		Summary:    summary,
		OtherCount: len(crash.Moment.Steps) - 1,
		IsOutside:  crash.Moment.Kind == timeline.Outside,
		Statements: expandStatements(crash.Moment.Steps, summary),
		Outcome:    string(crash.Outcome),
		Label:      labelOutcome(crash.Outcome),
		Cut:        describeCut(crash, len(run.Processes)),
		Aftermath:  describeAftermath(crash),
		Answer:     crash.Answer,
		Problems:   describeProblems(crash),
		Rows:       groupRows(crash.Comparison.Rows),
	}

	if len(run.Faults) > 1 {
		described.Fault = string(crash.Fault)
	}

	if len(run.Processes) > 1 {
		described.Process = crash.Moment.Process
	}

	return described
}

func expandStatements(statements []string, summary string) []string {
	if len(statements) == 1 && strings.TrimSpace(statements[0]) == summary {
		return nil
	}

	expanded := make([]string, 0, len(statements))
	for _, statement := range statements {
		expanded = append(expanded, removeIndent(statement))
	}

	return expanded
}

// removeIndent shifts a statement left by the indentation it inherited from the source code around it.
func removeIndent(statement string) string {
	lines := strings.Split(strings.TrimSpace(statement), "\n")
	indent := -1

	for _, line := range lines[1:] {
		content := strings.TrimLeft(line, " \t")
		if content == "" {
			continue
		}

		if width := len(line) - len(content); indent < 0 || width < indent {
			indent = width
		}
	}

	for i, line := range lines[1:] {
		lines[i+1] = line[min(max(indent, 0), len(line)):]
	}

	return strings.Join(lines, "\n")
}

func describeAftermath(crash experiment.Crash) string {
	switch crash.Outcome {
	case experiment.Recovered:
		return "After a restart and a retry, everything matched the healthy run."
	case experiment.Damaged:
		return "After a restart and a retry, this was wrong:"
	case experiment.Stuck:
		return "It never recovered:"
	default:
		return "This crash could not be tested:"
	}
}

func labelOutcome(outcome experiment.Outcome) string {
	switch outcome {
	case experiment.Recovered:
		return "Recovered"
	case experiment.Damaged:
		return "Damaged"
	case experiment.Stuck:
		return "Stuck"
	default:
		return "Not reached"
	}
}

func isFailure(outcome experiment.Outcome) bool {
	return outcome == experiment.Damaged || outcome == experiment.Stuck
}

func groupRows(differences []state.RowDifference) []differingRows {
	var groups []differingRows

	for _, difference := range differences {
		if count := len(groups); count == 0 || groups[count-1].Table != difference.Table {
			groups = append(groups, differingRows{Table: difference.Table, Columns: listColumns(difference)})
		}

		latest := &groups[len(groups)-1]
		latest.Rows = append(latest.Rows, describeDifferingRow(difference))
	}

	return groups
}

func listColumns(difference state.RowDifference) []string {
	columns := make([]string, 0, len(difference.Cells))
	for _, cell := range difference.Cells {
		columns = append(columns, cell.Column)
	}

	return columns
}

func describeDifferingRow(difference state.RowDifference) differingRow {
	cells := make([]differingCell, 0, len(difference.Cells))
	for _, cell := range difference.Cells {
		cells = append(cells, differingCell{
			Value:    readValue(cell.Value),
			Expected: readValue(cell.Expected),
			IsWrong:  cell.IsWrong,
			IsNull:   cell.Value == nil,
		})
	}

	return differingRow{Kind: difference.Kind, Cells: cells}
}
