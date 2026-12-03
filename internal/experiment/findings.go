package experiment

import (
	"slices"
	"time"

	"github.com/nasserwahbeh/halfdone/internal/state"
	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

// Outcome is what became of the app after one crash.
type Outcome string

const (
	// Recovered means the retry left everything exactly as a healthy run would.
	Recovered Outcome = "recovered"
	// Damaged means something was duplicated, lost or left half done.
	Damaged Outcome = "damaged"
	// Stuck means the app did not start again.
	Stuck Outcome = "stuck"
	// Unreached means the action took a different path and never got to the moment of the crash.
	Unreached Outcome = "unreached"
)

// Crash is one run in which the plug was pulled.
type Crash struct {
	// Number is the 1-based position of the moment after which the app was killed.
	Number  int             `json:"number"`
	Moment  timeline.Moment `json:"moment"`
	Outcome Outcome         `json:"outcome"`
	// Answer is what the app said when the action was delivered again.
	Answer string `json:"answer,omitempty"`
	// Problem explains an outcome that is not about the data.
	Problem    string           `json:"problem,omitempty"`
	Comparison state.Comparison `json:"comparison"`
}

// HealthyRun is what the action does when nothing goes wrong.
type HealthyRun struct {
	Answer  string            `json:"answer"`
	Moments []timeline.Moment `json:"moments"`
	// Uncompared lists the columns that change on their own and were left out of the comparison.
	Uncompared []string `json:"uncompared"`
}

// Findings is the result of a whole experiment.
type Findings struct {
	Action     string        `json:"action"`
	StartedAt  time.Time     `json:"startedAt"`
	Duration   time.Duration `json:"durationNanoseconds"`
	HealthyRun HealthyRun    `json:"healthyRun"`
	Crashes    []Crash       `json:"crashes"`
}

// CountFailures returns how many crashes the app did not recover from.
func (f Findings) CountFailures() int {
	return f.countOutcomes(Damaged, Stuck)
}

// CountUnreached returns how many crashes could not be tried.
func (f Findings) CountUnreached() int {
	return f.countOutcomes(Unreached)
}

func (f Findings) countOutcomes(outcomes ...Outcome) int {
	count := 0

	for _, crash := range f.Crashes {
		if slices.Contains(outcomes, crash.Outcome) {
			count++
		}
	}

	return count
}
