package report

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nasserwahbeh/halfdone/internal/config"
	"github.com/nasserwahbeh/halfdone/internal/experiment"
	"github.com/nasserwahbeh/halfdone/internal/state"
	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

const damagedOutput = ` 1  update invoices set status = 'paid'
    insert into ledger_entries
    ✗ damaged
      POST /charges happened twice instead of once
      invoices.status is null instead of paid
      ledger_entries has 2 rows too many

`

func TestTerminalDescribesDamage(t *testing.T) {
	var output strings.Builder

	NewTerminal(&output, false).ObserveCrash(buildDamagedCrash())

	if output.String() != damagedOutput {
		t.Errorf("printed:\n%s\nwant:\n%s", output.String(), damagedOutput)
	}
}

const faultsOutput = `Healthy run 202 Accepted
1 permanent step across front, worker, each tried with crash and kill

 1  POST /charges · worker
    crash       ✓ recovered
    kill        ✗ damaged
                  POST /charges happened twice instead of once

The system did not recover from 1 of 2 crashes.
`

func TestTerminalGroupsFaultsUnderTheirStep(t *testing.T) {
	charge := timeline.Moment{Kind: timeline.Outside, Process: "worker", Steps: []string{"POST /charges"}}
	findings := experiment.Findings{
		HealthyRun: experiment.HealthyRun{
			Answer:    "202 Accepted",
			Moments:   []timeline.Moment{charge},
			Faults:    []config.Fault{config.Crash, config.Kill},
			Processes: []string{"front", "worker"},
		},
		Crashes: []experiment.Crash{
			{Number: 1, Moment: charge, Fault: config.Crash, Outcome: experiment.Recovered},
			{
				Number: 1, Moment: charge, Fault: config.Kill, Process: "worker", Outcome: experiment.Damaged,
				Comparison: state.Comparison{Calls: []state.CallDifference{{Call: "POST /charges", Count: 2, Expected: 1}}},
			},
		},
	}

	var output strings.Builder

	terminal := NewTerminal(&output, false)
	terminal.ObserveHealthyRun(findings.HealthyRun)

	for _, crash := range findings.Crashes {
		terminal.ObserveCrash(crash)
	}

	terminal.PrintVerdict(findings)

	if output.String() != faultsOutput {
		t.Errorf("printed:\n%s\nwant:\n%s", output.String(), faultsOutput)
	}
}

func TestVerdicts(t *testing.T) {
	tests := map[string][]experiment.Outcome{
		"The app recovered from the only possible crash.":             {experiment.Recovered},
		"The app recovered from all 2 crashes.":                       {experiment.Recovered, experiment.Recovered},
		"The app recovered from every crash it could be put through.": {experiment.Recovered, experiment.Unreached},
		"The app did not recover from the only possible crash.":       {experiment.Stuck},
		"The app did not recover from 1 of 2 crashes.":                {experiment.Recovered, experiment.Damaged},
		"The app did not recover from any of the 2 crashes.":          {experiment.Stuck, experiment.Damaged},
	}

	for want, outcomes := range tests {
		var findings experiment.Findings
		for _, outcome := range outcomes {
			findings.Crashes = append(findings.Crashes, experiment.Crash{Outcome: outcome})
		}

		if got := describeVerdict(findings); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestHTMLSelectsTheFirstFailureAndEscapesValues(t *testing.T) {
	recovered := experiment.Crash{
		Number:  1,
		Moment:  timeline.Moment{Kind: timeline.Outside, Steps: []string{"POST /charges"}},
		Outcome: experiment.Recovered,
	}
	damaged := buildDamagedCrash()
	damaged.Answer = "<script>alert(1)</script>"

	var output strings.Builder
	if err := WriteHTML(&output, experiment.Findings{Crashes: []experiment.Crash{recovered, damaged}}); err != nil {
		t.Fatal(err)
	}

	page := output.String()

	if strings.Contains(page, "<script") {
		t.Error("a value was written into the page unescaped")
	}

	_, afterRecovered, _ := strings.Cut(page, `class="step recovered"`)
	beforeDamaged, afterDamaged, _ := strings.Cut(afterRecovered, `class="step damaged"`)

	if strings.Contains(beforeDamaged, "checked>") || !strings.Contains(afterDamaged, "checked>") {
		t.Error("the first failure is not the one shown")
	}
}

func TestJSONCanBeReadBack(t *testing.T) {
	var output strings.Builder
	if err := WriteJSON(&output, experiment.Findings{Crashes: []experiment.Crash{buildDamagedCrash()}}); err != nil {
		t.Fatal(err)
	}

	var findings experiment.Findings
	if err := json.Unmarshal([]byte(output.String()), &findings); err != nil {
		t.Fatal(err)
	}

	if findings.CountFailures() != 1 || len(findings.Crashes[0].Comparison.Rows) != 3 {
		t.Errorf("read back %+v", findings)
	}
}

func TestRemoveIndent(t *testing.T) {
	statement := "\n\t\tselect name\n\t\tfrom products\n\t\t\twhere price > 10\n\t"
	want := "select name\nfrom products\n\twhere price > 10"

	if got := removeIndent(statement); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func buildDamagedCrash() experiment.Crash {
	paid := "paid"
	extraEntry := state.RowDifference{
		Table: "ledger_entries",
		Kind:  state.Extra,
		Cells: []state.Cell{{Column: "invoice_id", Value: &paid}},
	}

	return experiment.Crash{
		Number: 1,
		Moment: timeline.Moment{
			Kind:  timeline.Database,
			Steps: []string{"update invoices\n    set status = 'paid'", "insert into ledger_entries"},
		},
		Outcome: experiment.Damaged,
		Comparison: state.Comparison{
			Calls: []state.CallDifference{{Call: "POST /charges", Count: 2, Expected: 1}},
			Rows: []state.RowDifference{
				{
					Table: "invoices",
					Kind:  state.Changed,
					Cells: []state.Cell{{Column: "status", Expected: &paid, IsWrong: true}},
				},
				extraEntry,
				extraEntry,
			},
		},
	}
}
