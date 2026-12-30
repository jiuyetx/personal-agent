-- Run only as the isolated Webchat database owner after stopping all writers
-- and creating a verified backup. Keeps encrypted payloads and original status.
BEGIN;
DO $$ BEGIN
 IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$' OR current_user='pa_webchat' OR to_regnamespace('agent') IS NOT NULL THEN RAISE EXCEPTION 'expected isolated webchat database owner'; END IF;
 IF EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND usename='pa_webchat' AND pid<>pg_backend_pid()) THEN RAISE EXCEPTION 'stop Webchat connections before archiving'; END IF;
END $$;
LOCK TABLE webchat.scheduled IN ACCESS EXCLUSIVE MODE;
CREATE SCHEMA IF NOT EXISTS webchat_interest_archive;
REVOKE ALL ON SCHEMA webchat_interest_archive FROM PUBLIC,pa_webchat;
CREATE TABLE IF NOT EXISTS webchat_interest_archive.scheduled (LIKE webchat.scheduled INCLUDING ALL);
REVOKE ALL ON webchat_interest_archive.scheduled FROM PUBLIC,pa_webchat;
DELETE FROM webchat.push_queue WHERE (owner_id,event_id) IN (SELECT owner_id,id FROM webchat.agent_events WHERE interest_schedule_id IS NOT NULL);
UPDATE webchat.agent_events SET bark_due=NULL WHERE interest_schedule_id IS NOT NULL;
INSERT INTO webchat_interest_archive.scheduled SELECT * FROM webchat.scheduled WHERE kind='interest_brief';
DELETE FROM webchat.scheduled WHERE kind='interest_brief';
COMMIT;
