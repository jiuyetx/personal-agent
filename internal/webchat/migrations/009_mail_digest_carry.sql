DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

-- carry holds the previous digest's still-actionable message references so the
-- next report can flag mail the user has not read yet. It is AEAD-sealed by
-- the application like state, and cleared on completion like state.
ALTER TABLE webchat.mail_digests ADD COLUMN IF NOT EXISTS carry bytea;
