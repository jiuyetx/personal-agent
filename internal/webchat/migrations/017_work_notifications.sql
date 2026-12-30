DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

-- Only new work receipts for the explicitly configured Bark account are
-- queued. Historical events and accounts using APNs stay untouched.
ALTER TABLE webchat.agent_events
    ADD COLUMN IF NOT EXISTS delivery boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS bark_due timestamptz,
    ADD COLUMN IF NOT EXISTS bark_attempts integer NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS agent_events_delivery
    ON webchat.agent_events(owner_id,created_at DESC,id DESC) WHERE delivery;
CREATE INDEX IF NOT EXISTS agent_events_bark_due
    ON webchat.agent_events(owner_id,bark_due) WHERE bark_due IS NOT NULL;
GRANT UPDATE(bark_due,bark_attempts) ON webchat.agent_events TO pa_webchat;
