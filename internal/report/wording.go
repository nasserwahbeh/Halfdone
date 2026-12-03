// Package report tells people and machines what an experiment found.
package report

import (
	"fmt"
	"strings"

	"github.com/nasserwahbeh/halfdone/internal/experiment"
	"github.com/nasserwahbeh/halfdone/internal/state"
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

	switch {
	case failures > 0 && failures < total:
		return fmt.Sprintf("The app did not recover from %d of %d crashes.", failures, total)
	case failures > 1:
		return fmt.Sprintf("The app did not recover from any of the %d crashes.", total)
	case failures == 1:
		return "The app did not recover from the only possible crash."
	case findings.CountUnreached() > 0:
		return "The app recovered from every crash it could be put through."
	case total == 1:
		return "The app recovered from the only possible crash."
	default:
		return fmt.Sprintf("The app recovered from all %d crashes.", total)
	}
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
