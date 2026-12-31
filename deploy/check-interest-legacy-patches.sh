#!/bin/bash
# Disposable local drill only; never connect to or alter an existing database.
set -euo pipefail
cd "$(dirname "$0")/.."
repo=$(pwd)
stage=$(mktemp -d /tmp/pa-legacy-check.XXXXXX)
cleanup(){ if test -f "$stage/db/postmaster.pid"; then pg_ctl -D "$stage/db" -m fast -w stop >/dev/null; fi; rm -rf -- "$stage"; }
trap cleanup EXIT
initdb -D "$stage/db" -A trust -U postgres -E UTF8 --locale=C >/dev/null
pg_ctl -D "$stage/db" -l "$stage/server.log" -o "-k $stage -h '' -p 55181" -w start >/dev/null
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55181 -U postgres postgres -c 'CREATE ROLE pa_webchat LOGIN' -c 'CREATE DATABASE pa_webchat_test' >/dev/null
go run ./cmd/webchat migrate --db pa_webchat_test --socket "$stage" --port 55181 >/dev/null
# This ephemeral fixture is restricted to the disposable socket above.  The
# shipped archive guard remains unchanged and must not be bypassed in use.
python3 - "$stage/archive-fixture.sql" <<'PY'
import pathlib,sys
sql=pathlib.Path('deploy/interest-rollback-archive.sql').read_text()
start=sql.index('DO $$ BEGIN\n IF EXISTS (SELECT 1 FROM webchat.turns)')
end=sql.index('END $$;',start)+len('END $$;')
pathlib.Path(sys.argv[1]).write_text(sql[:start]+sql[end:])
PY
for version in f717d73 772b77e; do
 psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55181 -U postgres postgres -c "CREATE DATABASE pa_webchat_$version TEMPLATE pa_webchat_test" >/dev/null
 mkdir "$stage/$version"
 git archive "$version" | tar -xf - -C "$stage/$version"
 (cd "$stage/$version" && git apply --unidiff-zero "$repo/deploy/interest-legacy-patches/$version.patch")
 cp deploy/interest-legacy-patches/history_test.go.txt "$stage/$version/internal/webchat/zz_safe_legacy_test.go"
 (cd "$stage/$version" && LEGACY_TEST_DSN="host=$stage port=55181 user=pa_webchat sslmode=disable dbname=pa_webchat_$version" go test -race ./internal/webchat -run '^TestLegacyProtectedHistory$' -count=1 -v)
 psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55181 -U postgres "pa_webchat_$version" <<'SQL'
 INSERT INTO webchat.scheduled(owner_id,id,kind,spec,conversation_id,next_run_at,status,payload) SELECT 97000+n,lpad(n::text,32,'0'),'interest_brief','0 8 * * *',lpad((n+10)::text,32,'0'),now()-interval '1 hour',s,decode('010203','hex') FROM unnest(ARRAY['active','paused','cancelled','failed']) WITH ORDINALITY x(s,n);
 INSERT INTO webchat.scheduled(owner_id,id,kind,spec,conversation_id,next_run_at,status,payload,brief_progress) VALUES(2,repeat('a',32),'gmail_brief','0 9,18 * * *',repeat('b',32),now()-interval '1 hour','active',decode('040506','hex'),decode('070809','hex'));
SQL
 if (cd "$stage/$version" && go run ./cmd/webchat migrate --db "pa_webchat_$version" --socket "$stage" --port 55181 >"$stage/migrate-$version.log" 2>&1); then
   test "$version" = 772b77e || { echo 'old 018 unexpectedly accepted interest' >&2; exit 1; }
 else
   test "$version" = f717d73 || { cat "$stage/migrate-$version.log" >&2; exit 1; }
   grep -q '018' "$stage/migrate-$version.log" || { cat "$stage/migrate-$version.log" >&2; exit 1; }
 fi
 psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55181 -U postgres "pa_webchat_$version" <<'SQL'
 DO $$ DECLARE id text; BEGIN
  IF position('interest_brief' in pg_get_functiondef('webchat.claim_scheduled(integer)'::regprocedure))=0 THEN RAISE EXCEPTION 'legacy migration left mixed queue'; END IF;
  SELECT c.id INTO id FROM webchat.claim_scheduled(4) c;
  IF id<>repeat('a',32) THEN RAISE EXCEPTION 'ordinary queue failed to claim Gmail'; END IF;
  SELECT c.id INTO id FROM webchat.claim_interest_scheduled(4) c;
  IF id<>lpad('1',32,'0') THEN RAISE EXCEPTION 'interest queue was not isolated'; END IF;
  IF (SELECT encode(brief_progress,'hex') FROM webchat.scheduled s WHERE s.id=repeat('a',32))<>'070809' THEN RAISE EXCEPTION 'Gmail progress changed'; END IF;
 END $$;
SQL
 go run ./cmd/webchat migrate --db "pa_webchat_$version" --socket "$stage" --port 55181 >/dev/null
 # Exercise real encrypted conversations and four task states through two
 # archive / patched-legacy / current-restore cycles in the disposable DB.
 for cycle in 1 2; do
  psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55181 -U postgres "pa_webchat_$version" -f "$stage/archive-fixture.sql" >/dev/null
  (cd "$stage/$version" && go run ./cmd/webchat migrate --db "pa_webchat_$version" --socket "$stage" --port 55181 >/dev/null)
  (cd "$stage/$version" && LEGACY_TEST_EXISTING=1 LEGACY_TEST_DSN="host=$stage port=55181 user=pa_webchat sslmode=disable dbname=pa_webchat_$version" go test -race ./internal/webchat -run '^TestLegacyProtectedHistory$' -count=1 -v)
  go run ./cmd/webchat migrate --db "pa_webchat_$version" --socket "$stage" --port 55181 >/dev/null
  psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55181 -U postgres "pa_webchat_$version" -f deploy/interest-rollback-restore.sql >/dev/null
  psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55181 -U postgres "pa_webchat_$version" -c "DO \$\$ BEGIN IF (SELECT count(*) FROM webchat.scheduled WHERE kind='interest_brief' AND status='cancelled')<>4 OR (SELECT encode(brief_progress,'hex') FROM webchat.scheduled WHERE id=repeat('a',32))<>'070809' THEN RAISE EXCEPTION 'restore or Gmail'; END IF; END \$\$;"
  psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55181 -U postgres "pa_webchat_$version" -c "DO \$\$ BEGIN IF (SELECT count(DISTINCT status) FROM webchat_interest_archive.scheduled WHERE batch_id=1)<>4 OR (SELECT count(*) FROM webchat_interest_archive.scheduled)<>$((cycle * 4)) THEN RAISE EXCEPTION 'archived statuses or history'; END IF; END \$\$;"
 done
 echo "$version patched history and migration checks passed"
done
