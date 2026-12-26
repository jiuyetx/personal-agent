DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

-- Only encrypted Google grants live here. No mailbox text or plaintext addresses.
CREATE TABLE IF NOT EXISTS webchat.google_connections (
    owner_id bigint NOT NULL CHECK (owner_id > 0),
    id text NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'),
    payload bytea NOT NULL,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    PRIMARY KEY (owner_id, id)
);
ALTER TABLE webchat.google_connections ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.google_connections FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.google_connections;
CREATE POLICY tenant ON webchat.google_connections TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
GRANT SELECT, INSERT, DELETE, UPDATE (payload,revision) ON webchat.google_connections TO pa_webchat;
