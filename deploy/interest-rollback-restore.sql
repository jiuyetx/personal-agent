-- Run after the full new migration, before resuming Webchat. Recovered tasks
-- are cancelled so neither old nor new workers can send them automatically.
BEGIN;
DO $$ BEGIN
 IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$' OR current_user='pa_webchat' OR to_regnamespace('agent') IS NOT NULL THEN RAISE EXCEPTION 'expected isolated webchat database owner'; END IF;
 IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname=current_user AND (rolsuper OR rolbypassrls)) THEN RAISE EXCEPTION 'restore requires row security bypass'; END IF;
 IF EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid()) THEN RAISE EXCEPTION 'stop all other database connections before restoring'; END IF;
END $$;
LOCK TABLE webchat.scheduled IN ACCESS EXCLUSIVE MODE;
CREATE TABLE IF NOT EXISTS webchat_interest_archive.batches (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, created_at timestamptz NOT NULL DEFAULT now(), restored_at timestamptz);
REVOKE ALL ON ALL TABLES IN SCHEMA webchat_interest_archive FROM PUBLIC,pa_webchat;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA webchat_interest_archive FROM PUBLIC,pa_webchat;
ALTER TABLE webchat_interest_archive.scheduled ADD COLUMN IF NOT EXISTS batch_id bigint NOT NULL DEFAULT 0;
ALTER TABLE webchat_interest_archive.scheduled DROP CONSTRAINT IF EXISTS scheduled_pkey;
ALTER TABLE webchat_interest_archive.scheduled ADD PRIMARY KEY (batch_id,owner_id,id);
INSERT INTO webchat_interest_archive.batches(id) OVERRIDING SYSTEM VALUE
 SELECT 0 WHERE EXISTS (SELECT 1 FROM webchat_interest_archive.scheduled WHERE batch_id=0)
 ON CONFLICT (id) DO NOTHING;
DO $$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM webchat_interest_archive.batches WHERE restored_at IS NULL) THEN RAISE EXCEPTION 'no unrestored archive batch'; END IF;
 IF EXISTS (SELECT 1 FROM webchat_interest_archive.scheduled a JOIN webchat.scheduled s USING(owner_id,id) WHERE a.batch_id=(SELECT max(id) FROM webchat_interest_archive.batches WHERE restored_at IS NULL)) THEN RAISE EXCEPTION 'archive conflicts with existing task'; END IF;
END $$;
INSERT INTO webchat.scheduled SELECT (jsonb_populate_record(NULL::webchat.scheduled,to_jsonb(a)||'{"status":"cancelled","claimed_until":null}'::jsonb)).* FROM webchat_interest_archive.scheduled a WHERE a.batch_id=(SELECT max(id) FROM webchat_interest_archive.batches WHERE restored_at IS NULL);
UPDATE webchat_interest_archive.batches SET restored_at=now() WHERE id=(SELECT max(id) FROM webchat_interest_archive.batches WHERE restored_at IS NULL);
COMMIT;
