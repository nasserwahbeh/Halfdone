package timeline

import (
	"context"
	"errors"
	"testing"
	"time"
)

const testPatience = 5 * time.Second

func TestTimelinePullsThePlugAtTheChosenMoment(t *testing.T) {
	line := openTimeline(t, 2, func() uint64 { return 0 })

	if line.RecordTransaction([]string{"insert"}, true) {
		t.Fatal("pulled the plug too early")
	}

	if !line.RecordCall("POST /charges") {
		t.Fatal("did not pull the plug")
	}

	select {
	case <-line.Frozen():
	default:
		t.Error("the timeline is not frozen")
	}

	if !line.RecordTransaction([]string{"update"}, true) {
		t.Error("a frozen timeline let a transaction through")
	}

	if count := len(line.Moments()); count != 2 {
		t.Errorf("recorded %d moments after freezing", count)
	}
}

func TestTimelineOnlyCountsReadsThatWrote(t *testing.T) {
	commits := uint64(5)
	line := openTimeline(t, 0, func() uint64 { return commits })

	line.RecordTransaction([]string{"select 1"}, false)

	commits++

	line.RecordTransaction([]string{"select pay()"}, false)
	line.RecordTransaction([]string{"select 2"}, false)

	moments := line.Moments()
	if len(moments) != 1 || moments[0].Steps[0] != "select pay()" {
		t.Errorf("recorded %+v", moments)
	}
}

func TestTimelineIgnoresEverythingBeforeItOpens(t *testing.T) {
	line := New(func(context.Context) (uint64, error) { return 0, nil }, 1)

	if line.RecordTransaction([]string{"migrate"}, true) || line.RecordCall("POST /started") {
		t.Error("pulled the plug while closed")
	}

	if len(line.Moments()) != 0 {
		t.Error("recorded a moment while closed")
	}
}

func TestWaitQuietOutlastsLateChanges(t *testing.T) {
	line := openTimeline(t, 0, func() uint64 { return 0 })
	ctx, cancel := context.WithTimeout(t.Context(), testPatience)
	t.Cleanup(cancel)

	go func() {
		time.Sleep(50 * time.Millisecond)
		line.RecordCall("POST /emails")
	}()

	if err := line.WaitQuiet(ctx, 150*time.Millisecond); err != nil {
		t.Fatal(err)
	}

	if len(line.Moments()) != 1 {
		t.Error("stopped waiting before the late change")
	}
}

func TestWaitQuietGivesUpOnRestlessApps(t *testing.T) {
	line := openTimeline(t, 0, func() uint64 { return 0 })
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	t.Cleanup(cancel)

	if err := line.WaitQuiet(ctx, testPatience); !errors.Is(err, ErrNeverQuiet) {
		t.Errorf("got %v", err)
	}
}

func openTimeline(t *testing.T, pullAt int, countCommits func() uint64) *Timeline {
	t.Helper()

	line := New(func(context.Context) (uint64, error) { return countCommits(), nil }, pullAt)
	if err := line.Open(t.Context()); err != nil {
		t.Fatal(err)
	}

	return line
}
