DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

-- Rolling per-conversation context summaries. The payload is sealed with the
-- same owner-scoped AEAD as turns; through_revision is the highest turn
-- revision already folded into the summary.
CREATE TABLE IF NOT EXISTS webchat.context_notes (
    owner_id bigint NOT NULL CHECK (owner_id > 0),
    conversation_id text NOT NULL CHECK (conversation_id ~ '^[0-9a-f]{32}$'),
    through_revision bigint NOT NULL CHECK (through_revision >= 0),
    payload bytea NOT NULL CHECK (octet_length(payload) <= 8192),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, conversation_id)
);

ALTER TABLE webchat.context_notes ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.context_notes FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.context_notes;
CREATE POLICY tenant ON webchat.context_notes TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id',true),'')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id',true),'')::bigint);

GRANT SELECT, INSERT, UPDATE ON webchat.context_notes TO pa_webchat;
