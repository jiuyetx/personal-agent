#!/bin/bash
# Local disposable PostgreSQL only. No DNS, TCP listener or existing database.
set -euo pipefail
cd "$(dirname "$0")/.."
stage=$(mktemp -d /tmp/pa-webchat.XXXXXXXX)
cleanup() {
    if test -f "$stage/db/postmaster.pid"; then
        pg_ctl -D "$stage/db" -m fast -w stop >/dev/null || return
    fi
    rm -rf -- "$stage"
}
trap cleanup EXIT
initdb -D "$stage/db" -A trust -U postgres -E UTF8 --locale=C >/dev/null
pg_ctl -D "$stage/db" -l "$stage/server.log" -o "-k $stage -h '' -p 55179" -w start
WEBCHAT_TEST_SOCKET="$stage" go test -race -count=1 -v ./internal/webchat
# Exercise the real CLI against the isolated database provisioned by TestIsolatedPostgres.
go run ./cmd/webchat migrate --db pa_webchat_test --socket "$stage" --port 55179
