package experiment

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nasserwahbeh/halfdone/internal/action"
	"github.com/nasserwahbeh/halfdone/internal/app"
	"github.com/nasserwahbeh/halfdone/internal/config"
	"github.com/nasserwahbeh/halfdone/internal/proxy"
	"github.com/nasserwahbeh/halfdone/internal/state"
	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

const donePollInterval = 50 * time.Millisecond

var errNeverDone = errors.New("the action never finished")

// fleet is every process of the system under test, running in the order they were started.
type fleet struct {
	running []*app.Process
}

// delivery is the first delivery of every copy of the action, which a crash run lets run in the background.
type delivery struct {
	finished chan struct{}
	err      error
}

func (l *laboratory) observeHealthyRun(
	ctx context.Context, shouldShiftSequences bool,
) (observation healthyObservation, err error) {
	if err := l.resetWorld(ctx); err != nil {
		return healthyObservation{}, err
	}

	if shouldShiftSequences {
		if err := l.server.ShiftSequences(ctx); err != nil {
			return healthyObservation{}, err
		}
	}

	line := l.beginTimeline(timeline.Plan{IsBackground: l.isBackground})

	processes, err := l.startFleet(ctx)
	defer func() { err = errors.Join(err, l.killFleet(ctx, processes)) }()

	if err != nil {
		return healthyObservation{}, err
	}

	observation.before, err = l.server.Capture(ctx, l.isIgnoredTable)
	if err != nil {
		return healthyObservation{}, err
	}

	if err := line.Open(ctx); err != nil {
		return healthyObservation{}, err
	}

	observation.background, err = l.learnBackground(ctx, line)
	if err != nil {
		return healthyObservation{}, err
	}

	observation.answer, err = l.deliverAll(ctx, l.actions, false)
	if err != nil {
		return healthyObservation{}, processes.addOutput(err)
	}

	if err := l.waitFinished(ctx, line); err != nil {
		return healthyObservation{}, processes.addOutput(err)
	}

	observation.moments = line.Moments()

	observation.after, err = l.captureState(ctx)
	if err != nil {
		return healthyObservation{}, err
	}

	return observation, nil
}

// learnBackground watches the system before the action, so that whatever it writes on its own, such as a heartbeat,
// is not mistaken for a step of the action. The timeline leaves those steps out for the rest of the run; later runs
// learn them once this one is over, since processes may still be consulting the laboratory now.
func (l *laboratory) learnBackground(ctx context.Context, line *timeline.Timeline) ([]timeline.Moment, error) {
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("watch the idle system: %w", ctx.Err())
	case <-time.After(l.idle):
	}

	return line.LearnBackground(), nil
}

// rememberBackground makes later runs leave out what one run learned the system does on its own. A step that was only
// inferred to write is left out only when it is inferred again, as the timeline does.
func (l *laboratory) rememberBackground(learned []timeline.Moment) {
	for _, moment := range learned {
		if moment.Inferred {
			l.suspected[moment.Signature()] = true
		} else {
			l.background[moment.Signature()] = true
		}
	}
}

// crashAt tries a crash a few times when other processes or copies can take a different path in each run.
func (l *laboratory) crashAt(
	ctx context.Context, crash Crash, target timeline.Target, expected state.State, rules state.Rules,
) (Crash, error) {
	for attempt := 1; ; attempt++ {
		tried, err := l.tryCrash(ctx, crash, target, expected, rules)
		if err != nil || tried.Outcome != Unreached || attempt >= l.attempts {
			return tried, err
		}
	}
}

// tryCrash runs the action until the target moment, does what the fault calls for, lets the system recover, and
// compares what it is left with.
func (l *laboratory) tryCrash(
	ctx context.Context, crash Crash, target timeline.Target, expected state.State, rules state.Rules,
) (judged Crash, err error) {
	if err := l.resetWorld(ctx); err != nil {
		return Crash{}, err
	}

	scope := timeline.Culprit
	if crash.Fault == config.Crash {
		scope = timeline.Everyone
	}

	line := l.beginTimeline(timeline.Plan{Target: target, Scope: scope, IsBackground: l.isBackground})

	processes, err := l.startFleet(ctx)
	defer func() { err = errors.Join(err, l.killFleet(ctx, processes)) }()

	// A system that started twice in the healthy runs and fails to start now, before anything was crashed, tells
	// nothing about this step. It is not tried rather than ending the whole experiment.
	if err != nil {
		if ctx.Err() != nil {
			return Crash{}, err
		}

		crash.Outcome = Unreached
		crash.Problem = fmt.Sprintf("the system did not start for this run: %v", err)

		return crash, nil
	}

	if err := line.Open(ctx); err != nil {
		return Crash{}, err
	}

	deliveryCtx, cancelDelivery := context.WithCancel(ctx)
	defer cancelDelivery()

	delivered := l.deliverInBackground(deliveryCtx)

	if problem := l.waitForTarget(ctx, line, delivered); problem != nil {
		if errors.Is(problem, errUnreached) {
			crash.Outcome = Unreached
			crash.Problem = processes.addOutput(problem).Error()

			return crash, nil
		}

		return Crash{}, problem
	}

	crash.Process = line.Culprit()

	return l.recover(ctx, crash, line, processes, delivered, expected, rules)
}

// waitForTarget returns once the plug has been pulled, or with errUnreached when the action ended without getting
// there.
func (l *laboratory) waitForTarget(ctx context.Context, line *timeline.Timeline, delivered *delivery) error {
	select {
	case <-line.Frozen():
		return nil
	case <-delivered.finished:
	}

	deliveryErr := delivered.err

	err := l.waitFinished(ctx, line)

	switch {
	case line.IsFrozen():
		return nil
	case err != nil && !errors.Is(err, timeline.ErrNeverQuiet) && !errors.Is(err, errNeverDone):
		return err
	case deliveryErr != nil:
		return fmt.Errorf("%w: %w", errUnreached, deliveryErr)
	case err != nil:
		return fmt.Errorf("%w: %w", errUnreached, err)
	default:
		return errUnreached
	}
}

// recover does what the fault calls for, delivers whatever is to be delivered after a crash, waits for the system to
// finish, and compares.
func (l *laboratory) recover(
	ctx context.Context, crash Crash, line *timeline.Timeline, processes *fleet, delivered *delivery,
	expected state.State, rules state.Rules,
) (Crash, error) {
	if problem, err := l.applyFault(ctx, crash, line, processes); err != nil || problem != nil {
		if err != nil {
			return Crash{}, err
		}

		crash.Outcome = Stuck
		crash.Problem = problem.Error()

		return crash, nil
	}

	l.awaitDelivery(ctx, delivered)

	if len(l.resume) > 0 {
		crash.Answer, _ = l.deliverAll(ctx, l.resume, true)
	}

	if err := l.waitFinished(ctx, line); err != nil {
		if ctx.Err() != nil {
			return Crash{}, err
		}

		crash.Outcome = Stuck
		crash.Problem = processes.addOutput(err).Error()

		return crash, nil
	}

	actual, err := l.captureState(ctx)
	if err != nil {
		return Crash{}, err
	}

	crash.Comparison = state.Compare(expected, actual, rules)
	crash.Outcome = Damaged

	if crash.Comparison.IsClean() {
		crash.Outcome = Recovered
	}

	return crash, nil
}

// applyFault returns a problem when a process does not come back, and an error when the experiment cannot go on.
func (l *laboratory) applyFault(
	ctx context.Context, crash Crash, line *timeline.Timeline, processes *fleet,
) (problem, err error) {
	switch crash.Fault {
	case config.Kill:
		position := slices.IndexFunc(l.processes, func(process app.Settings) bool { return process.Name == crash.Process })
		if position < 0 {
			return nil, fmt.Errorf("no process is called %q", crash.Process)
		}

		backends := l.proxy.Backends(crash.Process)
		if err := l.killProcess(ctx, processes.running[position]); err != nil {
			return nil, err
		}

		if err := l.waitGone(ctx, backends); err != nil {
			return nil, err
		}

		line.Thaw()

		if problem := l.restartProcess(ctx, processes, position); problem != nil {
			return problem, nil
		}

		return l.restartExited(ctx, processes), nil
	case config.Disconnect:
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait out the outage: %w", ctx.Err())
		case <-time.After(l.outage):
		}

		line.Thaw()

		return l.restartExited(ctx, processes), nil
	default:
		if err := l.killFleet(ctx, processes); err != nil {
			return nil, err
		}

		line.Thaw()

		restarted, err := l.startFleet(ctx)
		processes.running = restarted.running

		if ctx.Err() != nil {
			return nil, err
		}

		return err, nil
	}
}

// restartExited starts again any process that stopped on its own, as a supervisor would.
func (l *laboratory) restartExited(ctx context.Context, processes *fleet) error {
	for position, process := range processes.running {
		if !process.HasExited() {
			continue
		}

		if problem := l.restartProcess(ctx, processes, position); problem != nil {
			return problem
		}
	}

	return nil
}

func (l *laboratory) restartProcess(ctx context.Context, processes *fleet, position int) error {
	process, err := l.startProcess(ctx, l.processes[position])
	processes.running[position] = process

	return err
}

func (l *laboratory) resetWorld(ctx context.Context) error {
	if l.outside != nil {
		l.outside.Forget()
	}

	return l.server.ResetWorkspace(ctx)
}

func (l *laboratory) beginTimeline(plan timeline.Plan) *timeline.Timeline {
	line := timeline.New(l.server.CountCommits, plan)

	l.proxy.SetStage(proxy.Stage{
		Database:    l.server.WorkspaceName(),
		Timeline:    line,
		CheckWrites: l.server.CheckWrites,
	})

	if l.outside != nil {
		l.outside.SetTimeline(line)
	}

	return line
}

// startFleet starts every process in order and waits for each to be ready before starting the next. The fleet it
// returns holds whatever was started, even when a later process failed.
func (l *laboratory) startFleet(ctx context.Context) (*fleet, error) {
	started := &fleet{running: make([]*app.Process, len(l.processes))}

	for position, settings := range l.processes {
		process, err := l.startProcess(ctx, settings)
		started.running[position] = process

		if err != nil {
			return started, err
		}
	}

	return started, nil
}

func (l *laboratory) startProcess(ctx context.Context, settings app.Settings) (*app.Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("start the %s: %w", settings.Name, err)
	}

	process, err := app.Start(settings)
	if err != nil {
		return nil, err
	}

	readyCtx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()

	return process, process.WaitReady(readyCtx)
}

// killFleet kills every process, last started first, and waits for PostgreSQL to notice, because it rolls back
// unfinished work only then.
func (l *laboratory) killFleet(ctx context.Context, processes *fleet) error {
	if processes == nil {
		return nil
	}

	var problems []error

	for _, process := range slices.Backward(processes.running) {
		problems = append(problems, l.killProcess(ctx, process))
	}

	if err := errors.Join(problems...); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	return l.server.WaitDisconnected(ctx)
}

func (l *laboratory) killProcess(ctx context.Context, process *app.Process) error {
	if process == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	return process.Kill(ctx)
}

func (l *laboratory) waitGone(ctx context.Context, backends []uint32) error {
	ctx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()

	return l.server.WaitGone(ctx, backends)
}

// deliverInBackground delivers every copy of the action and reports once all of them have been answered.
func (l *laboratory) deliverInBackground(ctx context.Context) *delivery {
	delivered := &delivery{finished: make(chan struct{})}

	go func() {
		defer close(delivered.finished)
		_, delivered.err = l.deliverAll(ctx, l.actions, false)
	}()

	return delivered
}

// awaitDelivery lets the first delivery end before anything is delivered again, as a sender waits for its answer
// before it retries.
func (l *laboratory) awaitDelivery(ctx context.Context, delivered *delivery) {
	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()

	select {
	case <-delivered.finished:
	case <-ctx.Done():
	}
}

// deliverAll delivers every action at the same time and returns the first one's answer. Redelivering keeps trying
// until each is accepted and never fails, because an app may well answer "already done", and only what it leaves
// behind says whether that was right.
func (l *laboratory) deliverAll(ctx context.Context, actions []action.Action, isRedelivery bool) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()

	answers := make([]string, len(actions))
	problems := make([]error, len(actions))

	var deliveries sync.WaitGroup

	for i, delivered := range actions {
		deliveries.Go(func() {
			if isRedelivery {
				answers[i], problems[i] = delivered.Redeliver(ctx)
				if answers[i] == "" && problems[i] != nil {
					answers[i] = problems[i].Error()
				}

				problems[i] = nil

				return
			}

			answers[i], problems[i] = delivered.Deliver(ctx)
			if problems[i] != nil {
				problems[i] = fmt.Errorf("deliver %s: %w", delivered, problems[i])
			}
		})
	}

	deliveries.Wait()

	return answers[0], errors.Join(problems...)
}

// waitFinished waits until the done query says so, when there is one, and then until nothing changes any more. It
// returns early when the plug is pulled.
func (l *laboratory) waitFinished(ctx context.Context, line *timeline.Timeline) error {
	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()

	if l.done != "" {
		if err := l.waitDone(ctx, line); err != nil {
			return err
		}
	}

	return line.WaitQuiet(ctx, l.settle)
}

func (l *laboratory) waitDone(ctx context.Context, line *timeline.Timeline) error {
	err := l.server.WaitDone(ctx, l.done, donePollInterval, line.IsWaitingForThaw)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %s did not become true in time", errNeverDone, l.done)
	}

	return err
}

func (l *laboratory) captureState(ctx context.Context) (state.State, error) {
	tables, err := l.server.Capture(ctx, l.isIgnoredTable)
	if err != nil {
		return state.State{}, err
	}

	captured := state.State{Tables: tables}
	if l.outside != nil {
		captured.Calls = l.outside.Calls()
	}

	return captured, nil
}

// addOutput appends what the processes printed last, which is often the real explanation.
func (f *fleet) addOutput(problem error) error {
	if f == nil {
		return problem
	}

	for _, process := range f.running {
		if process != nil {
			problem = process.AddOutput(problem)
		}
	}

	return problem
}
