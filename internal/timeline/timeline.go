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
}

// CommitCounter returns a number that grows whenever PostgreSQL finishes a transaction that wrote something.
type CommitCounter func(ctx context.Context) (uint64, error)

// Timeline records moments and freezes at the one it was told to pull the plug on.
type Timeline struct {
	countCommits CommitCounter
	pullAt       int
	frozen       chan struct{}

	mu             sync.Mutex
	isOpen         bool
	moments        []Moment
	commitsSeen    uint64
	lastChangeTime time.Time
	err            error
}

// New creates a closed timeline. A pullAt of zero never pulls the plug; otherwise it is the 1-based moment to stop at.
func New(countCommits CommitCounter, pullAt int) *Timeline {
	return &Timeline{
		countCommits: countCommits,
		pullAt:       pullAt,
		frozen:       make(chan struct{}),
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

// RecordTransaction reports a transaction that ended successfully and returns whether the plug was pulled on it.
//
// A SELECT can call a function that writes, which its command tag does not reveal. When isKnownWrite is false the
// transaction only counts if the commit counter moved.
func (t *Timeline) RecordTransaction(statements []string, isKnownWrite bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	if !t.isOpen || t.IsFrozen() {
		return t.IsFrozen()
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

	return t.record(Moment{Kind: Database, Steps: statements})
}

// RecordCall reports a call another service has accepted and returns whether the plug was pulled on it.
func (t *Timeline) RecordCall(call string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	if !t.isOpen || t.IsFrozen() {
		return t.IsFrozen()
	}

	return t.record(Moment{Kind: Outside, Steps: []string{call}})
}

// Frozen is closed at the instant the plug is pulled.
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

		if t.IsFrozen() || time.Since(t.lastChangeAfter(started)) >= period {
			return nil
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", ErrNeverQuiet, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (t *Timeline) record(moment Moment) bool {
	t.moments = append(t.moments, moment)
	t.lastChangeTime = time.Now()

	if len(t.moments) != t.pullAt {
		return false
	}

	close(t.frozen)

	return true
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
