#!/bin/bash
# Isolated PostgreSQL plus the actual receiver control path with a fake service manager.
set -euo pipefail
cd "$(dirname "$0")/.."
repo=$(pwd)
stage=$(mktemp -d /tmp/pa-release-check.XXXXXX)
cleanup(){ if test -f "$stage/db/postmaster.pid"; then pg_ctl -D "$stage/db" -m fast -w stop >/dev/null; fi; rm -rf -- "$stage"; }
trap cleanup EXIT
initdb -D "$stage/db" -A trust -U postgres -E UTF8 --locale=C >/dev/null
pg_ctl -D "$stage/db" -l "$stage/server.log" -o "-k $stage -h '' -p 55182" -w start >/dev/null
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55182 -U postgres postgres -c 'CREATE ROLE pa_webchat LOGIN' -c 'CREATE DATABASE pa_webchat_test' >/dev/null
mkdir "$stage/old" "$stage/bad" "$stage/runtime"
git archive f717d73 | tar -xf - -C "$stage/old"
git archive HEAD | tar -xf - -C "$stage/bad"
cp cmd/webchat/main.go "$stage/bad/cmd/webchat/main.go"
cp internal/webchat/migrate.go "$stage/bad/internal/webchat/migrate.go"
printf '\nSELECT 1 / 0;\n' >> "$stage/bad/internal/webchat/migrations/020_interest_queue.sql"
(cd "$stage/old" && go build -o "$stage/runtime/webchat" ./cmd/webchat)
cp "$stage/runtime/webchat" "$stage/old-webchat"
(cd "$stage/bad" && go build -o "$stage/bad-webchat" ./cmd/webchat)
go build -o "$stage/current-webchat" ./cmd/webchat
"$stage/runtime/webchat" migrate --db pa_webchat_test --socket "$stage" --port 55182 >/dev/null
WEBCHAT_RELEASE_TEST_SOCKET="$stage" go test ./cmd/webchat -run '^TestMigrateRefusesLiveRuntimeConnection$' -count=1
PA_RELEASE_CHECK_STAGE="$stage" PA_RELEASE_CHECK_REPO="$repo" python3 deploy/release_fixture_pg.py fresh
WEBCHAT_RELEASE_TEST_DSN="host=$stage port=55182 user=pa_webchat dbname=pa_webchat_test sslmode=disable" WEBCHAT_RELEASE_SEED=1 go test ./internal/webchat -run '^TestReleaseHistoryFixture$' -count=1
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55182 -U postgres pa_webchat_test <<'SQL'
INSERT INTO webchat.scheduled(owner_id,id,kind,spec,conversation_id,next_run_at,status,payload,brief_progress) VALUES(98202,repeat('a',32),'gmail_brief','0 9,18 * * *',repeat('b',32),now()-interval '1 hour','active',decode('010203','hex'),decode('040506','hex'));
SQL
PA_RELEASE_CHECK_STAGE="$stage" PA_RELEASE_CHECK_REPO="$repo" python3 deploy/release_fixture_pg.py populated
WEBCHAT_RELEASE_TEST_DSN="host=$stage port=55182 user=pa_webchat dbname=pa_webchat_test sslmode=disable" go test ./internal/webchat -run '^TestReleaseHistoryFixture$' -count=1
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55182 -U postgres postgres -c 'CREATE DATABASE pa_webchat_first' >/dev/null
PA_RELEASE_CHECK_STAGE="$stage" PA_RELEASE_CHECK_REPO="$repo" PA_RELEASE_CHECK_DB=pa_webchat_first python3 deploy/release_fixture_pg.py first
echo 'isolated release control-path test passed'
