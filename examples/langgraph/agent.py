"""A research agent on LangGraph, with its checkpoints in PostgreSQL.

POST /reports/<id> runs the graph for one topic: search, draft, publish. A request for a report that already has
checkpoints resumes it instead of starting over. The search and draft nodes each call a service once and send no
idempotency key, so a node that runs twice shows up as a call made twice.
"""

import json
import os
import urllib.request
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any, TypedDict

from langchain_core.runnables import RunnableConfig
from langgraph.checkpoint.postgres import PostgresSaver
from langgraph.graph import END, START, StateGraph
from psycopg.rows import dict_row
from psycopg_pool import ConnectionPool

ADDRESS = ("127.0.0.1", 8200)
SERVICE_TIMEOUT_SECONDS = 10

pool = ConnectionPool(
    os.environ["DATABASE_URL"],
    kwargs={"autocommit": True, "prepare_threshold": 0, "row_factory": dict_row},
    check=ConnectionPool.check_connection,
    open=True,
)


class Report(TypedDict, total=False):
    topic: str
    sources: list[str]
    draft: str
    published: bool


def search(report: Report) -> Report:
    found = call_service("/search", {"query": report["topic"]})
    return {"sources": found["results"]}


def draft(report: Report) -> Report:
    written = call_service("/complete", {"topic": report["topic"], "sources": report["sources"]})
    return {"draft": written["text"]}


def publish(report: Report, config: RunnableConfig) -> Report:
    with pool.connection() as connection:
        connection.execute(
            "insert into reports (id, topic, body) values (%s, %s, %s) on conflict do nothing",
            (config["configurable"]["thread_id"], report["topic"], report["draft"]),
        )

    return {"published": True}


def call_service(path: str, body: dict[str, Any]) -> dict[str, Any]:
    request = urllib.request.Request(
        os.environ["SERVICES_URL"] + path,
        json.dumps(body).encode(),
        {"Content-Type": "application/json"},
        method="POST",
    )

    with urllib.request.urlopen(request, timeout=SERVICE_TIMEOUT_SECONDS) as response:
        return json.load(response)


graph = (
    StateGraph(Report)
    .add_node("search", search)
    .add_node("draft", draft)
    .add_node("publish", publish)
    .add_edge(START, "search")
    .add_edge("search", "draft")
    .add_edge("draft", "publish")
    .add_edge("publish", END)
    .compile(checkpointer=PostgresSaver(pool))
)


class AgentHandler(BaseHTTPRequestHandler):
    def do_GET(self) -> None:
        self.answer(HTTPStatus.OK, {"status": "up"})

    def do_POST(self) -> None:
        report_id = self.path.rsplit("/", 1)[-1]
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        config = {"configurable": {"thread_id": report_id}}

        started = graph.checkpointer.get_tuple(config) is not None
        durability = os.environ.get("LANGGRAPH_DURABILITY", "sync")
        graph.invoke(None if started else {"topic": request["topic"]}, config, durability=durability)

        self.answer(HTTPStatus.OK, {"status": "published"})

    def answer(self, status: HTTPStatus, body: dict[str, str]) -> None:
        encoded = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        self.end_headers()
        self.wfile.write(encoded)


if __name__ == "__main__":
    ThreadingHTTPServer(ADDRESS, AgentHandler).serve_forever()
