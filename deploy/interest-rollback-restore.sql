-- Run after the full new migration, before resuming Webchat. Recovered tasks
-- are cancelled so neither old nor new workers can send them automatically.
BEGIN;
DO $$ BEGIN
 IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$' OR current_user='pa_webchat' OR to_regnamespace('agent') IS NOT NULL THEN RAISE EXCEPTION 'expected isolated webchat database owner'; END IF;
 IF EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND usename='pa_webchat' AND pid<>pg_backend_pid()) THEN RAISE EXCEPTION 'stop Webchat connections before restoring'; END IF;
END $$;
LOCK TABLE webchat.scheduled IN ACCESS EXCLUSIVE MODE;
INSERT INTO webchat.scheduled SELECT (jsonb_populate_record(NULL::webchat.scheduled,to_jsonb(a)||'{"status":"cancelled","claimed_until":null}'::jsonb)).* FROM webchat_interest_archive.scheduled a;
COMMIT;
