DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;


GRANT UPDATE(payload,updated_at) ON webchat.memories TO pa_webchat;

ALTER TABLE webchat.feed_reads ADD COLUMN IF NOT EXISTS disposition text
    CHECK (disposition IN ('accepted','dismissed'));
GRANT UPDATE(disposition,read_at) ON webchat.feed_reads TO pa_webchat;
