#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
stage=$(mktemp -d /tmp/pa-rollback.XXXXXX)
cleanup(){ if test -f "$stage/db/postmaster.pid"; then pg_ctl -D "$stage/db" -m fast -w stop >/dev/null; fi; rm -rf -- "$stage"; }
trap cleanup EXIT
initdb -D "$stage/db" -A trust -U postgres -E UTF8 --locale=C >/dev/null
pg_ctl -D "$stage/db" -l "$stage/server.log" -o "-k $stage -h '' -p 55180" -w start >/dev/null
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres postgres -c 'CREATE ROLE pa_webchat LOGIN' -c 'CREATE DATABASE pa_webchat_test' >/dev/null
go run ./cmd/webchat migrate --db pa_webchat_test --socket "$stage" --port 55180 >/dev/null
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test <<'SQL'
INSERT INTO webchat.scheduled(owner_id,id,kind,spec,conversation_id,next_run_at,status,payload) SELECT n,lpad(n::text,32,'0'),'interest_brief','0 8 * * *',lpad((n+10)::text,32,'0'),now(),s,decode('010203','hex') FROM unnest(ARRAY['active','paused','cancelled','failed']) WITH ORDINALITY x(s,n);
INSERT INTO webchat.scheduled(owner_id,id,kind,spec,conversation_id,next_run_at,status,payload,brief_progress) VALUES(2,repeat('a',32),'gmail_brief','0 9,18 * * *',repeat('b',32),now(),'active',decode('040506','hex'),decode('070809','hex'));
INSERT INTO webchat.agent_events(owner_id,id,visible,payload,bark_due,interest_schedule_id) VALUES(1,repeat('c',32),false,decode('01','hex'),now(),lpad('1',32,'0')),(2,repeat('d',32),false,decode('02','hex'),now(),NULL);
INSERT INTO webchat.push_devices(owner_id,id,session_digest,mode,payload) VALUES(1,repeat('e',32),'synthetic','sandbox',decode('01','hex'));
INSERT INTO webchat.push_queue(owner_id,event_id,device_id) VALUES(1,repeat('c',32),repeat('e',32));
SQL
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -c "INSERT INTO webchat.conversations(owner_id,id,revision) VALUES (99,repeat('f',32),1); INSERT INTO webchat.turns(owner_id,conversation_id,revision,payload) VALUES (99,repeat('f',32),1,decode('01','hex'));"
if psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -f deploy/interest-rollback-archive.sql >"$stage/blocked.log" 2>&1; then echo 'history gate failed' >&2; exit 1; fi
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -c "DELETE FROM webchat.conversations WHERE owner_id=99;"
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -f deploy/interest-rollback-archive.sql >/dev/null
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test <<'SQL'
DO $$ BEGIN IF (SELECT count(*) FROM webchat.scheduled WHERE kind='interest_brief')<>0 OR (SELECT count(*) FROM webchat_interest_archive.scheduled)<>4 OR (SELECT count(DISTINCT status) FROM webchat_interest_archive.scheduled)<>4 THEN RAISE EXCEPTION 'archive'; END IF; IF EXISTS(SELECT 1 FROM webchat.push_queue WHERE owner_id=1) OR EXISTS(SELECT 1 FROM webchat.agent_events WHERE owner_id=1 AND bark_due IS NOT NULL) OR NOT EXISTS(SELECT 1 FROM webchat.agent_events WHERE owner_id=2 AND bark_due IS NOT NULL) THEN RAISE EXCEPTION 'notification isolation'; END IF; END $$;
DO $$ BEGIN IF (SELECT count(*) FROM webchat.scheduled WHERE kind='gmail_brief' AND status='active' AND encode(payload,'hex')='040506' AND encode(brief_progress,'hex')='070809')<>1 THEN RAISE EXCEPTION 'gmail'; END IF; END $$;
SQL
mkdir "$stage/old"
git archive "${PA_ROLLBACK_BASE:-f717d73}" | tar -xf - -C "$stage/old"
(cd "$stage/old" && go run ./cmd/webchat migrate --db pa_webchat_test --socket "$stage" --port 55180 >/dev/null)
cat > "$stage/old/internal/webchat/zz_interest_rollback_test.go" <<'GO'
package webchat
import("context";"errors";"os";"testing")
func TestArchivedInterestCannotResume(t *testing.T){
 ctx:=context.Background();dsn:="host="+os.Getenv("PA_DRILL_SOCKET")+" port=55180 user=pa_webchat sslmode=disable dbname=pa_webchat_test"
 db,err:=openStore(ctx,dsn,make([]byte,32));if err!=nil{t.Fatal(err)};defer db.db.Close()
 if _,err=db.scheduledUpdate(ctx,2,"00000000000000000000000000000002","resume");!errors.Is(err,errMissing){t.Fatalf("old runtime resumed archived task: %v",err)}
}
GO
(cd "$stage/old" && PA_DRILL_SOCKET="$stage" go test ./internal/webchat -run '^TestArchivedInterestCannotResume$' -count=1)
go run ./cmd/webchat migrate --db pa_webchat_test --socket "$stage" --port 55180 >/dev/null
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -f deploy/interest-rollback-restore.sql >/dev/null
(cd "$stage/old" && PA_DRILL_SOCKET="$stage" go test ./internal/webchat -run '^TestArchivedInterestCannotResume$' -count=1)
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test <<'SQL'
DO $$ BEGIN IF (SELECT count(*) FROM webchat.scheduled WHERE kind='interest_brief' AND status='cancelled')<>4 THEN RAISE EXCEPTION 'restore'; END IF; IF (SELECT count(*) FROM webchat.scheduled WHERE kind='gmail_brief' AND status='active' AND encode(payload,'hex')='040506' AND encode(brief_progress,'hex')='070809')<>1 THEN RAISE EXCEPTION 'gmail'; END IF; END $$;
SQL
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -f deploy/interest-rollback-archive.sql >/dev/null
mkdir "$stage/previous"
git archive 772b77e | tar -xf - -C "$stage/previous"
(cd "$stage/previous" && go run ./cmd/webchat migrate --db pa_webchat_test --socket "$stage" --port 55180 >/dev/null)
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -c "DO \$\$ BEGIN IF position('interest_brief' in pg_get_functiondef('webchat.claim_scheduled(integer)'::regprocedure))<>0 THEN RAISE EXCEPTION 'expected legacy mixed claim'; END IF; END \$\$;"
go run ./cmd/webchat migrate --db pa_webchat_test --socket "$stage" --port 55180 >/dev/null
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -c "DO \$\$ BEGIN IF position('interest_brief' in pg_get_functiondef('webchat.claim_scheduled(integer)'::regprocedure))=0 THEN RAISE EXCEPTION 'queue not repaired'; END IF; END \$\$;"
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -c "INSERT INTO webchat.scheduled SELECT (jsonb_populate_record(NULL::webchat.scheduled,to_jsonb(a))).* FROM webchat_interest_archive.scheduled a WHERE batch_id=(SELECT max(id) FROM webchat_interest_archive.batches) LIMIT 1;"
if psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -f deploy/interest-rollback-restore.sql >"$stage/conflict.log" 2>&1; then echo 'conflict gate failed' >&2; exit 1; fi
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -c "DELETE FROM webchat.scheduled WHERE kind='interest_brief';"
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -f deploy/interest-rollback-restore.sql >/dev/null
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -c "DO \$\$ BEGIN IF (SELECT count(*) FROM webchat_interest_archive.batches WHERE restored_at IS NOT NULL)<>2 OR (SELECT count(*) FROM webchat_interest_archive.scheduled)<>8 OR (SELECT count(*) FROM webchat.scheduled WHERE kind='interest_brief' AND status='cancelled')<>4 THEN RAISE EXCEPTION 'second round'; END IF; END \$\$;"
# Recreate the original pre-batch archive shape in this disposable database.
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test <<'SQL'
DROP TABLE webchat_interest_archive.scheduled,webchat_interest_archive.batches;
CREATE TABLE webchat_interest_archive.scheduled (LIKE webchat.scheduled INCLUDING ALL);
INSERT INTO webchat_interest_archive.scheduled SELECT * FROM webchat.scheduled WHERE kind='interest_brief';
DELETE FROM webchat.scheduled WHERE kind='interest_brief';
SQL
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -f deploy/interest-rollback-restore.sql >/dev/null
psql -X -v ON_ERROR_STOP=1 -h "$stage" -p 55180 -U postgres pa_webchat_test -c "DO \$\$ BEGIN IF (SELECT count(*) FROM webchat_interest_archive.batches WHERE id=0 AND restored_at IS NOT NULL)<>1 OR (SELECT count(*) FROM webchat.scheduled WHERE kind='interest_brief' AND status='cancelled')<>4 THEN RAISE EXCEPTION 'legacy batch not restored'; END IF; END \$\$;"
echo 'isolated archive and restore passed'
