DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = current_user AND (rolsuper OR rolbypassrls)
    ) THEN
        RAISE EXCEPTION 'proactive claim function requires an owner with row security bypass';
    END IF;
END $$;

CREATE TABLE IF NOT EXISTS webchat.proactive_events (
    owner_id bigint NOT NULL CHECK (owner_id > 0 AND owner_id < 9007199254740992),
    id text NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'),
    account_id text NOT NULL CHECK (account_id ~ '^[0-9a-f]{32}$'),
    dedupe_key text NOT NULL CHECK (dedupe_key ~ '^[0-9a-f]{64}$'),
    kind text NOT NULL CHECK (kind IN ('priority_mail', 'calendar_conflict')),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'claimed', 'completed', 'failed', 'revoked')),
    payload bytea NOT NULL CHECK (octet_length(payload) <= 16384),
    claimed_until timestamptz,
    created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
    PRIMARY KEY (owner_id, id),
    UNIQUE (owner_id, dedupe_key),
    CHECK ((status = 'claimed') = (claimed_until IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS proactive_events_due
    ON webchat.proactive_events (created_at, owner_id, id)
    WHERE status IN ('pending', 'claimed');
CREATE INDEX IF NOT EXISTS proactive_events_account
    ON webchat.proactive_events (owner_id, account_id);

ALTER TABLE webchat.proactive_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.proactive_events FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.proactive_events;
CREATE POLICY tenant ON webchat.proactive_events TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
GRANT SELECT, INSERT (owner_id, id, account_id, dedupe_key, kind, payload),
    UPDATE (status, claimed_until) ON webchat.proactive_events TO pa_webchat;

-- The service role may resolve its own events. The claim function writes
-- leases as its separate owner and charges the budget in the same statement.
CREATE OR REPLACE FUNCTION webchat.guard_proactive_transition()
RETURNS trigger
LANGUAGE plpgsql SECURITY INVOKER SET search_path = pg_catalog,pg_temp AS $$
BEGIN
    IF current_user = 'pa_webchat' AND NOT (
        NEW.claimed_until IS NULL AND (
            (OLD.status = 'pending' AND NEW.status = 'revoked')
            OR (OLD.status = 'claimed' AND NEW.status IN ('completed', 'failed', 'revoked'))
        )
    ) THEN
        RAISE EXCEPTION 'invalid proactive event transition' USING ERRCODE = '42501';
    END IF;
    RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION webchat.guard_proactive_transition() FROM PUBLIC,pa_webchat;
DROP TRIGGER IF EXISTS guard_proactive_transition ON webchat.proactive_events;
CREATE TRIGGER guard_proactive_transition BEFORE UPDATE OF status, claimed_until
    ON webchat.proactive_events FOR EACH ROW EXECUTE FUNCTION webchat.guard_proactive_transition();

CREATE TABLE IF NOT EXISTS webchat.proactive_daily_budget (
    owner_id bigint NOT NULL CHECK (owner_id > 0 AND owner_id < 9007199254740992),
    budget_day date NOT NULL,
    attempts integer NOT NULL CHECK (attempts BETWEEN 1 AND 6),
    PRIMARY KEY (owner_id, budget_day)
);

ALTER TABLE webchat.proactive_daily_budget ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.proactive_daily_budget FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.proactive_daily_budget;
CREATE POLICY tenant ON webchat.proactive_daily_budget TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
GRANT SELECT ON webchat.proactive_daily_budget TO pa_webchat;

-- Each lease, including a recovered lease, spends one attempt on the local day.
DROP FUNCTION IF EXISTS webchat.claim_proactive_events(integer);
CREATE OR REPLACE FUNCTION webchat.claim_proactive_events(p_limit integer, p_owners bigint[])
RETURNS TABLE(owner_id bigint, id text, claimed_until timestamptz)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog,pg_temp AS $$
DECLARE
    candidate record;
    claim_time timestamptz := statement_timestamp();
    local_day date := (claim_time AT TIME ZONE 'Asia/Shanghai')::date;
BEGIN
    IF p_limit IS NULL OR p_limit < 1 OR p_limit > 16 THEN
        RAISE EXCEPTION 'invalid proactive claim limit';
    END IF;
    IF cardinality(p_owners) > 32 THEN
        RAISE EXCEPTION 'invalid proactive owner limit';
    END IF;
    -- Lock shared budget rows in owner order. The upsert enforces the limit
    -- even if other transactions leased different events for the same owner.
    FOR candidate IN
        SELECT due.owner_id, due.id, due.created_at
        FROM (
            SELECT e.owner_id, e.id, e.created_at
            FROM webchat.proactive_events e
            WHERE e.owner_id = ANY(p_owners) AND (e.status = 'pending'
                OR (e.status = 'claimed' AND e.claimed_until <= claim_time))
              AND NOT EXISTS (
                SELECT 1 FROM webchat.proactive_daily_budget b
                WHERE b.owner_id = e.owner_id AND b.budget_day = local_day AND b.attempts = 6
              )
            ORDER BY e.created_at, e.owner_id, e.id
            LIMIT p_limit
            FOR UPDATE OF e SKIP LOCKED
        ) due
        ORDER BY due.owner_id, due.created_at, due.id
    LOOP
        INSERT INTO webchat.proactive_daily_budget AS b (owner_id, budget_day, attempts)
        VALUES (candidate.owner_id, local_day, 1)
        ON CONFLICT ON CONSTRAINT proactive_daily_budget_pkey
        DO UPDATE SET attempts = b.attempts + 1 WHERE b.attempts < 6;
        IF FOUND THEN
            RETURN QUERY UPDATE webchat.proactive_events e
                SET status = 'claimed', claimed_until = claim_time + interval '2 minutes'
                WHERE e.owner_id = candidate.owner_id AND e.id = candidate.id
                RETURNING e.owner_id, e.id, e.claimed_until;
        END IF;
    END LOOP;
END $$;
ALTER FUNCTION webchat.claim_proactive_events(integer,bigint[]) OWNER TO CURRENT_USER;
REVOKE ALL ON FUNCTION webchat.claim_proactive_events(integer,bigint[]) FROM PUBLIC,pa_webchat;
GRANT EXECUTE ON FUNCTION webchat.claim_proactive_events(integer,bigint[]) TO pa_webchat;

-- All writers of pending actions serialize admission through the same owner row.
CREATE TABLE IF NOT EXISTS webchat.action_admission (
    owner_id bigint PRIMARY KEY CHECK (owner_id > 0 AND owner_id < 9007199254740992)
);
ALTER TABLE webchat.action_admission ENABLE ROW LEVEL SECURITY;
ALTER TABLE webchat.action_admission FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant ON webchat.action_admission;
CREATE POLICY tenant ON webchat.action_admission TO pa_webchat
    USING (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint)
    WITH CHECK (owner_id = nullif(current_setting('webchat.owner_id', true), '')::bigint);
REVOKE ALL ON webchat.action_admission FROM PUBLIC,pa_webchat;

CREATE OR REPLACE FUNCTION webchat.guard_pending_action_limit()
RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog,pg_temp AS $$
BEGIN
    IF NEW.status <> 'pending' THEN
        RETURN NEW;
    END IF;
    -- BEFORE triggers run before the action table checks the row's RLS policy.
    IF NEW.owner_id::text IS DISTINCT FROM nullif(current_setting('webchat.owner_id', true), '') THEN
        RAISE EXCEPTION 'action owner scope mismatch' USING ERRCODE = '42501';
    END IF;
    IF TG_OP = 'UPDATE' AND OLD.status = 'pending' AND OLD.owner_id = NEW.owner_id THEN
        RETURN NEW;
    END IF;
    INSERT INTO webchat.action_admission (owner_id) VALUES (NEW.owner_id)
        ON CONFLICT (owner_id) DO UPDATE SET owner_id = EXCLUDED.owner_id;
    IF (SELECT count(*) FROM webchat.actions a WHERE a.owner_id = NEW.owner_id AND a.status = 'pending') >= 50 THEN
        RAISE EXCEPTION 'pending action limit reached' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END $$;
ALTER FUNCTION webchat.guard_pending_action_limit() OWNER TO CURRENT_USER;
REVOKE ALL ON FUNCTION webchat.guard_pending_action_limit() FROM PUBLIC,pa_webchat;
DROP TRIGGER IF EXISTS guard_pending_action_limit ON webchat.actions;
CREATE TRIGGER guard_pending_action_limit BEFORE INSERT OR UPDATE OF status, owner_id
    ON webchat.actions FOR EACH ROW EXECUTE FUNCTION webchat.guard_pending_action_limit();
