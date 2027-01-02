DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

-- Extend webchat.actions with calendar reschedule/cancel, iOS reminder creation,
-- and external-taint provenance flag (backward-compatible default false).
ALTER TABLE webchat.actions DROP CONSTRAINT IF EXISTS actions_kind_check;
ALTER TABLE webchat.actions ADD CONSTRAINT actions_kind_check CHECK (
    kind IN (
        'gmail_send',
        'gmail_reply',
        'gmail_modify',
        'calendar_event',
        'calendar_update',
        'calendar_cancel',
        'ios_reminder_create'
    )
);
ALTER TABLE webchat.actions ADD COLUMN IF NOT EXISTS tainted boolean NOT NULL DEFAULT false;
