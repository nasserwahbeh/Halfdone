# Design notes

## When to crash

A crash only matters if something permanent has happened since the last one. Inside a transaction, PostgreSQL undoes
everything, so crashing after its first statement and after its third leaves the same database behind. What remains is one
moment per commit, plus one per call that another service has accepted.

At each of those moments the app can be in one of two states: it has heard that the step succeeded, or it has not. The
second is the harder one to recover from. If the app had heard, it would have moved on to the next step, and a crash then
is covered by the next moment. So the plug is always pulled in between: after the step, before the answer.

The proxy does this by withholding `CommandComplete` and everything after it until the exchange ends with
`ReadyForQuery`, which is when PostgreSQL commits. A client that has not sent `Sync` yet may be waiting for an answer, so
nothing is withheld from it. It cannot have committed anything yet either.

## Noticing a commit

The command tag says whether an `INSERT` touched any rows. It says nothing about a `SELECT` that calls a function that
writes. For those, halfdone asks PostgreSQL for `pg_snapshot_xmax` before and after. It moves whenever a transaction that
wrote something finishes. Other activity on the server moves it as well, so use a server that is otherwise idle.

## Comparing two databases

Two correct runs never produce identical databases. Three rules remove the differences that mean nothing:

1. **Ids made up by PostgreSQL are skipped.** A foreign key is compared by the contents of the row it points to, not by its
   value. Rows that were there before the action keep their ids, because those cannot change.
2. **Columns that differ between two healthy runs are skipped.** This covers timestamps and tokens.
3. **The second healthy run starts with its sequences moved forward.** A crash can use up an id without leaving a row, so an
   id copied into a JSON document would look like damage. Moving the sequences makes such columns differ between the two
   healthy runs, and rule 2 takes care of them.

If the two healthy runs still disagree, the action does not do the same thing twice and no crash could be judged. halfdone
stops and names the tables.

When a parent row is wrong, its children would be reported too, since they point to a different row than they should. They
are left out if the only thing wrong with them is their parent.

## Copies

The source database is copied once with `CREATE DATABASE ... TEMPLATE`, and every run gets a fresh copy of that copy. The
proxy changes the database name in the first message of each connection, so the app needs no separate configuration, and
it refuses connections to any other database.

## Killing the app

The app is started in its own process group, or in a job object on Windows, so that a command such as `npm start` dies
together with everything it launched. After the kill, halfdone waits until PostgreSQL has closed every connection, because
only then are unfinished transactions rolled back and their locks released.
