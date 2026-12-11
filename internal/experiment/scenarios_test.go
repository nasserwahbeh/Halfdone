package experiment

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	startCountVariable   = "HALFDONE_TEST_START_COUNT"
	failingStartVariable = "HALFDONE_TEST_FAILING_START"
	strayServerVariable  = "HALFDONE_TEST_STRAY_SERVER"
	strayMarkerVariable  = "HALFDONE_TEST_STRAY_MARKER"
	scenarioVariable     = "HALFDONE_TEST_SCENARIO"
	databaseVariable     = "DATABASE_URL"
	outsideVariable      = "OUTSIDE_URL"
	addressVariable      = "APP_ADDRESS"

	testSchema = `
		create table accounts (name text primary key, balance integer not null);
		insert into accounts values ('ada', 100), ('grace', 0);

		create table payments (
			id bigint generated always as identity primary key,
			request_id text unique,
			amount integer not null,
			paid_at timestamptz not null default clock_timestamp()
		);

		create table payment_lines (
			payment_id bigint not null references payments (id),
			description text not null
		);

		create table outbox (id bigserial primary key, body jsonb not null);

		create function pay(amount integer) returns void language sql as
			$$ insert into payments (amount) values (amount) $$;

		create table jobs (id text primary key, status text not null default 'queued');
		create table heartbeats (worker text primary key, beat_at timestamptz not null);`
)

// scenarios are small apps, each with its own way of getting an action right or wrong.
var scenarios = map[string]func(ctx context.Context, pool *pgxpool.Pool) error{
	"two separate writes": func(ctx context.Context, pool *pgxpool.Pool) error {
		return executeAll(ctx, pool,
			"update accounts set balance = balance - 10 where name = 'ada'",
			"update accounts set balance = balance + 10 where name = 'grace'",
		)
	},
	"one transaction behind a request id": func(ctx context.Context, pool *pgxpool.Pool) error {
		return pgx.BeginFunc(ctx, pool, func(transaction pgx.Tx) error {
			var paymentID int64

			err := transaction.QueryRow(ctx, `
				insert into payments (request_id, amount) values ('request-1', 10)
				on conflict do nothing returning id`).Scan(&paymentID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}

			if err != nil {
				return err
			}

			return executeAll(ctx, transaction,
				fmt.Sprintf("insert into payment_lines values (%d, 'fee'), (%d, 'total')", paymentID, paymentID),
				fmt.Sprintf(`insert into outbox (body) values ('{"payment": %d}')`, paymentID),
			)
		})
	},
	"write hidden in a select": func(ctx context.Context, pool *pgxpool.Pool) error {
		return executeAll(ctx, pool, "select count(*) from accounts", "select pay(10)", "select count(*) from payments")
	},
	"rolled back attempt": func(ctx context.Context, pool *pgxpool.Pool) error {
		abandoned := pgx.BeginFunc(ctx, pool, func(transaction pgx.Tx) error {
			return errors.Join(executeAll(ctx, transaction, "insert into payments (amount) values (99)"), errAbandoned)
		})
		if !errors.Is(abandoned, errAbandoned) {
			return abandoned
		}

		return executeAll(ctx, pool, "insert into payments (request_id, amount) values ('request-1', 10) on conflict do nothing")
	},
	"batch and copy": func(ctx context.Context, pool *pgxpool.Pool) error {
		batch := &pgx.Batch{}
		batch.Queue("insert into payments (amount) values ($1)", 1)
		batch.Queue("insert into payments (amount) values ($1)", 2)

		if err := pool.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}

		_, err := pool.CopyFrom(ctx, pgx.Identifier{"payments"}, []string{"amount"}, pgx.CopyFromRows([][]any{{3}, {4}}))

		return err
	},
	"work after the answer": func(ctx context.Context, pool *pgxpool.Pool) error {
		go func() {
			time.Sleep(100 * time.Millisecond)
			_ = executeAll(context.WithoutCancel(ctx), pool, "insert into payments (amount) values (10)")
		}()

		return nil
	},
	"call without an idempotency key": func(ctx context.Context, pool *pgxpool.Pool) error {
		if err := callOutside(ctx, ""); err != nil {
			return err
		}

		return executeAll(ctx, pool, "insert into payments (request_id, amount) values ('request-1', 10) on conflict do nothing")
	},
	"call with an idempotency key": func(ctx context.Context, pool *pgxpool.Pool) error {
		if err := callOutside(ctx, "request-1"); err != nil {
			return err
		}

		return executeAll(ctx, pool, "insert into payments (request_id, amount) values ('request-1', 10) on conflict do nothing")
	},
	"refuses to start after a payment": func(ctx context.Context, pool *pgxpool.Pool) error {
		return executeAll(ctx, pool, "insert into payments (amount) values (10)")
	},
	"different every time": func(ctx context.Context, pool *pgxpool.Pool) error {
		return executeAll(ctx, pool, `
			insert into payments (amount)
			select 10 from generate_series(1, (extract(epoch from clock_timestamp()) * 1000)::bigint % 1000 + 1)`)
	},
	"only reads": func(ctx context.Context, pool *pgxpool.Pool) error {
		return executeAll(ctx, pool, "select count(*) from accounts")
	},
	"reads after a stray commit": func(ctx context.Context, pool *pgxpool.Pool) error {
		if err := commitOnceElsewhere(ctx); err != nil {
			return err
		}

		return executeAll(ctx, pool, "select count(*) from accounts")
	},
	"always fails": func(context.Context, *pgxpool.Pool) error {
		return errAbandoned
	},
}

var errAbandoned = errors.New("abandoned on purpose")

type executor interface {
	Query(ctx context.Context, statement string, arguments ...any) (pgx.Rows, error)
}

// serveScenario runs the test binary itself as the app under test.
func serveScenario(name string) {
	ctx := context.Background()

	refuseCountedStart()

	pool, err := pgxpool.New(ctx, os.Getenv(databaseVariable))
	if err != nil {
		log.Fatal(err)
	}

	if name == "refuses to start after a payment" {
		var count int
		if err := pool.QueryRow(ctx, "select count(*) from payments").Scan(&count); err != nil || count > 0 {
			log.Fatal("cannot start with unfinished payments ", err)
		}
	}

	perform := scenarios[name]

	log.Fatal(http.ListenAndServe(os.Getenv(addressVariable), http.HandlerFunc(
		func(writer http.ResponseWriter, request *http.Request) {
			if request.Method != http.MethodPost {
				return
			}

			if err := perform(request.Context(), pool); err != nil {
				http.Error(writer, err.Error(), http.StatusInternalServerError)
			}
		},
	)))
}

// commitOnceElsewhere commits on a connection of its own, past the proxy, the first time any run calls it, the way an
// unrelated client or autovacuum can commit on the same server while the action reads.
func commitOnceElsewhere(ctx context.Context) error {
	marker := os.Getenv(strayMarkerVariable)
	if _, err := os.Stat(marker); err == nil {
		return nil
	}

	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		return err
	}

	connection, err := pgx.Connect(ctx, os.Getenv(strayServerVariable))
	if err != nil {
		return err
	}
	defer connection.Close(ctx)

	_, err = connection.Exec(ctx, "select pg_current_xact_id()")

	return err
}

// refuseCountedStart counts the app's starts in a file and exits on the one HALFDONE_TEST_FAILING_START names, like an
// app whose container could not reach the database once.
func refuseCountedStart() {
	path := os.Getenv(startCountVariable)
	if path == "" {
		return
	}

	content, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Fatal(err)
	}

	count, _ := strconv.Atoi(string(content))
	count++

	if err := os.WriteFile(path, []byte(strconv.Itoa(count)), 0o600); err != nil {
		log.Fatal(err)
	}

	if strconv.Itoa(count) == os.Getenv(failingStartVariable) {
		log.Fatalf("refusing start %d", count)
	}
}

// serveThroughChild starts the app as a grandchild of Halfdone, the way package runners do.
func serveThroughChild() {
	child := exec.Command(os.Args[0])
	child.Env = append(os.Environ(), childVariable+"=")
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr

	log.Fatal(child.Run())
}

func executeAll(ctx context.Context, target executor, statements ...string) error {
	for _, statement := range statements {
		rows, err := target.Query(ctx, statement)
		if err != nil {
			return err
		}

		rows.Close()

		if err := rows.Err(); err != nil {
			return err
		}
	}

	return nil
}

func callOutside(ctx context.Context, key string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, os.Getenv(outsideVariable)+"/charges", http.NoBody)
	if err != nil {
		return err
	}

	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}

	return response.Body.Close()
}
