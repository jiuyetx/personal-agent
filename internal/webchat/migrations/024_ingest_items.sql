DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

-- Encrypted inbox for multimodal / share-sheet ingest items (URLs, notes,
-- on-device OCR excerpts, and extracted document text). Raw binary uploads are
-- never persisted here; only bounded metadata and text excerpts are sealed.
CREATE TABLE IF NOT EXISTS webchat.ingest_items (
    owner_id bigint NOT NULL CHECK (owner_id > 0 AND owner_id < 9007199254740992),
    id text NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'),
    source_kind text NOT NULL CHECK (source_kind IN ('url','text','ocr','document')),
    sha256_hex text NOT NULL CHECK (sha256_hex ~ '^[0-9a-f]{64}$'),
    knowledge_id text CHECK (knowledge_id IS NULL OR knowledge_id ~ '^[0-9a-f]{32}$'),
    action_id text CHECK (action_id IS NULL OR action_id ~ '^[0-9a-f]{32}$'),
    created_at timestamptz NOT NULL DEFAULT now(),
    payload bytea NOT NULL CHECK (octet_length(payload) <= 65536),
    PRIMARY KEY (owner_id, id)
);

CREATE INDEX IF NOT EXISTS ingest_items_owner_sha_created
    ON webchat.ingest_items (owner_id, sha256_hex, created_at DESC);

CREATE INDEX IF NOT EXISTS ingest_items_owner_created
    ON webchat.ingest_items (owner_id, created_at DESC, id);

ALTER TABLE webchat.ingest_items ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.ingest_items FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.ingest_items;
CREATE POLICY tenant ON webchat.ingest_items TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);

GRANT SELECT, INSERT, DELETE ON webchat.ingest_items TO pa_webchat;
