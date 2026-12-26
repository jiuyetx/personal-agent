-- Applied by `webchat migrate` after 002_tasks.sql, idempotently on every
-- webchat deploy. Run as the isolated Web Chat database superuser.
DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

-- Owner-scoped long-term memory. Content stays encrypted in payload, exactly
-- like turns; only identifiers and timestamps are plaintext.
CREATE TABLE IF NOT EXISTS webchat.memories (
    owner_id bigint NOT NULL CHECK (owner_id > 0),
    id text NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'),
    payload bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, id)
);
CREATE INDEX IF NOT EXISTS memories_owner_created ON webchat.memories(owner_id, created_at DESC);
ALTER TABLE webchat.memories ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.memories FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.memories;
CREATE POLICY tenant ON webchat.memories TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
GRANT SELECT, INSERT, DELETE ON webchat.memories TO pa_webchat;
