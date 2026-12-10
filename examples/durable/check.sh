#!/bin/sh
# Runs the engine without bugs, then once with each planted bug. Fails unless Halfdone passes the first run and catches
# every bug.
set -u

cd "$(dirname "$0")"

DURABLE_BUG=none halfdone run -config halfdone.yaml || exit 1

for bug in unkeyed-effect split-step no-recovery blind-retry; do
    DURABLE_BUG=$bug halfdone run -config halfdone.yaml >/dev/null
    status=$?

    if [ "$status" -ne 1 ]; then
        echo "Halfdone missed $bug (exit $status)"
        exit 1
    fi

    echo "Halfdone caught $bug"
done
