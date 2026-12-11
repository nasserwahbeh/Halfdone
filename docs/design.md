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
writes. For those, Halfdone asks PostgreSQL for `pg_snapshot_xmax` before and after. It moves whenever a transaction that
wrote something finishes. Other activity on the server moves it as well, so use a server that is otherwise idle.

## Comparing two databases

Two correct runs never produce identical databases. Three rules remove the differences that mean nothing:

1. **Ids made up by PostgreSQL are skipped.** A foreign key is compared by the contents of the row it points to, not by its
   value. Rows that were there before the action keep their ids, because those cannot change.
2. **Columns that differ between two healthy runs are skipped.** This covers timestamps and tokens.
3. **The second healthy run starts with its sequences moved forward.** A crash can use up an id without leaving a row, so an
   id copied into a JSON document would look like damage. Moving the sequences makes such columns differ between the two
   healthy runs, and rule 2 takes care of them.

If the two healthy runs still disagree, the action does not do the same thing twice and no crash could be judged. Halfdone
stops and names the tables.

When a parent row is wrong, its children would be reported too, since they point to a different row than they should. They
are left out if the only thing wrong with them is their parent.

## Copies

The source database is copied once with `CREATE DATABASE ... TEMPLATE`, and every run gets a fresh copy of that copy. The
proxy changes the database name in the first message of each connection, so the app needs no separate configuration, and
it refuses connections to any other database.

## Killing the app

The app is started in its own process group, or in a job object on Windows, so that a command such as `npm start` dies
together with everything it launched. After the kill, Halfdone waits until PostgreSQL has closed every connection, because
only then are unfinished transactions rolled back and their locks released.

## Systems of processes

A workflow engine is rarely one process. An API takes the request, workers run the steps, and an engine may hand out the
work, all of them sharing one database and finishing after the answer has been sent. Each process gets its own proxy and
stand-in ports, counted up from the first, so every commit and call is known to come from one of them.

Three faults are tried at each step, each in a run of its own:

- **crash** stops every process at once, like a power cut, and starts them all again in order.
- **kill** stops only the process that took the step. The others keep running, so an engine has to notice that a worker
  is gone and hand its work to the one that comes back.
- **disconnect** cuts every connection of the process that took the step and lets it live on, after `outage` if one is
  set. The COMMIT has landed, but the process hears only that its connection broke, so whatever it does next is a guess.
  Retrying blindly applies the step twice; this is the fault that catches that.

A process that exits on its own after a fault is started again, as a supervisor would.

## Finding a step again

With several processes or copies of the action, steps do not happen in the same order twice. A step is named by its
signature: what it did, with every literal replaced, and which process did it. A crash is aimed at the nth time a step
with that signature happens, which finds the same step in a run where others took theirs in between. When a run never
gets there, it is tried twice more before it counts as unreached.

## Steps the system takes on its own

Engines write while nothing is happening: heartbeats, leases, polls. Before the action, Halfdone watches the started
system for `idle` and leaves out every step it sees, both as a crash point and as a reason to keep waiting for quiet.
`background` names tables whose writes never count, for anything that only happens now and then.

A step seen while idle only because the commit counter moved is not trusted as much. A poll that matched no rows, on a
server where another process happened to commit, looks just like a write. Such a step is left out later only when it
again looks like a write for that reason alone; the same poll claiming a job, which its command tag or PostgreSQL says
wrote, is still a step.

The same doubt applies during the action. A step of the first healthy run that only the counter showed is kept only as
many times as the second healthy run took it: a read that ran while autovacuum or another client committed looks like a
write once, but seldom twice in the same place, while a SELECT that calls a function that writes does it every time. A
step dropped this way is suspected from then on, so the crash runs skip it too and their counts of each step stay in
line with the targets.

Work that ends after the answer is waited for with `done`, a query that returns true once the action has finished. A
system that never gets there after a fault is stuck, even if every process came back up.

## Asking before a COMMIT

The commit counter says that some transaction wrote something, not which one, and an engine is never quiet enough for
that to be enough. When a client sends COMMIT with nothing else under way, the proxy holds it back and asks PostgreSQL
whether that connection's transaction has been given an id, which only happens once it writes. Only then does the COMMIT
go through. Statements outside an explicit transaction still rely on the counter.
