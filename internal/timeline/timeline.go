// Package timeline orders everything an action makes permanent and pulls the plug at one chosen point.
package timeline

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	quietPollInterval = 10 * time.Millisecond
	countTimeout      = 10 * time.Second
)

// ErrNeverQuiet is returned when an app keeps making changes for as long as it is watched.
var ErrNeverQuiet = errors.New("the app never stopped making changes")

// closedChannel is handed to anyone who asks about a process that is already cut off.
var closedChannel = func() chan struct{} {
	channel := make(chan struct{})
	close(channel)

	return channel
}()

// Kind says where a moment took effect.
type Kind string

const (
	// Database is a transaction that PostgreSQL has committed.
	Database Kind = "database"
	// Outside is a call that another service has accepted.
	Outside Kind = "outside"
)

// Moment is something that has permanently happened, whether or not the app has heard about it yet.
type Moment struct {
	Kind Kind `json:"kind"`
	// Process is the name of the process that took the step.
	Process string   `json:"process,omitempty"`
	Steps   []string `json:"steps"`
	// Inferred is set when the only sign of a write was the commit counter, which another process's commit moves too.
	Inferred bool `json:"inferred,omitempty"`
}

// Target is the moment to pull the plug on: the nth time a step with this signature happens. The zero value never
// pulls it.
type Target struct {
	Signature  string
	Occurrence int
}

// Scope says who loses their connections when the plug is pulled.
type Scope int

const (
	// Everyone loses them, as when the power goes out.
	Everyone Scope = iota
	// Culprit is only the process that took the step.
	Culprit
)

// Plan says when to pull the plug, on whom, and which steps not to count.
type Plan struct {
	Target Target
	Scope  Scope
	// IsBackground reports the steps the system takes on its own, such as heartbeats. They are not recorded, so they
	// can neither be crashed on nor keep the system from looking quiet.
	IsBackground func(Moment) bool
}

// CommitCounter returns a number that grows whenever PostgreSQL finishes a transaction that wrote something.
type CommitCounter func(ctx context.Context) (uint64, error)

// Timeline records moments and freezes at the one it was told to pull the plug on.
type Timeline struct {
	countCommits CommitCounter
	plan         Plan
	frozen       chan struct{}

	mu             sync.Mutex
	isOpen         bool
	isThawed       bool
	culprit        string
	severed        map[string]chan struct{}
	learned        map[string]bool
	suspected      map[string]bool
	moments        []Moment
	occurrences    map[string]int
	commitsSeen    uint64
	lastChangeTime time.Time
	err            error
}

// New creates a closed timeline.
func New(countCommits CommitCounter, plan Plan) *Timeline {
	if plan.IsBackground == nil {
		plan.IsBackground = func(Moment) bool { return false }
	}

	return &Timeline{
		countCommits: countCommits,
		plan:         plan,
		frozen:       make(chan struct{}),
		severed:      map[string]chan struct{}{},
		learned:      map[string]bool{},
		suspected:    map[string]bool{},
		occurrences:  map[string]int{},
	}
}

// Open starts recording.
func (t *Timeline) Open(ctx context.Context) error {
	commits, err := t.countCommits(ctx)
	if err != nil {
		return fmt.Errorf("count commits: %w", err)
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	t.isOpen = true
	t.commitsSeen = commits
	t.lastChangeTime = time.Now()

	return nil
}

// RecordTransaction reports a transaction that a process ended successfully, and returns whether that process has to
// lose its connection before it hears about it.
//
// A SELECT can call a function that writes, which its command tag does not reveal. When isKnownWrite is false the
// transaction only counts if the commit counter moved.
func (t *Timeline) RecordTransaction(process string, statements []string, isKnownWrite bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.isSeveredLocked(process) {
		return true
	}

	if !t.isOpen {
		return false
	}

	ctx, cancel := context.WithTimeout(context.Background(), countTimeout)
	defer cancel()

	commits, err := t.countCommits(ctx)
	if err != nil {
		t.err = fmt.Errorf("count commits: %w", err)
		return false
	}

	hasNewCommit := commits > t.commitsSeen
	t.commitsSeen = commits

	if !isKnownWrite && !hasNewCommit {
		return false
	}

	return t.record(Moment{Kind: Database, Process: process, Steps: statements, Inferred: !isKnownWrite})
}

// RecordCall reports a call another service has accepted, and returns whether the process that made it has to lose
// its connection before it hears the answer.
func (t *Timeline) RecordCall(process, call string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.isSeveredLocked(process) {
		return true
	}

	if !t.isOpen {
		return false
	}

	return t.record(Moment{Kind: Outside, Process: process, Steps: []string{call}})
}

// Frozen is closed at the instant the plug is pulled, and stays closed.
func (t *Timeline) Frozen() <-chan struct{} {
	return t.frozen
}

// IsFrozen reports whether the plug has been pulled.
func (t *Timeline) IsFrozen() bool {
	select {
	case <-t.frozen:
		return true
	default:
		return false
	}
}

// Culprit is the process that took the step the plug was pulled on.
func (t *Timeline) Culprit() string {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.culprit
}

// Severed is closed when a process has to lose every connection it has.
func (t *Timeline) Severed(process string) <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.isSeveredLocked(process) {
		return closedChannel
	}

	channel, isKnown := t.severed[process]
	if !isKnown {
		channel = make(chan struct{})
		t.severed[process] = channel
	}

	return channel
}

// IsSevered reports whether a process is cut off right now.
func (t *Timeline) IsSevered(process string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.isSeveredLocked(process)
}

// Thaw lets every process connect again, once whatever the crash called for has been done. The timeline keeps
// recording, but pulls no plug again.
func (t *Timeline) Thaw() {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.isThawed = true
}

// LearnBackground treats every step recorded so far as something the system does on its own, forgets them, and
// returns them. Steps with the same signatures are not recorded from then on, except that a step only inferred while
// idle is still recorded when it is seen writing for certain: a poll that matched nothing while another process
// committed looks like a write, and the same poll claiming a job later is one.
func (t *Timeline) LearnBackground() []Moment {
	t.mu.Lock()
	defer t.mu.Unlock()

	learned := t.moments
	for _, moment := range learned {
		if moment.Inferred {
			t.suspected[moment.Signature()] = true
		} else {
			t.learned[moment.Signature()] = true
		}
	}

	t.moments = nil
	clear(t.occurrences)

	return learned
}

// Moments returns everything recorded so far, in order.
func (t *Timeline) Moments() []Moment {
	t.mu.Lock()
	defer t.mu.Unlock()

	return append([]Moment(nil), t.moments...)
}

// WaitQuiet blocks until nothing has changed for the given period, or the plug is pulled.
func (t *Timeline) WaitQuiet(ctx context.Context, period time.Duration) error {
	ticker := time.NewTicker(quietPollInterval)
	defer ticker.Stop()

	started := time.Now()

	for {
		if err := t.failure(); err != nil {
			return err
		}

		if t.IsWaitingForThaw() || time.Since(t.lastChangeAfter(started)) >= period {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", ErrNeverQuiet, ctx.Err())
		case <-ticker.C:
		}
	}
}

// record keeps a moment and pulls the plug if it is the target.
func (t *Timeline) record(moment Moment) bool {
	signature := moment.Signature()
	if t.learned[signature] || (moment.Inferred && t.suspected[signature]) || t.plan.IsBackground(moment) {
		return false
	}

	t.moments = append(t.moments, moment)
	t.lastChangeTime = time.Now()
	t.occurrences[signature]++

	target := t.plan.Target
	if t.IsFrozen() || signature != target.Signature || t.occurrences[signature] != target.Occurrence {
		return false
	}

	t.culprit = moment.Process
	close(t.frozen)

	for process, channel := range t.severed {
		if t.plan.Scope == Everyone || process == t.culprit {
			close(channel)
			delete(t.severed, process)
		}
	}

	return true
}

func (t *Timeline) isSeveredLocked(process string) bool {
	if t.isThawed || !t.IsFrozen() {
		return false
	}

	return t.plan.Scope == Everyone || process == t.culprit
}

// IsWaitingForThaw reports whether the plug has been pulled and the crash has not been dealt with yet.
func (t *Timeline) IsWaitingForThaw() bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.IsFrozen() && !t.isThawed
}

func (t *Timeline) failure() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.err
}

func (t *Timeline) lastChangeAfter(start time.Time) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.lastChangeTime.After(start) {
		return t.lastChangeTime
	}

	return start
}
