# Halfdone

Your app charges a customer, then crashes before it writes that down. The request is sent again. Does the customer pay
twice?

Halfdone finds out. It kills your app after every permanent step of an action, starts it again, repeats the request, and
compares the database with a run where nothing went wrong. You don't write any failure cases.

It also tests systems made of several processes, such as a durable workflow engine with its workers or an AI agent that
saves its progress. At every step it can crash them all, kill only the process that took the step, or cut that process
off from the database, and then checks what is left once the work is done.

![A report showing that a crash after the stock update leaves a double charge, an extra order and the wrong stock](docs/report.png)

It works with any app that talks to PostgreSQL 13 or newer, in any language, without changes to the app.

## Try it

You need Go 1.26 or newer, Docker, and Python 3.10 or newer.

```sh
git clone https://github.com/nasserwahbeh/halfdone
cd halfdone
go install ./cmd/halfdone
pip install -r examples/shop/requirements.txt
docker compose -f examples/compose.yaml up --detach --wait
halfdone run -config examples/shop/broken.yaml -html report.html
```

```text
 2  POST /charges
    ✗ damaged
      POST /charges happened twice instead of once
      orders has 1 row too many

 3  update products set stock = stock - $1 where name = $2
    ✗ damaged
      POST /charges happened twice instead of once
      orders has 1 row too many
      products.stock is 6 instead of 8
```

[`broken.py`](examples/shop/broken.py) is the code most people write first. [`fixed.py`](examples/shop/fixed.py) survives
every crash. There is a [webhook handler in TypeScript](examples/invoices) with the opposite bug: it loses a payment
instead of repeating one.

## Use it on your app

```sh
go install github.com/nasserwahbeh/halfdone/cmd/halfdone@latest
halfdone init
```

That writes a `halfdone.yaml` to fill in:

```yaml
database: postgres://postgres:${DB_PASSWORD}@127.0.0.1:5432/shop

app:
  command: [python, app.py]
  env:
    DATABASE_URL: "{{database}}"
    PAYMENTS_URL: "{{outside}}"
  ready: http://127.0.0.1:8000/health

action:
  request:
    method: POST
    url: http://127.0.0.1:8000/orders
    body: '{"product": "lamp"}'

outside:
  listen: 127.0.0.1:9000
```

Then `halfdone run`. Your database is copied first and never written to. The app only ever sees a copy.

| Setting | Meaning |
| --- | --- |
| `database` | The database to copy. Nothing else may be connected to it when a run starts. |
| `proxy` | Where the app connects instead of PostgreSQL. Default `127.0.0.1:6543`. |
| `app.command`, `app.directory`, `app.env` | How to start the app. `{{database}}` and `{{outside}}` become the addresses to use. |
| `app.ready` | An `http://` or `tcp://` address that answers once the app is up. |
| `app.kill` | A command that kills the app when it runs somewhere else, such as `[docker, kill, shop]`. |
| `action.request` or `action.command` | The one thing to test. |
| `outside.listen`, `outside.replies` | A stand-in for the services your app calls, so that repeated calls can be counted. |
| `ignore` | What else to leave out of the comparison, as `table.column`, `table.*` or a pattern such as `dbos.*.*`. |
| `settle` | How long nothing may change before the action counts as finished. Default `300ms`. |
| `timeout` | The limit for each step of a run. Default `30s`. |

`halfdone run` exits with 0 if the app recovered from every crash, 1 if it did not, and 2 if the experiment, or
part of it, could not be done. That makes it fit to guard a pull request. `-html` and `-json` write reports.

## Systems of processes

A workflow engine is rarely one process. List them under `processes` instead of `app`, in the order they start:

```yaml
processes:
  - name: front
    command: [python, shop.py, front]
    env:
      DATABASE_URL: "{{database}}"
    ready: http://127.0.0.1:8100/health
  - name: worker
    command: [python, shop.py, worker]
    env:
      DATABASE_URL: "{{database}}"
      PAYMENTS_URL: "{{outside}}"
    ready: http://127.0.0.1:8101/health

done: select exists (select from workflows where id = '7f3c9a52' and status = 'done')
faults: [crash, kill, disconnect]
```

Each process gets its own proxy and stand-in ports, counted up from the first, so every step is known to come from one
of them. A container can reach its port as `host.docker.internal:{{database_port}}`. At each step, every fault in
`faults` gets a run of its own:

- `crash` stops every process at once and starts them all again.
- `kill` stops only the process that took the step. The others keep running.
- `disconnect` cuts that process's connections right after its COMMIT lands, and lets it live on. It hears only that
  the connection broke. `outage` keeps it cut off for a while.

| Setting | Meaning |
| --- | --- |
| `processes` | The processes of the system, each with a `name` and the same settings as `app`. |
| `done` | A query that returns true once the action has finished, for work that ends after the answer. |
| `faults` | Any of `crash`, `kill` and `disconnect`. Default `[crash]`. |
| `resume` | What is delivered after a fault: `same` (the default), `nothing`, or a `request` or `command` of its own. |
| `copies` | How many copies of the action are delivered at once. `{{copy}}` in the action becomes 1, 2, … |
| `idle` | How long to watch the started system before the action, to learn what it writes on its own. Default `settle`. |
| `background` | Tables the system writes to on its own, such as heartbeats, as `table` or `schema.*`. Writes to them are not steps. |
| `outage` | How long a disconnected process stays cut off. Default `0s`. |

### Which fault catches what

[`examples/durable`](examples/durable) is a small workflow engine in Python with four mistakes that real engines have
made, each behind a switch. Halfdone passes it with none switched on (21 of 21 crashes recovered) and catches every one:

| Planted bug | crash | kill | disconnect | What Halfdone reported |
| --- | --- | --- | --- | --- |
| `unkeyed-effect`: the charge carries no idempotency key | 1 of 7 steps | 1 of 7 | 1 of 7 | `POST /charges happened twice instead of once` |
| `split-step`: a step commits its writes apart from its checkpoint | 2 of 9 | 2 of 9 | 2 of 9 | `products.stock is 6 instead of 8`, and a stuck order |
| `no-recovery`: work a dead worker left running is never picked up | 5 of 7 | 5 of 7 | 3 of 7 | stuck: the workflow never finished |
| `blind-retry`: a step whose COMMIT reply is lost is run again | none | none | 2 of 7 | `products.stock is 6 instead of 8`, and a stuck order |

Each cell counts the steps at which that fault exposed the bug. The last row is why `disconnect` exists: the COMMIT
landed and the worker lived, so only the lost reply sent it back to do the work again. After a crash or a kill, the
restarted worker reads the saved step instead.

Run all five with `sh examples/durable/check.sh`, which CI does on every pull request.

## What it found in LangGraph

LangGraph saves an agent's progress in PostgreSQL, so that a run can resume after a crash. Its docs promise that when a
run resumes, the nodes that had already finished are not run again.
[`examples/langgraph/parallel.py`](examples/langgraph/parallel.py) runs two nodes side by side inside a subgraph, each
calling a service once, and Halfdone crashes it after each of its 14 steps:

| Crash right after | LangGraph 1.2.15 | LangGraph 1.2.16 |
| --- | --- | --- |
| `review` calls its service | review called twice | review called twice |
| `review`'s result is saved | **review called twice** | recovered |
| `approve` calls its service | approve and **review** called twice | approve called twice |
| `approve`'s result is saved | **approve and review called twice** | recovered |
| any of the other 10 steps | recovered | recovered |

The bold cells are [issue 9276](https://github.com/langchain-ai/langgraph/issues/9276): resuming a subgraph ran nodes
again that had already finished. 1.2.16 fixed it, and Halfdone found the difference without a line of test code. The
crashes in between a call and its saved result repeat the call in both versions, as the docs say they will, which is why
a node that calls out should send an idempotency key.

```sh
pip install langgraph==1.2.15 langgraph-checkpoint-postgres==3.2.1 "psycopg[binary,pool]==3.3.9"
DATABASE_URL=postgres://postgres:postgres@127.0.0.1:54320/langgraph python examples/langgraph/setup.py
halfdone run -config examples/langgraph/parallel.yaml
```

The research agent in [`agent.py`](examples/langgraph/agent.py) ran on 1.3.1, the latest release, with
`durability="sync"`. It recovered from 20 of 24 crashes and disconnects. The 4 others fell between a node's call and its
saved result.

On 1.3.1 it also reproduced two open issues with no test code. A crash right after a second `interrupt()` is answered
turns a reviewer's "no" into "yes", in 3 of 3 runs
([issue 10077](https://github.com/langchain-ai/langgraph/issues/10077)), and a finished `@task` runs again after a crash
([issue 9964](https://github.com/langchain-ai/langgraph/issues/9964)).

## What it found in Mattermost

Creating a team in Mattermost 12.1.1 takes 14 separate steps. After a crash at 12 of them the team is left without some of
its channels, members or messages. Trying again does not help: the name is taken, so the answer is "A team with this URL
already exists". [Reproduce it](examples/mattermost) with Docker Desktop:

```sh
export MATTERMOST_TOKEN=$(sh examples/mattermost/prepare.sh)
halfdone run -config examples/mattermost/halfdone.yaml
```

## What it found in Grafana

Creating a dashboard in Grafana 13.4.0 commits the dashboard first and its default permissions second. A crash in
between leaves a dashboard in the root folder that only server admins can open, and the retry is refused because it
already exists. Reported as [issue 140113](https://github.com/grafana/grafana/issues/140113).

## What it found in n8n, DBOS and Vercel Workflow

n8n, DBOS and Vercel Workflow save a workflow's progress in PostgreSQL so that it can resume after a crash. The
`disconnect` fault cuts a process off from the database right after a commit lands, so the step has happened and the
engine never hears about it. In all three, the step that starts waiting or queued work is not ready for that:

- In n8n 3.5.5, a Wait whose switch from `waiting` to `running` lost its reply stays `running` until n8n restarts, so
  the nodes after the Wait never run. Reported as [issue 47151](https://github.com/n8n-io/n8n/issues/47151).
- In DBOS 3.7.0, a workflow whose queue claim lost its reply stays `PENDING` until the process restarts. With a global
  concurrency limit of 1, it holds up the whole queue. Reported as
  [issue 1007](https://github.com/dbos-inc/dbos-transact-py/issues/1007).
- In Vercel Workflow, on world-postgres 5.6.1 and 5.6.2, a job whose claim lost its reply stays locked, and its run waits
  up to 4 hours with the default settings. Reported as [issue 6037](https://github.com/vercel/workflow/issues/6037).
  Vercel confirmed it and merged a fix the next day
  ([pull request 6038](https://github.com/vercel/workflow/pull/6038)), which passes the same reproduction.

Each report includes a reproduction that does not need Halfdone. It also reproduced Hatchet's open
[issue 5527](https://github.com/hatchet-dev/hatchet/issues/5527) on v0.124.3: after the engine is killed mid-handler, a
finished task can run a second time.

## How it works

Halfdone sits between the app and PostgreSQL and relays every byte. When a transaction commits, it holds back
PostgreSQL's answer, kills the app, and cuts its connections. The step has happened, and the app never heard about it.
That is the worst moment for a crash, and there is exactly one per permanent step, so every one of them can be tried.

Timestamps and generated ids differ between any two runs. Instead of asking which columns to skip, Halfdone runs the
action twice without a crash and learns what changes on its own. With several processes, steps come in a different order
each time, so a step is found again by what it did rather than by its position. [The design notes](docs/design.md)
explain this and the other decisions.

## What it does not do

- It strikes once per run. Two crashes in a row, or a race that needs a particular order, are left to chance.
- It strikes right after a commit, by which time a write the app already sent on another connection lands anyway. A
  race between two connections of one process shows up at the steps that call other services, not at the commits.
- It wants a PostgreSQL server to itself. Outside an explicit transaction, whether a statement wrote is read from a
  counter that covers the whole server, so two experiments at once can mistake each other's writes for their own. A
  read that runs while something else commits looks like a write. Such a step counts only when the second healthy run
  takes it too, so a one-off coincidence is dropped; a read that coincides with another commit in both runs is still
  tried, and later runs may report it as never reached.
- It sees PostgreSQL and the calls sent to its stand-in service. Files, Redis and queues are not compared.
- A column that changes on its own is not compared. The report lists every column this applies to.
- It reads whole tables into memory, so give it a small test database.
- The app must accept an unencrypted connection, because the proxy runs on the same machine.

## Development

```sh
docker compose -f examples/compose.yaml up --detach --wait
HALFDONE_TEST_POSTGRES=postgres://postgres:postgres@127.0.0.1:54320/ go test ./...
golangci-lint run
ruff check && ruff format --check
sh examples/durable/check.sh
```

Without `HALFDONE_TEST_POSTGRES` the tests that need a server are skipped.

## License

[MIT](LICENSE)
