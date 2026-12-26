-- Applied by `webchat migrate` after 001_init.sql, idempotently on every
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

CREATE TABLE IF NOT EXISTS webchat.grants (
    owner_id bigint NOT NULL CHECK (owner_id > 0),
    tool text NOT NULL CHECK (tool IN ('conversation.export','conversation.checklist')),
    enabled boolean NOT NULL DEFAULT false,
    PRIMARY KEY (owner_id,tool)
);
CREATE TABLE IF NOT EXISTS webchat.tasks (
    owner_id bigint NOT NULL,
    id text NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'),
    tool text NOT NULL,
    conversation_id text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    status text NOT NULL CHECK (status IN ('pending','completed','failed','cancelled','rejected','expired','stale')),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts BETWEEN 0 AND 3),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL DEFAULT now() + interval '15 minutes',
    trace_id text NOT NULL CHECK (trace_id ~ '^[0-9a-f]{32}$'),
    result bytea,
    CHECK ((status='completed') = (result IS NOT NULL)),
    PRIMARY KEY (owner_id,id),
    FOREIGN KEY (owner_id,tool) REFERENCES webchat.grants(owner_id,tool),
    FOREIGN KEY (owner_id,conversation_id) REFERENCES webchat.conversations(owner_id,id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX IF NOT EXISTS tasks_pending ON webchat.tasks(owner_id,tool,conversation_id,revision) WHERE status='pending';
CREATE INDEX IF NOT EXISTS tasks_owner_created ON webchat.tasks(owner_id,created_at DESC);
ALTER TABLE webchat.grants ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.grants FORCE ROW LEVEL SECURITY;
ALTER TABLE webchat.tasks ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.tasks FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.grants;
CREATE POLICY tenant ON webchat.grants TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
DROP POLICY IF EXISTS tenant ON webchat.tasks;
CREATE POLICY tenant ON webchat.tasks TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
GRANT SELECT, INSERT, UPDATE(enabled) ON webchat.grants TO pa_webchat;
GRANT SELECT, INSERT, DELETE, UPDATE(status,attempts,trace_id,result) ON webchat.tasks TO pa_webchat;
