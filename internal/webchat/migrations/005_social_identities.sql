DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

-- Only a keyed digest of (provider, subject) crosses the database boundary.
-- Reserve [2^52, 2^53) for social logins, preserving exact JS integers.
CREATE TABLE IF NOT EXISTS webchat.social_identities (
    subject_digest text PRIMARY KEY CHECK (subject_digest ~ '^[0-9a-f]{64}$'),
    owner_id bigint GENERATED ALWAYS AS IDENTITY (
        MINVALUE 4503599627370496 START WITH 4503599627370496 MAXVALUE 9007199254740991 NO CYCLE
    ) UNIQUE CHECK (owner_id BETWEEN 4503599627370496 AND 9007199254740991)
);
ALTER TABLE webchat.social_identities ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.social_identities FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS identity_scope ON webchat.social_identities;
CREATE POLICY identity_scope ON webchat.social_identities TO pa_webchat
    USING (subject_digest = current_setting('webchat.social_digest', true))
    WITH CHECK (subject_digest = current_setting('webchat.social_digest', true));
REVOKE ALL ON webchat.social_identities FROM PUBLIC, pa_webchat;
GRANT SELECT, INSERT (subject_digest) ON webchat.social_identities TO pa_webchat;
