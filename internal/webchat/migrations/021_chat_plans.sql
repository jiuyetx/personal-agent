DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

-- Per-conversation encrypted read-only planning state, clarification bindings,
-- and cross-turn external taint decay watermark.
CREATE TABLE IF NOT EXISTS webchat.chat_plans (
    owner_id bigint NOT NULL CHECK (owner_id > 0 AND owner_id < 9007199254740992),
    conversation_id text NOT NULL CHECK (conversation_id ~ '^[0-9a-f]{32}$'),
    status text NOT NULL CHECK (status IN ('active','awaiting_clarification','done','halted')),
    source_revision bigint NOT NULL CHECK (source_revision >= 0),
    tainted_until_rev bigint NOT NULL DEFAULT 0 CHECK (tainted_until_rev >= 0),
    expires_at timestamptz NOT NULL,
    payload bytea NOT NULL CHECK (octet_length(payload) <= 16384),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, conversation_id),
    FOREIGN KEY (owner_id, conversation_id)
        REFERENCES webchat.conversations (owner_id, id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS chat_plans_owner_status ON webchat.chat_plans (owner_id, status, expires_at);

ALTER TABLE webchat.chat_plans ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.chat_plans FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.chat_plans;
CREATE POLICY tenant ON webchat.chat_plans TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);

GRANT SELECT, INSERT, DELETE, UPDATE (status, source_revision, tainted_until_rev, expires_at, payload, updated_at) ON webchat.chat_plans TO pa_webchat;
