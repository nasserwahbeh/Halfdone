#!/bin/sh
# Sets up a Mattermost database with one user and prints that user's token.
set -eu

image=mattermost/mattermost-team-edition:12.1.1
container=halfdone-mattermost-setup
api=http://127.0.0.1:8065/api/v4
password=Correct-horse-9

cd "$(dirname "$0")/.."
docker compose up --detach --wait >&2
docker compose exec -T postgres psql --username=postgres --quiet \
    --command='drop database if exists mattermost' --command='create database mattermost' >&2

docker run --detach --rm --name "$container" --publish 127.0.0.1:8065:8065 \
    --env MM_SQLSETTINGS_DRIVERNAME=postgres \
    --env 'MM_SQLSETTINGS_DATASOURCE=postgres://postgres:postgres@host.docker.internal:54320/mattermost?sslmode=disable' \
    "$image" >&2
trap 'docker stop "$container" >/dev/null' EXIT

until curl --silent --fail --output /dev/null "$api/system/ping"; do
    sleep 1
done

curl --silent --show-error --fail --output /dev/null "$api/users" \
    --data "{\"email\": \"ada@example.com\", \"username\": \"ada\", \"password\": \"$password\"}"

curl --silent --show-error --fail --output /dev/null --dump-header - "$api/users/login" \
    --data "{\"login_id\": \"ada\", \"password\": \"$password\"}" |
    tr -d '\r' | awk 'tolower($1) == "token:" { print $2 }'
