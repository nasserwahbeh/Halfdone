"""Creates LangGraph's checkpoint tables and the examples' own tables in the database that Halfdone copies."""

import os

from langgraph.checkpoint.postgres import PostgresSaver

with PostgresSaver.from_conn_string(os.environ["DATABASE_URL"]) as checkpointer:
    checkpointer.setup()
    checkpointer.conn.execute(
        "create table if not exists reports (id text primary key, topic text not null, body text not null)"
    )
