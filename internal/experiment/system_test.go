package experiment

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nasserwahbeh/halfdone/internal/config"
	"github.com/nasserwahbeh/halfdone/internal/timeline"
)

const (
	frontRole        = "queue front"
	carefulWorker    = "careful worker"
	hastyWorker      = "hasty worker"
	workerPollPeriod = 20 * time.Millisecond
)

// roles are the processes of a small job queue: a front that takes jobs and a worker that charges for each one,
// beating its heart all the while.
var roles = map[string]func(){
	frontRole:     serveFront,
	carefulWorker: func() { runWorker(true) },
	hastyWorker:   func() { runWorker(false) },
}

func TestConductJudgesSystemsOfProcesses(t *testing.T) {
	serverURL := createSourceDatabase(t)

	for _, worker := range []string{carefulWorker, hastyWorker} {
		t.Run(worker, func(t *testing.T) {
			findings, err := Conduct(t.Context(), loadSystem(t, serverURL, worker), silentObserver{})
			if err != nil {
				t.Fatal(err)
			}

			if len(findings.HealthyRun.Background) == 0 {
				t.Error("did not learn about the heartbeat")
			}

			for _, crash := range findings.Crashes {
				want := Recovered
				if worker == hastyWorker && crash.Moment.Kind == timeline.Outside {
					want = Damaged
				}

				if crash.Outcome != want {
					t.Errorf("%s at step %d (%s by the %s) was %s, want %s: %s",
						crash.Fault, crash.Number, crash.Moment.Steps[0], crash.Process, crash.Outcome, want, crash.Problem)
				}
			}

			if count := len(findings.Crashes); count != 3*len(findings.HealthyRun.Moments) || count == 0 {
				t.Errorf("tried %d crashes for %d steps", count, len(findings.HealthyRun.Moments))
			}
		})
	}

	assertCopiesDropped(t, serverURL)
}

func loadSystem(t *testing.T, serverURL *url.URL, worker string) *config.Config {
	t.Helper()

	frontAddress, workerAddress := findFreeAddress(t), findFreeAddress(t)
	ports := findFreePorts(t, 4)
	content := fmt.Sprintf(`
database: %q
proxy: %s
processes:
  - name: front
    command: [%q]
    env: {%s: %q, %s: "{{database}}", %s: %q}
    ready: http://%s/
  - name: worker
    command: [%q]
    env: {%s: %q, %s: "{{database}}", %s: "{{outside}}", %s: %q}
    ready: http://%s/
action:
  request: {method: POST, url: "http://%s/jobs/job-{{copy}}"}
copies: 2
done: select count(*) = 2 from jobs where status = 'done'
faults: [crash, kill, disconnect]
outside:
  listen: %s
idle: 400ms
timeout: 20s
`,
		serverURL.JoinPath(sourceDatabase), net.JoinHostPort("127.0.0.1", strconv.Itoa(ports)), os.Args[0],
		scenarioVariable, frontRole, databaseVariable, addressVariable, frontAddress, frontAddress,
		os.Args[0], scenarioVariable, worker, databaseVariable, outsideVariable, addressVariable, workerAddress,
		workerAddress, frontAddress, net.JoinHostPort("127.0.0.1", strconv.Itoa(ports+2)),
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

// findFreePorts returns the first of a run of free ports, since each process gets ports of its own.
func findFreePorts(t *testing.T, count int) int {
	t.Helper()

	for range 20 {
		if first, isFree := reservePorts(count); isFree {
			return first
		}
	}

	t.Fatalf("found no %d free ports in a row", count)

	return 0
}

func reservePorts(count int) (first int, isFree bool) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, false
	}

	reserved := []net.Listener{listener}
	defer func() {
		for _, held := range reserved {
			_ = held.Close()
		}
	}()

	tcpAddress, isTCP := listener.Addr().(*net.TCPAddr)
	if !isTCP {
		return 0, false
	}

	for offset := 1; offset < count; offset++ {
		next, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(tcpAddress.Port+offset)))
		if err != nil {
			return 0, false
		}

		reserved = append(reserved, next)
	}

	return tcpAddress.Port, true
}

func serveFront() {
	pool := connectPool()

	log.Fatal(http.ListenAndServe(os.Getenv(addressVariable), http.HandlerFunc(
		func(writer http.ResponseWriter, request *http.Request) {
			if request.Method != http.MethodPost {
				return
			}

			job := filepath.Base(request.URL.Path)

			_, err := pool.Exec(request.Context(), "insert into jobs (id) values ($1) on conflict do nothing", job)
			if err != nil {
				http.Error(writer, err.Error(), http.StatusInternalServerError)
			}
		},
	)))
}

// runWorker charges once for each queued job and marks it done. The careful worker sends the job's id along as an
// idempotency key, so that charging again after a crash changes nothing; the hasty one does not.
func runWorker(sendsKey bool) {
	ctx := context.Background()
	pool := connectPool()

	go func() {
		log.Fatal(http.ListenAndServe(os.Getenv(addressVariable), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
	}()

	for {
		err := executeAll(ctx, pool, `
			insert into heartbeats values ('worker', clock_timestamp())
			on conflict (worker) do update set beat_at = excluded.beat_at`)
		if err == nil {
			err = workOnce(ctx, pool, sendsKey)
		}

		if err != nil {
			log.Print(err)
		}

		time.Sleep(workerPollPeriod)
	}
}

func workOnce(ctx context.Context, pool *pgxpool.Pool, sendsKey bool) error {
	var job string

	err := pgx.BeginFunc(ctx, pool, func(transaction pgx.Tx) error {
		return transaction.QueryRow(ctx,
			"select id from jobs where status = 'queued' order by id limit 1 for update skip locked").Scan(&job)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}

	if err != nil {
		return err
	}

	key := ""
	if sendsKey {
		key = job
	}

	if err := callOutside(ctx, key); err != nil {
		return err
	}

	_, err = pool.Exec(ctx, "update jobs set status = 'done' where id = $1", job)

	return err
}

func connectPool() *pgxpool.Pool {
	pool, err := pgxpool.New(context.Background(), os.Getenv(databaseVariable))
	if err != nil {
		log.Fatal(err)
	}

	return pool
}
