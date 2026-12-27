DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

-- Authentication precedes owner scoping. Only the digest of the presented
-- cookie can select or revoke a session, including on a reused connection.
CREATE TABLE IF NOT EXISTS webchat.sessions (
    token_digest text PRIMARY KEY CHECK (token_digest ~ '^[0-9a-f]{64}$'),
    owner_id bigint NOT NULL CHECK (owner_id > 0 AND owner_id < 9007199254740992),
    expires_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_expiry ON webchat.sessions (expires_at);
ALTER TABLE webchat.sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.sessions FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS session_scope ON webchat.sessions;
CREATE POLICY session_scope ON webchat.sessions TO pa_webchat
    USING (token_digest = current_setting('webchat.session_digest', true))
    WITH CHECK (token_digest = current_setting('webchat.session_digest', true));
REVOKE ALL ON webchat.sessions FROM PUBLIC, pa_webchat;
GRANT SELECT, INSERT, DELETE ON webchat.sessions TO pa_webchat;

-- Preserve the global login limit without giving the runtime role access to
-- other sessions. replaceSession serializes logins before rotating cookies.
CREATE OR REPLACE FUNCTION webchat.limit_sessions() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    DELETE FROM webchat.sessions WHERE expires_at <= statement_timestamp();
    IF (SELECT count(*) FROM webchat.sessions) >= 10000 THEN
        RAISE EXCEPTION 'session limit reached';
    END IF;
    RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION webchat.limit_sessions() FROM PUBLIC, pa_webchat;
DROP TRIGGER IF EXISTS limit_sessions ON webchat.sessions;
CREATE TRIGGER limit_sessions BEFORE INSERT ON webchat.sessions
    FOR EACH ROW EXECUTE FUNCTION webchat.limit_sessions();
