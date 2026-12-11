package experiment

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nasserwahbeh/halfdone/internal/config"
	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

const (
	serverVariable = "HALFDONE_TEST_POSTGRES"
	childVariable  = "HALFDONE_TEST_THROUGH_CHILD"
	sourceDatabase = "halfdone_test_source"
)

func TestMain(m *testing.M) {
	scenario := os.Getenv(scenarioVariable)

	switch {
	case scenario == "":
		os.Exit(m.Run())
	case os.Getenv(childVariable) != "":
		serveThroughChild()
	case roles[scenario] != nil:
		roles[scenario]()
	default:
		serveScenario(scenario)
	}
}

func TestConductJudgesEveryCrash(t *testing.T) {
	serverURL := createSourceDatabase(t)

	tests := []struct {
		scenario string
		want     []Outcome
		wantRows []string
	}{
		{
			scenario: "two separate writes",
			want:     []Outcome{Damaged, Damaged},
			wantRows: []string{"changed accounts", "changed accounts", "changed accounts"},
		},
		{scenario: "one transaction behind a request id", want: []Outcome{Recovered}},
		{scenario: "write hidden in a select", want: []Outcome{Damaged}, wantRows: []string{"extra payments"}},
		{scenario: "rolled back attempt", want: []Outcome{Recovered}},
		{
			scenario: "batch and copy",
			want:     []Outcome{Damaged, Damaged},
			wantRows: []string{
				"extra payments", "extra payments",
				"extra payments", "extra payments", "extra payments", "extra payments",
			},
		},
		{scenario: "work after the answer", want: []Outcome{Damaged}, wantRows: []string{"extra payments"}},
		{scenario: "call without an idempotency key", want: []Outcome{Damaged, Damaged}},
		{scenario: "call with an idempotency key", want: []Outcome{Recovered, Recovered}},
		{scenario: "refuses to start after a payment", want: []Outcome{Stuck}},
	}

	for _, test := range tests {
		t.Run(test.scenario, func(t *testing.T) {
			findings, err := Conduct(t.Context(), loadScenario(t, serverURL, test.scenario), silentObserver{})
			if err != nil {
				t.Fatal(err)
			}

			var (
				outcomes []Outcome
				rows     []string
			)

			for _, crash := range findings.Crashes {
				outcomes = append(outcomes, crash.Outcome)

				for _, difference := range crash.Comparison.Rows {
					rows = append(rows, string(difference.Kind)+" "+difference.Table)
				}
			}

			if !slices.Equal(outcomes, test.want) {
				t.Errorf("outcomes are %v, want %v", outcomes, test.want)
			}

			if !slices.Equal(rows, test.wantRows) {
				t.Errorf("rows are %q, want %q", rows, test.wantRows)
			}
		})
	}

	assertSourceUntouched(t, serverURL)
	assertCopiesDropped(t, serverURL)
}

func TestConductRefusesActionsItCannotJudge(t *testing.T) {
	serverURL := createSourceDatabase(t)

	tests := map[string]error{
		"different every time": errUnrepeatable,
		"only reads":           errNothingPermanent,
		"always fails":         nil,
	}

	for scenario, want := range tests {
		t.Run(scenario, func(t *testing.T) {
			_, err := Conduct(t.Context(), loadScenario(t, serverURL, scenario), silentObserver{})
			if err == nil || (want != nil && !errors.Is(err, want)) {
				t.Errorf("got %v, want %v", err, want)
			}
		})
	}

	assertCopiesDropped(t, serverURL)
}

func TestConductIgnoresAReadSeenWritingInOneHealthyRun(t *testing.T) {
	serverURL := createSourceDatabase(t)
	settings := loadScenario(t, serverURL, "reads after a stray commit")
	settings.App.Env[strayServerVariable] = serverURL.JoinPath("postgres").String()
	settings.App.Env[strayMarkerVariable] = filepath.Join(t.TempDir(), "stray")

	if _, err := Conduct(t.Context(), settings, silentObserver{}); !errors.Is(err, errNothingPermanent) {
		t.Errorf("got %v, want %v", err, errNothingPermanent)
	}
}

func TestKeepRepeatedInferencesKeepsWhatTheSecondRunTookToo(t *testing.T) {
	read := timeline.Moment{Kind: timeline.Database, Steps: []string{"select count(*) from accounts"}, Inferred: true}
	charge := timeline.Moment{Kind: timeline.Database, Steps: []string{"select charge(1)"}, Inferred: true}
	insert := timeline.Moment{Kind: timeline.Database, Steps: []string{"insert into payments default values"}}

	lab := &laboratory{suspected: map[string]bool{}}
	kept := lab.keepRepeatedInferences(
		[]timeline.Moment{read, insert, charge, charge},
		[]timeline.Moment{insert, charge},
	)

	got := make([]string, 0, len(kept))
	for _, moment := range kept {
		got = append(got, moment.Steps[0])
	}

	if want := []string{"insert into payments default values", "select charge(1)"}; !slices.Equal(got, want) {
		t.Errorf("kept %q, want %q", got, want)
	}

	if !lab.suspected[read.Signature()] || lab.suspected[charge.Signature()] {
		t.Errorf("suspected %v, want only the read", lab.suspected)
	}
}

func TestConductKillsTheWholeProcessTree(t *testing.T) {
	serverURL := createSourceDatabase(t)
	settings := loadScenario(t, serverURL, "two separate writes")
	settings.App.Env[childVariable] = "yes"

	findings, err := Conduct(t.Context(), settings, silentObserver{})
	if err != nil {
		t.Fatal(err)
	}

	if failures := findings.CountFailures(); failures != 2 {
		t.Errorf("found %d failures, want 2", failures)
	}
}

func TestConductGoesOnWhenTheSystemFailsToStartOnce(t *testing.T) {
	serverURL := createSourceDatabase(t)
	settings := loadScenario(t, serverURL, "two separate writes")
	settings.App.Env[startCountVariable] = filepath.Join(t.TempDir(), "starts")
	settings.App.Env[failingStartVariable] = "3"

	findings, err := Conduct(t.Context(), settings, silentObserver{})
	if err != nil {
		t.Fatal(err)
	}

	outcomes := make([]Outcome, 0, len(findings.Crashes))
	for _, crash := range findings.Crashes {
		outcomes = append(outcomes, crash.Outcome)
	}

	if !slices.Equal(outcomes, []Outcome{Unreached, Damaged}) {
		t.Fatalf("outcomes are %v", outcomes)
	}

	if problem := findings.Crashes[0].Problem; !strings.Contains(problem, "did not start for this run") {
		t.Errorf("the first crash explains %q", problem)
	}
}

func TestConductCleansUpWhenInterrupted(t *testing.T) {
	serverURL := createSourceDatabase(t)
	ctx, cancel := context.WithCancel(t.Context())

	_, err := Conduct(ctx, loadScenario(t, serverURL, "two separate writes"), interruptingObserver{interrupt: cancel})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}

	assertCopiesDropped(t, serverURL)
}

type silentObserver struct{}

func (silentObserver) ObserveHealthyRun(HealthyRun) {}
func (silentObserver) ObserveCrash(Crash)           {}

type interruptingObserver struct {
	silentObserver

	interrupt func()
}

func (o interruptingObserver) ObserveHealthyRun(HealthyRun) {
	o.interrupt()
}

func createSourceDatabase(t *testing.T) *url.URL {
	t.Helper()

	rawURL := os.Getenv(serverVariable)
	if rawURL == "" {
		t.Skipf("set %s to the URL of a PostgreSQL server to run this test", serverVariable)
	}

	serverURL, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}

	query(t, serverURL, "postgres", "drop database if exists "+sourceDatabase+" with (force)")
	query(t, serverURL, "postgres", "create database "+sourceDatabase)
	query(t, serverURL, sourceDatabase, testSchema)

	return serverURL
}

func loadScenario(t *testing.T, serverURL *url.URL, scenario string) *config.Config {
	t.Helper()

	appAddress := findFreeAddress(t)
	content := fmt.Sprintf(`
database: %q
proxy: %s
app:
  command: [%q]
  env:
    %s: %q
    %s: "{{database}}"
    %s: "{{outside}}"
    %s: %s
  ready: http://%s/
action:
  request: {method: %s, url: "http://%s/"}
outside:
  listen: %s
`,
		serverURL.JoinPath(sourceDatabase), findFreeAddress(t), os.Args[0],
		scenarioVariable, scenario, databaseVariable, outsideVariable, addressVariable, appAddress,
		appAddress, http.MethodPost, appAddress, findFreeAddress(t),
	)

	path := filepath.Join(t.TempDir(), "halfdone.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	return loaded
}

func findFreeAddress(t *testing.T) string {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	return listener.Addr().String()
}

func assertSourceUntouched(t *testing.T, serverURL *url.URL) {
	t.Helper()

	left := query(t, serverURL, sourceDatabase,
		"select (select count(*) from payments)::text || ' ' || string_agg(balance::text, ' ' order by name) from accounts")
	if left != "0 100 0" {
		t.Errorf("the source database now holds %q", left)
	}
}

func assertCopiesDropped(t *testing.T, serverURL *url.URL) {
	t.Helper()

	names := query(t, serverURL, "postgres",
		`select coalesce(string_agg(datname, ' '), '') from pg_database where datname ~ '^halfdone_[0-9a-f]{8}_'`)
	if names != "" {
		t.Errorf("left databases behind: %s", names)
	}
}

func query(t *testing.T, serverURL *url.URL, database, statement string) string {
	t.Helper()

	ctx := context.Background()

	connection, err := pgx.Connect(ctx, serverURL.JoinPath(database).String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close(ctx) }()

	rows, err := connection.Query(ctx, statement, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		t.Fatal(err)
	}

	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}

	return strings.Join(values, "\n")
}
