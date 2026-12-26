-- Applied by `webchat migrate` as the database superuser, idempotently on
-- every webchat deploy. Provision the login pa_webchat separately; the
-- application role must never run this file.
DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
    EXECUTE format('REVOKE ALL ON DATABASE %I FROM PUBLIC', current_database());
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO pa_webchat', current_database());
END $$;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
CREATE SCHEMA IF NOT EXISTS webchat;
GRANT USAGE ON SCHEMA webchat TO pa_webchat;

CREATE TABLE IF NOT EXISTS webchat.conversations (
    owner_id bigint NOT NULL CHECK (owner_id > 0),
    id text NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'),
    revision bigint NOT NULL CHECK (revision > 0),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, id)
);
CREATE INDEX IF NOT EXISTS conversations_owner_updated ON webchat.conversations (owner_id, updated_at DESC);
CREATE TABLE IF NOT EXISTS webchat.turns (
    owner_id bigint NOT NULL,
    conversation_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    payload bytea NOT NULL,
    PRIMARY KEY (owner_id, conversation_id, revision),
    FOREIGN KEY (owner_id, conversation_id)
        REFERENCES webchat.conversations (owner_id, id) ON DELETE CASCADE
);

ALTER TABLE webchat.conversations ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.conversations FORCE ROW LEVEL SECURITY;
ALTER TABLE webchat.turns ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.turns FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.conversations;
CREATE POLICY tenant ON webchat.conversations TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
DROP POLICY IF EXISTS tenant ON webchat.turns;
CREATE POLICY tenant ON webchat.turns TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
GRANT SELECT, INSERT, DELETE, UPDATE (revision, updated_at) ON webchat.conversations TO pa_webchat;
GRANT SELECT, INSERT ON webchat.turns TO pa_webchat;
