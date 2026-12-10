// Package report tells people and machines what an experiment found.
package report

import (
	"fmt"
	"strings"

	"github.com/nasserwahbeh/halfdone/internal/config"
	"github.com/nasserwahbeh/halfdone/internal/experiment"
	"github.com/nasserwahbeh/halfdone/internal/state"
	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

const nullLabel = "null"

type rowGroup struct {
	table string
	kind  state.DifferenceKind
}

// describeVerdict sums up the whole experiment in one sentence.
func describeVerdict(findings experiment.Findings) string {
	failures := findings.CountFailures()
	total := len(findings.Crashes)

	subject := "The app"
	if len(findings.HealthyRun.Processes) > 1 {
		subject = "The system"
	}

	switch {
	case failures > 0 && failures < total:
		return fmt.Sprintf("%s did not recover from %d of %d crashes.", subject, failures, total)
	case failures > 1:
		return fmt.Sprintf("%s did not recover from any of the %d crashes.", subject, total)
	case failures == 1:
		return subject + " did not recover from the only possible crash."
	case findings.CountUnreached() > 0:
		return subject + " recovered from every crash it could be put through."
	case total == 1:
		return subject + " recovered from the only possible crash."
	default:
		return fmt.Sprintf("%s recovered from all %d crashes.", subject, total)
	}
}

// describeCut says what was done to the system at the moment of a crash.
func describeCut(crash experiment.Crash, processCount int) string {
	process := crash.Process
	if process == "" {
		process = crash.Moment.Process
	}

	switch {
	case crash.Fault == config.Kill:
		return fmt.Sprintf("This step had happened, but the %s was killed before it heard back.", process)
	case crash.Fault == config.Disconnect:
		return fmt.Sprintf("This step had happened, but the %s lost its connections before it heard back.", process)
	case processCount > 1:
		return fmt.Sprintf("This step had happened, but every process was killed before the %s heard back.", process)
	default:
		return "This step had happened, but the app was killed before it heard back."
	}
}

func joinFaults(faults []config.Fault) string {
	names := make([]string, len(faults))
	for i, fault := range faults {
		names[i] = string(fault)
	}

	if len(names) < 2 {
		return strings.Join(names, "")
	}

	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// countSignatures counts the different kinds of step among moments that may repeat.
func countSignatures(moments []timeline.Moment) int {
	signatures := map[string]bool{}
	for _, moment := range moments {
		signatures[moment.Signature()] = true
	}

	return len(signatures)
}

// describeProblems lists what is wrong after a crash, one short sentence each.
func describeProblems(crash experiment.Crash) []string {
	if crash.Problem != "" {
		return []string{crash.Problem}
	}

	var problems []string

	for _, difference := range crash.Comparison.Calls {
		problems = append(problems, fmt.Sprintf(
			"%s happened %s instead of %s",
			difference.Call, countTimes(difference.Count), countTimes(difference.Expected),
		))
	}

	counts := map[rowGroup]int{}

	for _, difference := range crash.Comparison.Rows {
		counts[rowGroup{table: difference.Table, kind: difference.Kind}]++
	}

	for _, difference := range crash.Comparison.Rows {
		group := rowGroup{table: difference.Table, kind: difference.Kind}
		if difference.Kind == state.Changed {
			problems = append(problems, describeChange(difference))
			continue
		}

		if counts[group] == 0 {
			continue
		}

		problems = append(problems, describeGroup(group, counts[group]))
		counts[group] = 0
	}

	return problems
}

func describeGroup(group rowGroup, count int) string {
	rows := countNoun(count, "row", "rows")

	if group.kind == state.Extra {
		return fmt.Sprintf("%s has %s too many", group.table, rows)
	}

	return fmt.Sprintf("%s is missing %s", group.table, rows)
}

func describeChange(difference state.RowDifference) string {
	var changes []string

	for _, cell := range difference.Cells {
		if cell.IsWrong {
			changes = append(changes, fmt.Sprintf(
				"%s.%s is %s instead of %s",
				difference.Table, cell.Column, readValue(cell.Value), readValue(cell.Expected),
			))
		}
	}

	if len(changes) == 0 {
		return fmt.Sprintf("a row in %s points to the wrong place", difference.Table)
	}

	return strings.Join(changes, ", ")
}

func condense(statement string) string {
	return strings.Join(strings.Fields(statement), " ")
}

func readValue(value *string) string {
	if value == nil {
		return nullLabel
	}

	return *value
}

func countTimes(count int) string {
	switch count {
	case 0:
		return "never"
	case 1:
		return "once"
	case 2:
		return "twice"
	default:
		return fmt.Sprintf("%d times", count)
	}
}

func countNoun(count int, singular, plural string) string {
	if count == 1 {
		return "1 " + singular
	}

	return fmt.Sprintf("%d %s", count, plural)
}
