-- Applied by `webchat migrate` after the earlier files, idempotently on every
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

-- Owner-scoped scheduled tasks created through the agent tool loop. The
-- payload column is AES-GCM sealed by the application; spec and fire times
-- stay plaintext metadata like webchat.tasks.
CREATE TABLE IF NOT EXISTS webchat.scheduled (
    owner_id bigint NOT NULL CHECK (owner_id > 0 AND owner_id < 9007199254740992),
    id text NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'),
    kind text NOT NULL CHECK (kind IN ('reminder','prompt')),
    spec text NOT NULL CHECK (length(spec) <= 128),
    conversation_id text NOT NULL CHECK (conversation_id ~ '^[0-9a-f]{32}$'),
    next_run_at timestamptz NOT NULL,
    last_run_at timestamptz,
    runs integer NOT NULL DEFAULT 0 CHECK (runs >= 0),
    status text NOT NULL CHECK (status IN ('active','paused','done','cancelled','failed')),
    claimed_until timestamptz,
    payload bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, id)
);
CREATE INDEX IF NOT EXISTS scheduled_due ON webchat.scheduled (next_run_at) WHERE status='active';
CREATE INDEX IF NOT EXISTS scheduled_owner_created ON webchat.scheduled (owner_id, created_at DESC);
ALTER TABLE webchat.scheduled ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.scheduled FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.scheduled;
CREATE POLICY tenant ON webchat.scheduled TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
GRANT SELECT, INSERT, DELETE, UPDATE(status,next_run_at,last_run_at,runs,claimed_until) ON webchat.scheduled TO pa_webchat;

-- The scheduler must see due rows across owners while the runtime role stays
-- tenant-scoped. claim_scheduled is the only cross-owner path: it leases a
-- bounded batch and returns identifiers only, never payloads. Same pattern as
-- webchat.limit_sessions.
CREATE OR REPLACE FUNCTION webchat.claim_scheduled(p_limit integer)
RETURNS TABLE(owner_id bigint, id text)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF p_limit < 1 OR p_limit > 16 THEN
        RAISE EXCEPTION 'invalid claim limit';
    END IF;
    RETURN QUERY
    UPDATE webchat.scheduled s
    SET claimed_until = statement_timestamp() + interval '10 minutes'
    FROM (
        SELECT d.owner_id, d.id
        FROM webchat.scheduled d
        WHERE d.status='active' AND d.next_run_at <= statement_timestamp()
          AND (d.claimed_until IS NULL OR d.claimed_until <= statement_timestamp())
        ORDER BY d.next_run_at
        LIMIT p_limit
        FOR UPDATE SKIP LOCKED
    ) due
    WHERE s.owner_id = due.owner_id AND s.id = due.id
    RETURNING s.owner_id, s.id;
END $$;
REVOKE ALL ON FUNCTION webchat.claim_scheduled(integer) FROM PUBLIC, pa_webchat;
GRANT EXECUTE ON FUNCTION webchat.claim_scheduled(integer) TO pa_webchat;
