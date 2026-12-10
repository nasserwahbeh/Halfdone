"""A small durable workflow engine.

Each step's result is saved in PostgreSQL, so a workflow picks up where it left off after a crash. Four mistakes that
real engines have made can be switched on with DURABLE_BUG, to show which fault catches each of them.
"""

import os
import time
from collections.abc import Callable
from typing import Any

import psycopg
from psycopg import Connection
from psycopg.types.json import Jsonb

BUGS = ("none", "unkeyed-effect", "split-step", "no-recovery", "blind-retry")
COMMIT_ATTEMPTS = 5
RECONNECT_DELAY_SECONDS = 0.1
SAVE = "insert into steps (workflow_id, name, output) values (%s, %s, %s)"
SAVE_FORGIVING = SAVE + " on conflict do nothing"

bug = os.environ.get("DURABLE_BUG", "none")

if bug not in BUGS:
    raise SystemExit(f"DURABLE_BUG must be one of {', '.join(BUGS)}, not {bug!r}")


class Run:
    """One workflow being run, step by step."""

    def __init__(self, database_url: str, workflow_id: str) -> None:
        self.database_url = database_url
        self.workflow_id = workflow_id

    def transaction(self, name: str, body: Callable[[Connection], Any]) -> Any:
        """Run a step that only touches the database, exactly once."""
        saved = self.load(name)
        if saved is not None:
            return saved[0]

        for _ in range(COMMIT_ATTEMPTS):
            try:
                return self.commit_step(name, body)
            except psycopg.OperationalError:
                time.sleep(RECONNECT_DELAY_SECONDS)

            # The connection broke during the step, possibly after its COMMIT landed. Running it again blindly applies
            # its writes twice.
            if bug != "blind-retry":
                saved = self.load(name)
                if saved is not None:
                    return saved[0]

        raise RuntimeError(f"step {name} did not commit in {COMMIT_ATTEMPTS} attempts")

    def effect(self, name: str, body: Callable[[str | None], Any]) -> Any:
        """Run a step that calls another service, at least once, handing it a key to recognise repeats by."""
        saved = self.load(name)
        if saved is not None:
            return saved[0]

        key = None if bug == "unkeyed-effect" else f"{self.workflow_id}/{name}"
        output = body(key)

        with connect(self.database_url) as connection, connection.transaction():
            save(connection, self.workflow_id, name, output)

        return output

    def commit_step(self, name: str, body: Callable[[Connection], Any]) -> Any:
        with connect(self.database_url) as connection:
            if bug == "split-step":
                with connection.transaction():
                    output = body(connection)

                with connection.transaction():
                    save(connection, self.workflow_id, name, output)

                return output

            with connection.transaction():
                output = body(connection)
                save(connection, self.workflow_id, name, output)

            return output

    def load(self, name: str) -> tuple[Any] | None:
        """Return the saved output of a finished step, wrapped so that a step that returned None still counts."""
        with connect(self.database_url) as connection:
            return connection.execute(
                "select output from steps where workflow_id = %s and name = %s", (self.workflow_id, name)
            ).fetchone()


def start(connection: Connection, workflow_id: str, workflow_input: dict[str, Any]) -> None:
    """Queue a workflow. Starting the same one again changes nothing."""
    with connection.transaction():
        connection.execute(
            "insert into workflows (id, input) values (%s, %s) on conflict do nothing",
            (workflow_id, Jsonb(workflow_input)),
        )


def recover(connection: Connection) -> None:
    """Hand back the workflows a crashed worker left running. There is only one worker, so they are all its own."""
    if bug == "no-recovery":
        return

    with connection.transaction():
        connection.execute("update workflows set status = 'pending' where status = 'running'")


def claim(connection: Connection) -> tuple[str, dict[str, Any]] | None:
    with connection.transaction():
        return connection.execute(
            """
            update workflows set status = 'running'
            where id = (
                select id from workflows where status = 'pending'
                order by id limit 1
                for update skip locked
            )
            returning id, input
            """
        ).fetchone()


def finish(connection: Connection, workflow_id: str) -> None:
    with connection.transaction():
        connection.execute("update workflows set status = 'done' where id = %s", (workflow_id,))


def connect(database_url: str) -> Connection:
    return psycopg.connect(database_url, autocommit=True)


def save(connection: Connection, workflow_id: str, name: str, output: Any) -> None:
    # A plain insert makes a retried step fail on the primary key instead of quietly applying its writes again.
    statement = SAVE_FORGIVING if bug == "blind-retry" else SAVE
    connection.execute(statement, (workflow_id, name, Jsonb(output)))
