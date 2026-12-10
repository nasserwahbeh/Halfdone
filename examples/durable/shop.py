"""A checkout workflow on the engine in engine.py, run as two processes.

python shop.py front   takes checkouts over HTTP and queues a workflow for each
python shop.py worker  runs the queued workflows: reserve stock, charge, record the order
"""

import json
import os
import sys
import threading
import time
import urllib.request
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

import psycopg
from psycopg import Connection

import engine

FRONT_ADDRESS = ("127.0.0.1", 8100)
WORKER_ADDRESS = ("127.0.0.1", 8101)
PAYMENTS_TIMEOUT_SECONDS = 10
POLL_INTERVAL_SECONDS = 0.02


class FrontHandler(BaseHTTPRequestHandler):
    def do_GET(self) -> None:
        self.answer(HTTPStatus.OK, {"status": "up"})

    def do_POST(self) -> None:
        checkout_id = self.path.rsplit("/", 1)[-1]
        order = json.loads(self.rfile.read(int(self.headers["Content-Length"])))

        with engine.connect(os.environ["DATABASE_URL"]) as connection:
            engine.start(connection, checkout_id, order)

        self.answer(HTTPStatus.ACCEPTED, {"status": "queued"})

    def answer(self, status: HTTPStatus, body: dict[str, str]) -> None:
        encoded = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        self.end_headers()
        self.wfile.write(encoded)


class HealthHandler(BaseHTTPRequestHandler):
    def do_GET(self) -> None:
        self.send_response(HTTPStatus.OK)
        self.send_header("Content-Length", "0")
        self.end_headers()


def check_out(run: engine.Run, order: dict[str, Any]) -> None:
    total_cents = run.transaction("reserve", lambda connection: reserve(connection, order))
    charge = run.effect("charge", lambda key: charge_card(total_cents, key))
    run.transaction("record", lambda connection: record(connection, run.workflow_id, order, charge["id"]))


def reserve(connection: Connection, order: dict[str, Any]) -> int:
    price_cents = connection.execute(
        "update products set stock = stock - %s where name = %s returning price_cents",
        (order["quantity"], order["product"]),
    ).fetchone()[0]

    return price_cents * order["quantity"]


def charge_card(total_cents: int, idempotency_key: str | None) -> dict[str, Any]:
    headers = {"Content-Type": "application/json"}

    if idempotency_key is not None:
        headers["Idempotency-Key"] = idempotency_key

    body = json.dumps({"amount_cents": total_cents}).encode()
    request = urllib.request.Request(f"{os.environ['PAYMENTS_URL']}/charges", body, headers, method="POST")

    with urllib.request.urlopen(request, timeout=PAYMENTS_TIMEOUT_SECONDS) as response:
        return json.load(response)


def record(connection: Connection, order_id: str, order: dict[str, Any], charge_id: str) -> None:
    connection.execute(
        "insert into orders (id, product, quantity, charge_id) values (%s, %s, %s, %s)",
        (order_id, order["product"], order["quantity"], charge_id),
    )


def work(database_url: str) -> None:
    should_recover = True

    while True:
        try:
            with engine.connect(database_url) as connection:
                if should_recover:
                    engine.recover(connection)
                    should_recover = False

                claimed = engine.claim(connection)

            if claimed is None:
                time.sleep(POLL_INTERVAL_SECONDS)
                continue

            workflow_id, order = claimed
            check_out(engine.Run(database_url, workflow_id), order)

            with engine.connect(database_url) as connection:
                engine.finish(connection, workflow_id)
        except (psycopg.OperationalError, OSError) as error:
            print(f"worker: {error}", file=sys.stderr, flush=True)
            should_recover = True
            time.sleep(engine.RECONNECT_DELAY_SECONDS)


def main() -> None:
    role = sys.argv[1] if len(sys.argv) > 1 else ""

    if role == "front":
        ThreadingHTTPServer(FRONT_ADDRESS, FrontHandler).serve_forever()
    elif role == "worker":
        health = ThreadingHTTPServer(WORKER_ADDRESS, HealthHandler)
        threading.Thread(target=health.serve_forever, daemon=True).start()
        work(os.environ["DATABASE_URL"])
    else:
        raise SystemExit("usage: python shop.py front|worker")


if __name__ == "__main__":
    main()
