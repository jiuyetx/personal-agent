DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

-- Pending external writes proposed by the agent (chat or scheduled tasks).
-- Nothing executes until the owner approves in the app; payload and receipt
-- stay AES-GCM sealed like turns and memories.
CREATE TABLE IF NOT EXISTS webchat.actions (
    owner_id bigint NOT NULL CHECK (owner_id > 0 AND owner_id < 9007199254740992),
    id text NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'),
    kind text NOT NULL CHECK (kind IN ('gmail_send','gmail_reply','gmail_modify','calendar_event')),
    status text NOT NULL CHECK (status IN ('pending','executed','failed','cancelled')),
    summary text NOT NULL CHECK (length(summary) <= 500),
    source text NOT NULL DEFAULT '' CHECK (length(source) <= 64),
    payload bytea NOT NULL,
    receipt bytea,
    created_at timestamptz NOT NULL DEFAULT now(),
    decided_at timestamptz,
    PRIMARY KEY (owner_id, id)
);
CREATE INDEX IF NOT EXISTS actions_owner_created ON webchat.actions (owner_id, created_at DESC);
ALTER TABLE webchat.actions ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.actions FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.actions;
CREATE POLICY tenant ON webchat.actions TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
GRANT SELECT, INSERT, DELETE, UPDATE(status,receipt,decided_at,payload) ON webchat.actions TO pa_webchat;

-- Per-owner mail triage corrections. A sender rule pins one From address to
-- a category; a keyword rule matches subject/sender/snippet text. Rules are
-- plaintext metadata like webchat.scheduled.spec.
CREATE TABLE IF NOT EXISTS webchat.mail_rules (
    owner_id bigint NOT NULL CHECK (owner_id > 0 AND owner_id < 9007199254740992),
    id text NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'),
    match text NOT NULL CHECK (match IN ('sender','keyword')),
    value text NOT NULL CHECK (length(value) BETWEEN 1 AND 200),
    category text NOT NULL CHECK (category IN ('求职','工作','财务','出行','安全','个人','资讯','社交','论坛','推广','其他')),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, id)
);
CREATE INDEX IF NOT EXISTS mail_rules_owner ON webchat.mail_rules (owner_id, created_at DESC);
ALTER TABLE webchat.mail_rules ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.mail_rules FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.mail_rules;
CREATE POLICY tenant ON webchat.mail_rules TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
GRANT SELECT, INSERT, DELETE ON webchat.mail_rules TO pa_webchat;

-- Long-term goals with a sealed payload holding the detail text and the
-- decomposed step list. The weekly review is an ordinary scheduled prompt
-- task whose id is stored inside the payload.
CREATE TABLE IF NOT EXISTS webchat.goals (
    owner_id bigint NOT NULL CHECK (owner_id > 0 AND owner_id < 9007199254740992),
    id text NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'),
    title text NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
    status text NOT NULL CHECK (status IN ('active','paused','done','archived')),
    target_date date,
    payload bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, id)
);
CREATE INDEX IF NOT EXISTS goals_owner_status ON webchat.goals (owner_id, status, created_at DESC);
ALTER TABLE webchat.goals ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.goals FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.goals;
CREATE POLICY tenant ON webchat.goals TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
GRANT SELECT, INSERT, DELETE, UPDATE(status,payload,updated_at) ON webchat.goals TO pa_webchat;
