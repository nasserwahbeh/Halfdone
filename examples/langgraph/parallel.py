"""Two nodes side by side inside a subgraph, to show LangGraph issue 9276.

POST /runs/<id> runs a graph whose only node is a subgraph. In it, review calls a service and finishes at once, while
approve waits a moment before calling another. When the process dies after review's result is saved, resuming must not
run review again. LangGraph 1.2.15 runs it again and 1.2.16 does not.
"""

import json
import os
import time
import urllib.request
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any, TypedDict

from langgraph.checkpoint.postgres import PostgresSaver
from langgraph.graph import START, StateGraph
from psycopg.rows import dict_row
from psycopg_pool import ConnectionPool

ADDRESS = ("127.0.0.1", 8201)
APPROVE_DELAY_SECONDS = 1.0
SERVICE_TIMEOUT_SECONDS = 10

pool = ConnectionPool(
    os.environ["DATABASE_URL"],
    kwargs={"autocommit": True, "prepare_threshold": 0, "row_factory": dict_row},
    check=ConnectionPool.check_connection,
    open=True,
)


class Draft(TypedDict, total=False):
    text: str
    review: str
    approved: bool


def review(draft: Draft) -> Draft:
    return {"review": call_service("/review", {"text": draft["text"]})["text"]}


def approve(draft: Draft) -> Draft:
    time.sleep(APPROVE_DELAY_SECONDS)
    call_service("/approve", {"text": draft["text"]})

    return {"approved": True}


def call_service(path: str, body: dict[str, Any]) -> dict[str, Any]:
    request = urllib.request.Request(
        os.environ["SERVICES_URL"] + path,
        json.dumps(body).encode(),
        {"Content-Type": "application/json"},
        method="POST",
    )

    with urllib.request.urlopen(request, timeout=SERVICE_TIMEOUT_SECONDS) as response:
        return json.load(response)


block = (
    StateGraph(Draft)
    .add_node("review", review)
    .add_node("approve", approve)
    .add_edge(START, "review")
    .add_edge(START, "approve")
    .compile()
)

graph = StateGraph(Draft).add_node("block", block).add_edge(START, "block").compile(checkpointer=PostgresSaver(pool))


class RunHandler(BaseHTTPRequestHandler):
    def do_GET(self) -> None:
        self.answer(HTTPStatus.OK, {"status": "up"})

    def do_POST(self) -> None:
        run_id = self.path.rsplit("/", 1)[-1]
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        config = {"configurable": {"thread_id": run_id}}

        started = graph.checkpointer.get_tuple(config) is not None
        final = graph.invoke(None if started else {"text": request["text"]}, config, durability="sync")

        with pool.connection() as connection:
            connection.execute(
                "insert into runs (id, review) values (%s, %s) on conflict do nothing", (run_id, final["review"])
            )

        self.answer(HTTPStatus.OK, {"status": "approved"})

    def answer(self, status: HTTPStatus, body: dict[str, str]) -> None:
        encoded = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        self.end_headers()
        self.wfile.write(encoded)


if __name__ == "__main__":
    ThreadingHTTPServer(ADDRESS, RunHandler).serve_forever()
