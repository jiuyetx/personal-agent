-- Run only as the isolated Webchat database owner after stopping all writers
-- and creating a verified backup. Keeps encrypted payloads and original status.
BEGIN;
DO $$ BEGIN
 IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$' OR current_user='pa_webchat' OR to_regnamespace('agent') IS NOT NULL THEN RAISE EXCEPTION 'expected isolated webchat database owner'; END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname=current_user AND (rolsuper OR rolbypassrls)) THEN RAISE EXCEPTION 'archive requires row security bypass'; END IF;
 IF EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid()) THEN RAISE EXCEPTION 'stop all other database connections before archiving'; END IF;
END $$;
LOCK TABLE webchat.scheduled IN ACCESS EXCLUSIVE MODE;
-- Older releases cannot recognise encrypted interest history, including legacy
-- titles and cached summaries.  Their presence cannot be safely determined
-- from SQL, so conservatively refuse downgrade if any conversation has turns.
LOCK TABLE webchat.turns IN ACCESS EXCLUSIVE MODE;
LOCK TABLE webchat.context_notes IN ACCESS EXCLUSIVE MODE;
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM webchat.turns) OR EXISTS (SELECT 1 FROM webchat.context_notes) THEN
  RAISE EXCEPTION 'unsafe downgrade: encrypted conversation history exists';
 END IF;
END $$;
CREATE SCHEMA IF NOT EXISTS webchat_interest_archive;
REVOKE ALL ON SCHEMA webchat_interest_archive FROM PUBLIC,pa_webchat;
CREATE TABLE IF NOT EXISTS webchat_interest_archive.scheduled (LIKE webchat.scheduled INCLUDING ALL);
REVOKE ALL ON webchat_interest_archive.scheduled FROM PUBLIC,pa_webchat;
CREATE TABLE IF NOT EXISTS webchat_interest_archive.batches (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, created_at timestamptz NOT NULL DEFAULT now(), restored_at timestamptz);
REVOKE ALL ON ALL TABLES IN SCHEMA webchat_interest_archive FROM PUBLIC,pa_webchat;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA webchat_interest_archive FROM PUBLIC,pa_webchat;
ALTER TABLE webchat_interest_archive.scheduled ADD COLUMN IF NOT EXISTS batch_id bigint NOT NULL DEFAULT 0;
ALTER TABLE webchat_interest_archive.scheduled DROP CONSTRAINT IF EXISTS scheduled_pkey;
ALTER TABLE webchat_interest_archive.scheduled ADD PRIMARY KEY (batch_id,owner_id,id);
-- Preserve the original pre-batch archive as an auditable pending batch.
INSERT INTO webchat_interest_archive.batches(id) OVERRIDING SYSTEM VALUE
 SELECT 0 WHERE EXISTS (SELECT 1 FROM webchat_interest_archive.scheduled WHERE batch_id=0)
 ON CONFLICT (id) DO NOTHING;
DELETE FROM webchat.push_queue WHERE (owner_id,event_id) IN (SELECT owner_id,id FROM webchat.agent_events WHERE interest_schedule_id IS NOT NULL);
UPDATE webchat.agent_events SET bark_due=NULL WHERE interest_schedule_id IS NOT NULL;
INSERT INTO webchat_interest_archive.batches DEFAULT VALUES;
INSERT INTO webchat_interest_archive.scheduled SELECT s.*,currval(pg_get_serial_sequence('webchat_interest_archive.batches','id')) FROM webchat.scheduled s WHERE kind='interest_brief';
DELETE FROM webchat.scheduled WHERE kind='interest_brief';
COMMIT;
