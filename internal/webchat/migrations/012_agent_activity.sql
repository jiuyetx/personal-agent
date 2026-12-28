DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

ALTER TABLE webchat.actions DROP CONSTRAINT IF EXISTS actions_status_check;
ALTER TABLE webchat.actions ADD CONSTRAINT actions_status_check
    CHECK (status IN ('pending','executing','executed','failed','uncertain','cancelled'));

CREATE TABLE IF NOT EXISTS webchat.feed_reads (
    owner_id bigint NOT NULL CHECK (owner_id > 0 AND owner_id < 9007199254740992),
    id text NOT NULL CHECK (length(id) BETWEEN 1 AND 80),
    read_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, id)
);
ALTER TABLE webchat.feed_reads ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.feed_reads FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.feed_reads;
CREATE POLICY tenant ON webchat.feed_reads TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
GRANT SELECT, INSERT, DELETE ON webchat.feed_reads TO pa_webchat;

ALTER TABLE webchat.scheduled
    ADD COLUMN IF NOT EXISTS last_delivery_at timestamptz,
    ADD COLUMN IF NOT EXISTS last_error_at timestamptz;
GRANT UPDATE(last_delivery_at,last_error_at,spec) ON webchat.scheduled TO pa_webchat;
