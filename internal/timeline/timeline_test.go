package timeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const testPatience = 5 * time.Second

func TestTimelinePullsThePlugAtTheChosenMoment(t *testing.T) {
	charge := Moment{Kind: Outside, Process: "app", Steps: []string{"POST /charges"}}
	line := openTimeline(t, Plan{Target: Target{Signature: charge.Signature(), Occurrence: 1}}, func() uint64 { return 0 })

	if line.RecordTransaction("app", []string{"insert"}, true) {
		t.Fatal("pulled the plug too early")
	}

	if !line.RecordCall("app", "POST /charges") {
		t.Fatal("did not pull the plug")
	}

	select {
	case <-line.Frozen():
	default:
		t.Error("the timeline is not frozen")
	}

	if !line.RecordTransaction("app", []string{"update"}, true) {
		t.Error("a frozen timeline let a transaction through")
	}

	if count := len(line.Moments()); count != 2 {
		t.Errorf("recorded %d moments after freezing", count)
	}
}

func TestTimelineFindsTheSameStepWithOtherValues(t *testing.T) {
	second := Moment{Kind: Database, Process: "app", Steps: []string{"insert into orders values (2, 'lamp')"}}
	line := openTimeline(t, Plan{Target: Target{Signature: second.Signature(), Occurrence: 2}}, func() uint64 { return 0 })

	if line.RecordTransaction("app", []string{"insert into orders values (1, 'desk')"}, true) {
		t.Fatal("pulled the plug on the first occurrence")
	}

	if line.RecordTransaction("app", []string{"update stock set count = 3"}, true) {
		t.Fatal("pulled the plug on another step")
	}

	if !line.RecordTransaction("app", []string{"insert into orders values (7, 'chair')"}, true) {
		t.Error("did not pull the plug on the second occurrence")
	}
}

func TestTimelineCutsOffOnlyTheCulprit(t *testing.T) {
	claim := Moment{Kind: Database, Process: "worker", Steps: []string{"update tasks set owner = 1"}}
	plan := Plan{Target: Target{Signature: claim.Signature(), Occurrence: 1}, Scope: Culprit}
	line := openTimeline(t, plan, func() uint64 { return 0 })

	workerSevered := line.Severed("worker")
	engineSevered := line.Severed("engine")

	if !line.RecordTransaction("worker", []string{"update tasks set owner = 1"}, true) {
		t.Fatal("did not pull the plug")
	}

	if culprit := line.Culprit(); culprit != "worker" {
		t.Errorf("the culprit is %q", culprit)
	}

	assertClosed(t, workerSevered, true)
	assertClosed(t, engineSevered, false)

	if line.RecordTransaction("engine", []string{"update leases"}, true) {
		t.Error("cut off a process that did nothing wrong")
	}

	if !line.RecordTransaction("worker", []string{"insert into results"}, true) {
		t.Error("let the culprit carry on")
	}

	line.Thaw()

	if line.IsSevered("worker") || line.RecordTransaction("worker", []string{"update tasks set owner = 2"}, true) {
		t.Error("kept the culprit cut off after the thaw")
	}

	if count := len(line.Moments()); count != 3 {
		t.Errorf("recorded %d moments", count)
	}
}

func TestTimelineSkipsBackgroundSteps(t *testing.T) {
	isHeartbeat := func(moment Moment) bool { return strings.Contains(moment.Steps[0], "heartbeat") }
	line := openTimeline(t, Plan{IsBackground: isHeartbeat}, func() uint64 { return 0 })

	line.RecordTransaction("worker", []string{"update workers set heartbeat = now()"}, true)
	line.RecordTransaction("worker", []string{"insert into orders"}, true)

	if moments := line.Moments(); len(moments) != 1 || moments[0].Steps[0] != "insert into orders" {
		t.Errorf("recorded %+v", moments)
	}
}

func TestTimelineLearnsWhatHappensWhileIdle(t *testing.T) {
	line := openTimeline(t, Plan{}, func() uint64 { return 0 })

	line.RecordTransaction("engine", []string{"update leases set until = now() + interval '5 s' where owner = 1"}, true)

	if learned := line.LearnBackground(); len(learned) != 1 || len(line.Moments()) != 0 {
		t.Fatalf("learned %+v and kept %+v", learned, line.Moments())
	}

	line.RecordTransaction("engine", []string{"update leases set until = now() + interval '9 s' where owner = 2"}, true)
	line.RecordTransaction("engine", []string{"insert into orders values (1)"}, true)

	if moments := line.Moments(); len(moments) != 1 || moments[0].Steps[0] != "insert into orders values (1)" {
		t.Errorf("recorded %+v", moments)
	}
}

func TestTimelineStillRecordsCertainWritesOfStepsOnlyInferredWhileIdle(t *testing.T) {
	commits := uint64(1)
	line := openTimeline(t, Plan{}, func() uint64 { return commits })
	claim := []string{"update jobs set locked_by = $1 where id = (select id from jobs limit 1) returning *"}

	commits++

	line.RecordTransaction("worker", claim, false)
	line.RecordTransaction("worker", []string{"update workers set beat_at = now()"}, true)

	if learned := line.LearnBackground(); len(learned) != 2 {
		t.Fatalf("learned %+v", learned)
	}

	commits++

	line.RecordTransaction("worker", claim, false)
	line.RecordTransaction("worker", []string{"update workers set beat_at = now()"}, true)

	if len(line.Moments()) != 0 {
		t.Fatalf("recorded idle-looking steps: %+v", line.Moments())
	}

	line.RecordTransaction("worker", claim, true)

	if moments := line.Moments(); len(moments) != 1 || moments[0].Inferred {
		t.Errorf("recorded %+v, want the claim that certainly wrote", moments)
	}
}

func TestTimelineOnlyCountsReadsThatWrote(t *testing.T) {
	commits := uint64(5)
	line := openTimeline(t, Plan{}, func() uint64 { return commits })

	line.RecordTransaction("app", []string{"select 1"}, false)

	commits++

	line.RecordTransaction("app", []string{"select pay()"}, false)
	line.RecordTransaction("app", []string{"select 2"}, false)

	moments := line.Moments()
	if len(moments) != 1 || moments[0].Steps[0] != "select pay()" {
		t.Errorf("recorded %+v", moments)
	}
}

func TestTimelineIgnoresEverythingBeforeItOpens(t *testing.T) {
	migrate := Moment{Kind: Database, Process: "app", Steps: []string{"migrate"}}
	line := New(func(context.Context) (uint64, error) { return 0, nil }, Plan{
		Target: Target{Signature: migrate.Signature(), Occurrence: 1},
	})

	if line.RecordTransaction("app", []string{"migrate"}, true) || line.RecordCall("app", "POST /started") {
		t.Error("pulled the plug while closed")
	}

	if len(line.Moments()) != 0 {
		t.Error("recorded a moment while closed")
	}
}

func TestWaitQuietOutlastsLateChanges(t *testing.T) {
	line := openTimeline(t, Plan{}, func() uint64 { return 0 })
	ctx, cancel := context.WithTimeout(t.Context(), testPatience)
	t.Cleanup(cancel)

	go func() {
		time.Sleep(50 * time.Millisecond)
		line.RecordCall("app", "POST /emails")
	}()

	if err := line.WaitQuiet(ctx, 150*time.Millisecond); err != nil {
		t.Fatal(err)
	}

	if len(line.Moments()) != 1 {
		t.Error("stopped waiting before the late change")
	}
}

func TestWaitQuietGivesUpOnRestlessApps(t *testing.T) {
	line := openTimeline(t, Plan{}, func() uint64 { return 0 })
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	t.Cleanup(cancel)

	if err := line.WaitQuiet(ctx, testPatience); !errors.Is(err, ErrNeverQuiet) {
		t.Errorf("got %v", err)
	}
}

func openTimeline(t *testing.T, plan Plan, countCommits func() uint64) *Timeline {
	t.Helper()

	line := New(func(context.Context) (uint64, error) { return countCommits(), nil }, plan)
	if err := line.Open(t.Context()); err != nil {
		t.Fatal(err)
	}

	return line
}

func assertClosed(t *testing.T, channel <-chan struct{}, want bool) {
	t.Helper()

	select {
	case <-channel:
		if !want {
			t.Error("the channel is closed")
		}
	default:
		if want {
			t.Error("the channel is open")
		}
	}
}
