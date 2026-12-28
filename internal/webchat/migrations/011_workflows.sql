DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

CREATE TABLE IF NOT EXISTS webchat.knowledge_files (
    owner_id bigint NOT NULL CHECK (owner_id > 0),
    id text NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'),
    created_at timestamptz NOT NULL DEFAULT now(),
    payload bytea NOT NULL CHECK (octet_length(payload) <= 65536),
    PRIMARY KEY (owner_id,id)
);

CREATE TABLE IF NOT EXISTS webchat.workflows (
    owner_id bigint NOT NULL CHECK (owner_id > 0),
    id text NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'),
    kind text NOT NULL CHECK (kind IN ('web_brief','inbox_agenda','goal_review')),
    status text NOT NULL CHECK (status IN ('active','paused','failed','completed','cancelled','expired')),
    due_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    attempts integer NOT NULL DEFAULT 0,
    retries integer NOT NULL DEFAULT 0,
    model_tokens integer NOT NULL DEFAULT 0,
    model_calls integer NOT NULL DEFAULT 0,
    model_cost double precision,
    model_estimated boolean NOT NULL DEFAULT false,
    useful boolean,
    payload bytea NOT NULL CHECK (octet_length(payload) <= 524288),
    PRIMARY KEY (owner_id,id)
);
CREATE INDEX IF NOT EXISTS workflows_due ON webchat.workflows (due_at) WHERE due_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS workflows_owner_created ON webchat.workflows (owner_id, created_at DESC);

ALTER TABLE webchat.knowledge_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.knowledge_files FORCE ROW LEVEL SECURITY;
ALTER TABLE webchat.workflows ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.workflows FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.knowledge_files;
CREATE POLICY tenant ON webchat.knowledge_files TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
DROP POLICY IF EXISTS tenant ON webchat.workflows;
CREATE POLICY tenant ON webchat.workflows TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
GRANT SELECT, INSERT, DELETE ON webchat.knowledge_files TO pa_webchat;
GRANT SELECT, INSERT, UPDATE(status,due_at,finished_at,attempts,retries,model_tokens,model_calls,model_cost,model_estimated,useful,payload)
    ON webchat.workflows TO pa_webchat;

-- The worker can discover due IDs. It must acquire a scoped row lock
-- and persist a step lease before dispatching any work.
CREATE OR REPLACE FUNCTION webchat.due_workflows()
RETURNS TABLE(owner_id bigint,id text)
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT w.owner_id,w.id FROM webchat.workflows w
    WHERE w.due_at <= statement_timestamp()
    ORDER BY w.due_at,w.owner_id,w.id LIMIT 8
$$;
REVOKE ALL ON FUNCTION webchat.due_workflows() FROM PUBLIC, pa_webchat;
GRANT EXECUTE ON FUNCTION webchat.due_workflows() TO pa_webchat;
