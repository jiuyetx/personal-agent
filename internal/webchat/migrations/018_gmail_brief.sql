DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

-- Keep the original subscription immutable. Only the scheduler's sealed
-- per-inbox checkpoints change when a report is committed.
ALTER TABLE webchat.scheduled DROP CONSTRAINT IF EXISTS scheduled_kind_check;
ALTER TABLE webchat.scheduled ADD CONSTRAINT scheduled_kind_check
    CHECK (kind IN ('reminder','prompt','gmail_brief','interest_brief'));
ALTER TABLE webchat.scheduled ADD COLUMN IF NOT EXISTS brief_progress bytea;
GRANT UPDATE(brief_progress) ON webchat.scheduled TO pa_webchat;
