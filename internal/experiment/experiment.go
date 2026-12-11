// Package experiment crashes an app after every permanent step of an action and checks what each crash leaves behind.
package experiment

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nasserwahbeh/halfdone/internal/action"
	"github.com/nasserwahbeh/halfdone/internal/app"
	"github.com/nasserwahbeh/halfdone/internal/config"
	"github.com/nasserwahbeh/halfdone/internal/database"
	"github.com/nasserwahbeh/halfdone/internal/outside"
	"github.com/nasserwahbeh/halfdone/internal/proxy"
	"github.com/nasserwahbeh/halfdone/internal/state"
	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

const (
	cleanupTimeout = 30 * time.Second
	// attemptsWhenUnsteady is how often a crash is tried before it counts as unreached, when several processes or
	// copies make the order of steps differ from run to run.
	attemptsWhenUnsteady = 3
)

var (
	errNothingPermanent = errors.New("the action changed nothing, so there is nothing to crash in the middle of")
	errUnrepeatable     = errors.New("the action did different things in two healthy runs")
	errUnreached        = errors.New("the action ended without reaching this step")
)

// Observer hears about progress as it happens.
type Observer interface {
	ObserveHealthyRun(run HealthyRun)
	ObserveCrash(crash Crash)
}

// laboratory holds everything that outlives a single run.
type laboratory struct {
	server    *database.Server
	proxy     *proxy.Proxy
	outside   *outside.Service
	processes []app.Settings
	actions   []action.Action
	resume    []action.Action
	done      string
	faults    []config.Fault
	ignore    []string
	outage    time.Duration
	idle      time.Duration
	settle    time.Duration
	timeout   time.Duration
	attempts  int

	backgroundTables []string
	background       map[string]bool
	suspected        map[string]bool
}

// healthyObservation is what one undisturbed run looked like from start to end.
type healthyObservation struct {
	answer     string
	moments    []timeline.Moment
	background []timeline.Moment
	before     []state.Table
	after      state.State
}

// Conduct runs the whole experiment described by settings.
func Conduct(ctx context.Context, settings *config.Config, observer Observer) (findings Findings, err error) {
	startedAt := time.Now()

	lab, err := openLaboratory(ctx, settings)
	if err != nil {
		return Findings{}, err
	}
	defer func() { err = errors.Join(err, lab.close(ctx)) }()

	first, err := lab.observeHealthyRun(ctx, false)
	if err != nil {
		return Findings{}, fmt.Errorf("first healthy run: %w", err)
	}

	lab.rememberBackground(first.background)

	second, err := lab.observeHealthyRun(ctx, true)
	if err != nil {
		return Findings{}, fmt.Errorf("second healthy run: %w", err)
	}

	lab.rememberBackground(second.background)

	// The second run may have learned more of what the system does on its own than the first.
	first.moments = slices.DeleteFunc(first.moments, lab.isBackground)
	first.moments = lab.keepRepeatedInferences(first.moments, second.moments)

	rules, err := lab.learnRules(first, second)
	if err != nil {
		return Findings{}, err
	}

	healthyRun := HealthyRun{
		Answer:     first.answer,
		Moments:    first.moments,
		Background: slices.Concat(first.background, second.background),
		Uncompared: rules.Volatile.Names(),
		Faults:     lab.faults,
		Processes:  lab.listProcessNames(),
	}
	observer.ObserveHealthyRun(healthyRun)

	lab.attempts = lab.countAttempts(healthyRun)

	crashes := make([]Crash, 0, len(first.moments)*len(lab.faults))

	for i, target := range listTargets(first.moments) {
		for _, fault := range lab.faults {
			crash, err := lab.crashAt(ctx, Crash{Number: i + 1, Moment: first.moments[i], Fault: fault}, target, first.after, rules)
			if err != nil {
				return Findings{}, fmt.Errorf("crash %d (%s): %w", i+1, fault, err)
			}

			observer.ObserveCrash(crash)

			crashes = append(crashes, crash)
		}
	}

	return Findings{
		Action:     describeActions(lab.actions),
		StartedAt:  startedAt,
		Duration:   time.Since(startedAt),
		HealthyRun: healthyRun,
		Crashes:    crashes,
	}, nil
}

// listTargets names every moment by its signature and how often that signature had come up by then, which finds the
// same moment again in a run where other processes take their steps in a different order.
func listTargets(moments []timeline.Moment) []timeline.Target {
	targets := make([]timeline.Target, 0, len(moments))
	seen := map[string]int{}

	for _, moment := range moments {
		signature := moment.Signature()
		seen[signature]++

		targets = append(targets, timeline.Target{Signature: signature, Occurrence: seen[signature]})
	}

	return targets
}

// learnRules finds out what differs between two healthy runs. The second one started with its id counters moved, so
// anything built from a generated id shows up here instead of looking like damage later.
func (l *laboratory) learnRules(first, second healthyObservation) (state.Rules, error) {
	if len(first.moments) == 0 {
		return state.Rules{}, errNothingPermanent
	}

	rules := state.LearnRules(first.before, first.after.Tables, second.after.Tables)

	for _, column := range l.ignore {
		separator := strings.LastIndexByte(column, '.')
		rules.Volatile.Add(column[:separator], column[separator+1:])
	}

	comparison := state.Compare(first.after, second.after, rules)
	if !comparison.IsClean() {
		return state.Rules{}, fmt.Errorf("%w: compare %s", errUnrepeatable, strings.Join(listPlaces(comparison), ", "))
	}

	return rules, nil
}

// countAttempts allows a few tries per crash when the order of steps is not the same in every run.
func (l *laboratory) countAttempts(run HealthyRun) int {
	if len(l.processes) > 1 || len(l.actions) > 1 || len(run.Background) > 0 {
		return attemptsWhenUnsteady
	}

	return 1
}

// isBackground reports the steps that only write to tables the settings name as the system's own business.
func (l *laboratory) isBackground(moment timeline.Moment) bool {
	signature := moment.Signature()
	if l.background[signature] || (moment.Inferred && l.suspected[signature]) {
		return true
	}

	if len(l.backgroundTables) == 0 || moment.Kind != timeline.Database {
		return false
	}

	for _, statement := range moment.Steps {
		tables := listWrittenTables(statement)
		if len(tables) == 0 {
			return false
		}

		for _, table := range tables {
			if !slices.ContainsFunc(l.backgroundTables, func(pattern string) bool {
				return config.MatchesPattern(pattern, table)
			}) {
				return false
			}
		}
	}

	return true
}

// keepRepeatedInferences leaves out the steps of the first healthy run that only the commit counter showed and that the
// second healthy run did not take. The counter moves for any commit on the server, so a read that runs while something
// else commits looks like a write once, but seldom twice in the same place, while a SELECT that calls a function that
// writes does it every time. A step left out entirely is suspected from then on, so that the crash runs, which count
// steps the same way, skip it too.
func (l *laboratory) keepRepeatedInferences(first, second []timeline.Moment) []timeline.Moment {
	repeats := map[string]int{}
	for _, moment := range second {
		repeats[moment.Signature()]++
	}

	seen := map[string]int{}
	kept := make([]timeline.Moment, 0, len(first))

	for _, moment := range first {
		signature := moment.Signature()
		seen[signature]++

		if moment.Inferred && seen[signature] > repeats[signature] {
			if repeats[signature] == 0 {
				l.suspected[signature] = true
			}

			continue
		}

		kept = append(kept, moment)
	}

	return kept
}

func (l *laboratory) isIgnoredTable(table string) bool {
	return slices.ContainsFunc(l.ignore, func(pattern string) bool {
		return strings.HasSuffix(pattern, ".*") && config.MatchesPattern(strings.TrimSuffix(pattern, ".*"), table)
	})
}

func (l *laboratory) listProcessNames() []string {
	names := make([]string, len(l.processes))
	for i, process := range l.processes {
		names[i] = process.Name
	}

	return names
}

// listPlaces names every table and call in which something differs.
func listPlaces(comparison state.Comparison) []string {
	var places []string

	for _, difference := range comparison.Rows {
		if !slices.Contains(places, difference.Table) {
			places = append(places, difference.Table)
		}
	}

	for _, difference := range comparison.Calls {
		places = append(places, difference.Call)
	}

	return places
}

func describeActions(actions []action.Action) string {
	if len(actions) == 1 {
		return actions[0].String()
	}

	return fmt.Sprintf("%s (%d copies at once)", actions[0], len(actions))
}

func openLaboratory(ctx context.Context, settings *config.Config) (opened *laboratory, err error) {
	opened = &laboratory{
		done:             settings.Done,
		faults:           settings.Faults,
		ignore:           settings.Ignore,
		outage:           settings.Outage,
		idle:             settings.Idle,
		settle:           settings.Settle,
		timeout:          settings.Timeout,
		attempts:         1,
		backgroundTables: settings.Background,
		background:       map[string]bool{},
		suspected:        map[string]bool{},
	}

	defer func() {
		if err != nil {
			err = errors.Join(err, opened.close(ctx))
		}
	}()

	processes := settings.ListProcesses()
	directory := settings.ResolveDirectory(processes[0].Directory)
	opened.actions = fillCopies(settings.Action, settings.Copies, directory)
	opened.resume = opened.actions

	switch {
	case settings.Resume.DeliversNothing:
		opened.resume = nil
	case settings.Resume.Own != nil:
		opened.resume = fillCopies(*settings.Resume.Own, settings.Copies, directory)
	}

	opened.server, err = database.Connect(ctx, settings.Database)
	if err != nil {
		return opened, err
	}

	if err := opened.server.TakeTemplate(ctx); err != nil {
		return opened, err
	}

	databaseEntrances := make([]proxy.Entrance, len(processes))
	outsideEntrances := make([]outside.Entrance, len(processes))

	for i, process := range processes {
		databaseEntrances[i] = proxy.Entrance{Process: process.Name, Address: settings.ProxyAddress(i)}
		outsideEntrances[i] = outside.Entrance{Process: process.Name, Address: settings.OutsideAddress(i)}

		placeholders := settings.Placeholders(i, opened.server.ProxiedURL(settings.ProxyAddress(i)))
		environment := make(map[string]string, len(process.Env))

		for name, value := range process.Env {
			environment[name] = placeholders.Replace(value)
		}

		opened.processes = append(opened.processes, app.Settings{
			Name:        process.Name,
			Command:     config.FillAll(placeholders, process.Command),
			Directory:   settings.ResolveDirectory(process.Directory),
			Environment: environment,
			ReadyURL:    process.Ready,
			KillCommand: config.FillAll(placeholders, process.Kill),
		})
	}

	opened.proxy, err = proxy.Listen(databaseEntrances, opened.server.Address(), opened.server.SourceName())
	if err != nil {
		return opened, err
	}

	if settings.Outside != nil {
		opened.outside, err = outside.Listen(outsideEntrances, settings.Outside.Replies)
		if err != nil {
			return opened, err
		}
	}

	return opened, nil
}

// fillCopies makes one action per copy, with {{copy}} filled in.
func fillCopies(template config.Action, copies int, directory string) []action.Action {
	filled := make([]action.Action, copies)

	for i := range filled {
		copied := config.FillAction(template, i+1)
		filled[i] = action.Action{Request: copied.Request, Command: copied.Command, Directory: directory}
	}

	return filled
}

// close still cleans up when the experiment was interrupted.
func (l *laboratory) close(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	var problems []error

	if l.server != nil {
		problems = append(problems, l.server.Close(ctx))
	}

	if l.proxy != nil {
		problems = append(problems, l.proxy.Close())
	}

	if l.outside != nil {
		problems = append(problems, l.outside.Close())
	}

	return errors.Join(problems...)
}
