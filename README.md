# halfdone

Your app charges a customer, then crashes before it writes that down. The request is sent again. Does the customer pay
twice?

halfdone finds out. It kills your app after every permanent step of an action, starts it again, repeats the request, and
compares the database with a run where nothing went wrong. You don't write any failure cases.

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
| `ignore` | What else to leave out of the comparison, as `table.column` or `table.*`. |
| `settle` | How long nothing may change before the action counts as finished. Default `300ms`. |
| `timeout` | The limit for each step of a run. Default `30s`. |

`halfdone run` exits with 0 if the app recovered from every crash, 1 if it did not, and 2 if the experiment, or
part of it, could not be done. That makes it fit to guard a pull request. `-html` and `-json` write reports.

## What it found in Mattermost

Creating a team in Mattermost 12.1.1 takes 14 separate steps. After a crash at 12 of them the team is left without some of
its channels, members or messages. Trying again does not help: the name is taken, so the answer is "A team with this URL
already exists". [Reproduce it](examples/mattermost) with Docker Desktop:

```sh
export MATTERMOST_TOKEN=$(sh examples/mattermost/prepare.sh)
halfdone run -config examples/mattermost/halfdone.yaml
```

## How it works

halfdone sits between the app and PostgreSQL and relays every byte. When a transaction commits, it holds back
PostgreSQL's answer, kills the app, and cuts its connections. The step has happened, and the app never heard about it.
That is the worst moment for a crash, and there is exactly one per permanent step, so every one of them can be tried.

Timestamps and generated ids differ between any two runs. Instead of asking which columns to skip, halfdone runs the
action twice without a crash and learns what changes on its own. [The design notes](docs/design.md) explain this and the
other decisions.

## What it does not do

- It tests one action at a time. Bugs that need two requests at once are out of its reach.
- It sees PostgreSQL and the calls sent to its stand-in service. Files, Redis and queues are not compared.
- A column that changes on its own is not compared. The report lists every column this applies to.
- It reads whole tables into memory, so give it a small test database.
- The app must accept an unencrypted connection, because the proxy runs on the same machine.

## Development

```sh
docker compose -f examples/compose.yaml up --detach --wait
HALFDONE_TEST_POSTGRES=postgres://postgres:postgres@127.0.0.1:54320/ go test ./...
golangci-lint run
```

Without `HALFDONE_TEST_POSTGRES` the tests that need a server are skipped.

## License

[MIT](LICENSE)
