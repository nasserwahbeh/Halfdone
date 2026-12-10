package experiment

import (
	"context"
	"errors"
	"fmt"

	"github.com/nasserwahbeh/halfdone/internal/app"
	"github.com/nasserwahbeh/halfdone/internal/proxy"
	"github.com/nasserwahbeh/halfdone/internal/state"
	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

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

	line := l.beginTimeline(0)

	process, err := l.startApp(ctx)
	if err != nil {
		return healthyObservation{}, err
	}
	defer func() { err = errors.Join(err, l.killApp(ctx, process)) }()

	if err := l.waitReady(ctx, process); err != nil {
		return healthyObservation{}, err
	}

	observation.before, err = l.server.Capture(ctx)
	if err != nil {
		return healthyObservation{}, err
	}

	if err := line.Open(ctx); err != nil {
		return healthyObservation{}, err
	}

	observation.answer, err = l.deliver(ctx)
	if err != nil {
		return healthyObservation{}, process.AddOutput(fmt.Errorf("deliver %s: %w", l.action, err))
	}

	if err := l.waitQuiet(ctx, line); err != nil {
		return healthyObservation{}, err
	}

	observation.moments = line.Moments()

	observation.after, err = l.captureState(ctx)
	if err != nil {
		return healthyObservation{}, err
	}

	return observation, nil
}

func (l *laboratory) crashAfter(
	ctx context.Context, number int, moment timeline.Moment, expected state.State, rules state.Rules,
) (Crash, error) {
	crash := Crash{Number: number, Moment: moment}

	err := l.pullPlug(ctx, number)
	if errors.Is(err, errUnreached) {
		crash.Outcome = Unreached
		crash.Problem = err.Error()

		return crash, nil
	}

	if err != nil {
		return Crash{}, err
	}

	return l.recoverFrom(ctx, crash, expected, rules)
}

// pullPlug runs the action until the given moment and kills the app before it can hear that the moment happened.
func (l *laboratory) pullPlug(ctx context.Context, number int) (err error) {
	if err := l.resetWorld(ctx); err != nil {
		return err
	}

	line := l.beginTimeline(number)

	process, err := l.startApp(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, l.killApp(ctx, process)) }()

	if err := l.waitReady(ctx, process); err != nil {
		return err
	}

	if err := line.Open(ctx); err != nil {
		return err
	}

	deliveryCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	delivery := make(chan error, 1)

	go func() {
		_, err := l.deliver(deliveryCtx)
		delivery <- err
	}()

	var deliveryErr error

	select {
	case <-line.Frozen():
		return nil
	case deliveryErr = <-delivery:
	}

	if err := l.waitQuiet(ctx, line); err != nil {
		return err
	}

	if line.IsFrozen() {
		return nil
	}

	if deliveryErr != nil {
		return process.AddOutput(fmt.Errorf("%w: %w", errUnreached, deliveryErr))
	}

	return errUnreached
}

// recoverFrom starts the app again on whatever the crash left behind, delivers the action again, and compares.
func (l *laboratory) recoverFrom(
	ctx context.Context, crash Crash, expected state.State, rules state.Rules,
) (recovered Crash, err error) {
	line := l.beginTimeline(0)

	process, err := l.startApp(ctx)
	if err != nil {
		return Crash{}, err
	}
	defer func() { err = errors.Join(err, l.killApp(ctx, process)) }()

	if err := l.waitReady(ctx, process); err != nil {
		if ctx.Err() != nil {
			return Crash{}, err
		}

		crash.Outcome = Stuck
		crash.Problem = err.Error()

		return crash, nil
	}

	if err := line.Open(ctx); err != nil {
		return Crash{}, err
	}

	crash.Answer = l.redeliver(ctx)

	if err := l.waitQuiet(ctx, line); err != nil {
		return Crash{}, err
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

func (l *laboratory) resetWorld(ctx context.Context) error {
	if l.outside != nil {
		l.outside.Forget()
	}

	return l.server.ResetWorkspace(ctx)
}

func (l *laboratory) beginTimeline(pullAt int) *timeline.Timeline {
	line := timeline.New(l.server.CountCommits, pullAt)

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

func (l *laboratory) startApp(ctx context.Context) (*app.Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("start the app: %w", err)
	}

	return app.Start(l.app)
}

func (l *laboratory) waitReady(ctx context.Context, process *app.Process) error {
	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()

	return process.WaitReady(ctx)
}

// killApp also waits for PostgreSQL to notice, because it rolls back unfinished work only then.
func (l *laboratory) killApp(ctx context.Context, process *app.Process) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	if err := process.Kill(ctx); err != nil {
		return err
	}

	return l.server.WaitDisconnected(ctx)
}

func (l *laboratory) deliver(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()

	return l.action.Deliver(ctx)
}

// redeliver does not fail when the app rejects the retry. An app may well answer "already done", and only what it
// leaves behind says whether that was right.
func (l *laboratory) redeliver(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()

	answer, err := l.action.Redeliver(ctx)
	if answer == "" && err != nil {
		return err.Error()
	}

	return answer
}

func (l *laboratory) waitQuiet(ctx context.Context, line *timeline.Timeline) error {
	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()

	return line.WaitQuiet(ctx, l.settle)
}

func (l *laboratory) captureState(ctx context.Context) (state.State, error) {
	tables, err := l.server.Capture(ctx)
	if err != nil {
		return state.State{}, err
	}

	captured := state.State{Tables: tables}
	if l.outside != nil {
		captured.Calls = l.outside.Calls()
	}

	return captured, nil
}
