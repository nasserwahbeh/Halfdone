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

const cleanupTimeout = 30 * time.Second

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
	server  *database.Server
	proxy   *proxy.Proxy
	outside *outside.Service
	app     app.Settings
	action  action.Action
	settle  time.Duration
	timeout time.Duration
}

// healthyObservation is what one undisturbed run looked like from start to end.
type healthyObservation struct {
	answer  string
	moments []timeline.Moment
	before  []state.Table
	after   state.State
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

	second, err := lab.observeHealthyRun(ctx, true)
	if err != nil {
		return Findings{}, fmt.Errorf("second healthy run: %w", err)
	}

	rules, err := learnRules(first, second, settings.Ignore)
	if err != nil {
		return Findings{}, err
	}

	healthyRun := HealthyRun{Answer: first.answer, Moments: first.moments, Uncompared: rules.Volatile.Names()}
	observer.ObserveHealthyRun(healthyRun)

	crashes := make([]Crash, 0, len(first.moments))

	for i, moment := range first.moments {
		crash, err := lab.crashAfter(ctx, i+1, moment, first.after, rules)
		if err != nil {
			return Findings{}, fmt.Errorf("crash %d: %w", i+1, err)
		}

		observer.ObserveCrash(crash)

		crashes = append(crashes, crash)
	}

	return Findings{
		Action:     lab.action.String(),
		StartedAt:  startedAt,
		Duration:   time.Since(startedAt),
		HealthyRun: healthyRun,
		Crashes:    crashes,
	}, nil
}

// learnRules finds out what differs between two healthy runs. The second one started with its id counters moved, so
// anything built from a generated id shows up here instead of looking like damage later.
func learnRules(first, second healthyObservation, ignored []string) (state.Rules, error) {
	if len(first.moments) == 0 {
		return state.Rules{}, errNothingPermanent
	}

	rules := state.LearnRules(first.before, first.after.Tables, second.after.Tables)

	for _, column := range ignored {
		separator := strings.LastIndexByte(column, '.')
		rules.Volatile.Add(column[:separator], column[separator+1:])
	}

	if len(first.moments) != len(second.moments) {
		return state.Rules{}, fmt.Errorf(
			"%w: %d permanent steps, then %d", errUnrepeatable, len(first.moments), len(second.moments),
		)
	}

	comparison := state.Compare(first.after, second.after, rules)
	if !comparison.IsClean() {
		return state.Rules{}, fmt.Errorf("%w: compare %s", errUnrepeatable, strings.Join(listPlaces(comparison), ", "))
	}

	return rules, nil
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

func openLaboratory(ctx context.Context, settings *config.Config) (opened *laboratory, err error) {
	opened = &laboratory{
		action: action.Action{
			Request:   settings.Action.Request,
			Command:   settings.Action.Command,
			Directory: settings.ResolveDirectory(settings.App.Directory),
		},
		settle:  settings.Settle,
		timeout: settings.Timeout,
	}

	defer func() {
		if err != nil {
			err = errors.Join(err, opened.close(ctx))
		}
	}()

	opened.server, err = database.Connect(ctx, settings.Database)
	if err != nil {
		return opened, err
	}

	if err := opened.server.TakeTemplate(ctx); err != nil {
		return opened, err
	}

	opened.proxy, err = proxy.Listen(settings.Proxy, opened.server.Address(), opened.server.SourceName())
	if err != nil {
		return opened, err
	}

	if settings.Outside != nil {
		opened.outside, err = outside.Listen(settings.Outside.Listen, settings.Outside.Replies)
		if err != nil {
			return opened, err
		}
	}

	opened.app = app.Settings{
		Command:     settings.App.Command,
		Directory:   settings.ResolveDirectory(settings.App.Directory),
		Environment: settings.FillEnvironment(opened.server.ProxiedURL(settings.Proxy)),
		ReadyURL:    settings.App.Ready,
		KillCommand: settings.App.Kill,
	}

	return opened, nil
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
