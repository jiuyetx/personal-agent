DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

ALTER TABLE webchat.scheduled
    ADD COLUMN IF NOT EXISTS interest_progress bytea,
    ADD COLUMN IF NOT EXISTS interest_checked_at timestamptz,
    ADD COLUMN IF NOT EXISTS interest_problem boolean NOT NULL DEFAULT false;
GRANT UPDATE(interest_progress,interest_checked_at,interest_problem) ON webchat.scheduled TO pa_webchat;
CREATE UNIQUE INDEX IF NOT EXISTS scheduled_interest_one
    ON webchat.scheduled(owner_id)
    WHERE kind='interest_brief' AND status IN ('active','paused');
ALTER TABLE webchat.agent_events ADD COLUMN IF NOT EXISTS interest_schedule_id text;
CREATE INDEX IF NOT EXISTS agent_events_interest_schedule
    ON webchat.agent_events(owner_id, interest_schedule_id) WHERE interest_schedule_id IS NOT NULL;
