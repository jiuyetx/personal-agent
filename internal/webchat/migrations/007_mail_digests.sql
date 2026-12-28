DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

-- A row exists only while the owner has opted in for this connection.
-- Temporary pagination state is encrypted and cleared on completion.
CREATE TABLE IF NOT EXISTS webchat.mail_digests (
    owner_id bigint NOT NULL,
    account_id text NOT NULL,
    cutoff timestamptz NOT NULL,
    next_run timestamptz NOT NULL,
    last_conversation text,
    lease uuid,
    problem text NOT NULL DEFAULT '' CHECK (problem IN ('', 'retry', 'reconnect')),
    state bytea,
    PRIMARY KEY (owner_id, account_id),
    FOREIGN KEY (owner_id, account_id) REFERENCES webchat.google_connections(owner_id, id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS mail_digests_due ON webchat.mail_digests(next_run);
ALTER TABLE webchat.mail_digests ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.mail_digests FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.mail_digests;
CREATE POLICY tenant ON webchat.mail_digests TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
GRANT SELECT, INSERT, DELETE, UPDATE ON webchat.mail_digests TO pa_webchat;

-- The scheduler has no request/session to provide an owner. Only the claim
-- crosses scopes. It returns one due key, never credentials or mail state.
CREATE OR REPLACE FUNCTION webchat.claim_mail_digest()
RETURNS TABLE (owner_id bigint, account_id text, lease uuid)
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    WITH due AS (
        SELECT d.owner_id, d.account_id FROM webchat.mail_digests d
        WHERE d.next_run <= now() ORDER BY d.next_run
        LIMIT 1 FOR UPDATE SKIP LOCKED
    )
    UPDATE webchat.mail_digests d SET lease = gen_random_uuid(), next_run = now() + interval '3 minutes'
    FROM due WHERE (d.owner_id, d.account_id) = (due.owner_id, due.account_id)
    RETURNING d.owner_id, d.account_id, d.lease
$$;
REVOKE ALL ON FUNCTION webchat.claim_mail_digest() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION webchat.claim_mail_digest() TO pa_webchat;
