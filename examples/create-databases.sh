#!/bin/sh
set -eu

for name in shop invoices durable; do
    createdb --username=postgres "$name"
    psql --username=postgres --dbname="$name" --set=ON_ERROR_STOP=1 --file="/schemas/$name.sql"
done

# LangGraph creates its own tables: see examples/langgraph/setup.py.
createdb --username=postgres langgraph
