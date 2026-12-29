DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

ALTER TABLE webchat.turns ADD COLUMN IF NOT EXISTS timeline_at timestamptz;
ALTER TABLE webchat.turns ADD COLUMN IF NOT EXISTS legacy_time boolean NOT NULL DEFAULT false;
ALTER TABLE webchat.turns ADD COLUMN IF NOT EXISTS suggestions_dismissed boolean NOT NULL DEFAULT false;

-- Legacy turns only have the conversation's last activity time.
UPDATE webchat.turns t SET timeline_at=c.updated_at, legacy_time=true
FROM webchat.conversations c
WHERE t.owner_id=c.owner_id AND t.conversation_id=c.id AND t.timeline_at IS NULL;

ALTER TABLE webchat.turns ALTER COLUMN timeline_at SET DEFAULT clock_timestamp();
ALTER TABLE webchat.turns ALTER COLUMN timeline_at SET NOT NULL;
GRANT UPDATE(suggestions_dismissed) ON webchat.turns TO pa_webchat;

CREATE INDEX IF NOT EXISTS turns_owner_timeline
ON webchat.turns(owner_id, timeline_at DESC, conversation_id DESC, revision DESC);
CREATE INDEX IF NOT EXISTS workflows_owner_timeline ON webchat.workflows(owner_id, (coalesce(finished_at,created_at)) DESC, id DESC);
CREATE INDEX IF NOT EXISTS actions_owner_timeline ON webchat.actions(owner_id, created_at DESC, id DESC);
