import importlib
import json
import os
import sys
import urllib.request
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import psycopg

from checkout import Checkout

ADDRESS = ("127.0.0.1", 8000)
PAYMENTS_TIMEOUT_SECONDS = 10

place_order = importlib.import_module(sys.argv[1]).place_order


class PaymentsClient:
    def __init__(self, url: str) -> None:
        self.url = url

    def charge(self, amount_cents: int, idempotency_key: str | None = None) -> None:
        headers = {"Content-Type": "application/json"}

        if idempotency_key is not None:
            headers["Idempotency-Key"] = idempotency_key

        body = json.dumps({"amount_cents": amount_cents}).encode()
        request = urllib.request.Request(f"{self.url}/charges", body, headers, method="POST")
        urllib.request.urlopen(request, timeout=PAYMENTS_TIMEOUT_SECONDS).close()


class ShopHandler(BaseHTTPRequestHandler):
    def do_GET(self) -> None:
        self.answer(HTTPStatus.OK, {"status": "up"})

    def do_POST(self) -> None:
        body = self.rfile.read(int(self.headers["Content-Length"]))
        checkout = Checkout(**json.loads(body))

        with psycopg.connect(os.environ["DATABASE_URL"], autocommit=True) as connection:
            place_order(connection, PaymentsClient(os.environ["PAYMENTS_URL"]), checkout)

        self.answer(HTTPStatus.CREATED, {"status": "paid"})

    def answer(self, status: HTTPStatus, body: dict[str, str]) -> None:
        encoded = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        self.end_headers()
        self.wfile.write(encoded)


if __name__ == "__main__":
    ThreadingHTTPServer(ADDRESS, ShopHandler).serve_forever()
