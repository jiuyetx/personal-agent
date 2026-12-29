DO $$
BEGIN
    IF current_database() !~ '^pa_webchat(_[a-z0-9]+)?$'
       OR to_regnamespace('agent') IS NOT NULL
       OR current_user = 'pa_webchat'
       OR pg_has_role('pa_webchat', current_user, 'MEMBER') THEN
        RAISE EXCEPTION 'expected isolated webchat database and separate owner';
    END IF;
END $$;

ALTER TABLE webchat.workflows DROP CONSTRAINT IF EXISTS workflows_kind_check;
ALTER TABLE webchat.workflows ADD CONSTRAINT workflows_kind_check
    CHECK (kind IN ('web_brief','inbox_agenda','goal_review','personal_task'));

CREATE TABLE IF NOT EXISTS webchat.followup_settings (
    owner_id bigint PRIMARY KEY CHECK (owner_id > 0),
    gmail text NOT NULL DEFAULT '' CHECK (gmail = '' OR gmail ~ '^[0-9a-f]{32}$'),
    calendar text NOT NULL DEFAULT '' CHECK (calendar = '' OR calendar ~ '^[0-9a-f]{32}$'),
    quiet_start integer NOT NULL DEFAULT -1 CHECK (quiet_start BETWEEN -1 AND 1439),
    quiet_end integer NOT NULL DEFAULT -1 CHECK (quiet_end BETWEEN -1 AND 1439),
    next_scan timestamptz NOT NULL DEFAULT now(),
    changed_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS followup_settings_due ON webchat.followup_settings(next_scan,owner_id);

CREATE TABLE IF NOT EXISTS webchat.agent_events (
    owner_id bigint NOT NULL CHECK (owner_id > 0),
    id text NOT NULL CHECK (id ~ '^[0-9a-f]{32}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    visible boolean NOT NULL,
    payload bytea NOT NULL CHECK (octet_length(payload) <= 16384),
    selected integer NOT NULL DEFAULT 0 CHECK (selected BETWEEN -1 AND 4),
    PRIMARY KEY (owner_id,id)
);
CREATE INDEX IF NOT EXISTS agent_events_timeline ON webchat.agent_events(owner_id,created_at DESC,id DESC) WHERE visible;

CREATE TABLE IF NOT EXISTS webchat.push_devices (
    owner_id bigint NOT NULL CHECK (owner_id > 0),
    id text PRIMARY KEY CHECK (id ~ '^[0-9a-f]{32}$'),
    session_digest text NOT NULL,
    mode text NOT NULL CHECK (mode IN ('sandbox','production')),
    payload bytea NOT NULL CHECK (octet_length(payload) <= 256),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (owner_id,id)
);
CREATE INDEX IF NOT EXISTS push_devices_owner ON webchat.push_devices(owner_id,updated_at DESC);

CREATE TABLE IF NOT EXISTS webchat.push_queue (
    owner_id bigint NOT NULL CHECK (owner_id > 0),
    event_id text NOT NULL,
    device_id text NOT NULL,
    next_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL DEFAULT (now() + interval '24 hours'),
    lease text NOT NULL DEFAULT '',
    attempts integer NOT NULL DEFAULT 0,
    PRIMARY KEY (owner_id,event_id,device_id),
    FOREIGN KEY (owner_id,event_id) REFERENCES webchat.agent_events(owner_id,id) ON DELETE CASCADE,
    FOREIGN KEY (owner_id,device_id) REFERENCES webchat.push_devices(owner_id,id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS push_queue_due ON webchat.push_queue(next_at);

DO $$
DECLARE tbl text;
BEGIN
    FOREACH tbl IN ARRAY ARRAY['followup_settings','agent_events','push_devices','push_queue'] LOOP
        EXECUTE format('ALTER TABLE webchat.%I ENABLE ROW LEVEL SECURITY',tbl);
        EXECUTE format('ALTER TABLE webchat.%I FORCE ROW LEVEL SECURITY',tbl);
        EXECUTE format('DROP POLICY IF EXISTS tenant ON webchat.%I',tbl);
        EXECUTE format('CREATE POLICY tenant ON webchat.%I TO pa_webchat
            USING (owner_id = nullif(current_setting(''webchat.owner_id'',true),'''')::bigint)
            WITH CHECK (owner_id = nullif(current_setting(''webchat.owner_id'',true),'''')::bigint)',tbl);
    END LOOP;
END $$;
GRANT SELECT, INSERT, UPDATE ON webchat.followup_settings TO pa_webchat;
GRANT SELECT, INSERT, UPDATE(selected) ON webchat.agent_events TO pa_webchat;
GRANT SELECT, DELETE ON webchat.push_devices TO pa_webchat;
GRANT SELECT, INSERT, UPDATE, DELETE ON webchat.push_queue TO pa_webchat;

INSERT INTO webchat.followup_settings(owner_id)
SELECT DISTINCT owner_id FROM webchat.goals WHERE status='active' ON CONFLICT DO NOTHING;

CREATE OR REPLACE FUNCTION webchat.due_followups()
RETURNS TABLE(owner_id bigint)
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT f.owner_id FROM webchat.followup_settings f WHERE f.next_scan <= statement_timestamp()
    ORDER BY f.next_scan,f.owner_id LIMIT 12
$$;

CREATE OR REPLACE FUNCTION webchat.due_pushes()
RETURNS TABLE(owner_id bigint,event_id text,device_id text)
LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
    SELECT q.owner_id,q.event_id,q.device_id FROM webchat.push_queue q
    WHERE q.next_at <= statement_timestamp() ORDER BY q.next_at LIMIT 24
$$;

-- The stable identifier is derived from the device token supplied by the app.
-- Moving a registration removes pending notifications for its previous account.
CREATE OR REPLACE FUNCTION webchat.register_push_device(device text, digest text, environment text, sealed bytea)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp AS $$
DECLARE owner bigint := nullif(current_setting('webchat.owner_id',true),'')::bigint;
BEGIN
    IF owner IS NULL OR owner <= 0 THEN RAISE EXCEPTION 'missing owner'; END IF;
    PERFORM 1 FROM webchat.sessions s WHERE s.owner_id=owner AND s.token_digest=digest
        AND s.expires_at>statement_timestamp() FOR KEY SHARE;
    IF NOT FOUND THEN RAISE EXCEPTION 'inactive push session'; END IF;
    PERFORM pg_advisory_xact_lock(hashtextextended(device,0));
    DELETE FROM webchat.push_devices WHERE id=device AND owner_id<>owner;
    INSERT INTO webchat.push_devices(owner_id,id,session_digest,mode,payload)
    VALUES(owner,device,digest,environment,sealed)
    ON CONFLICT (id) DO UPDATE SET session_digest=excluded.session_digest,mode=excluded.mode,
        payload=excluded.payload,updated_at=now();
    DELETE FROM webchat.push_devices WHERE owner_id=owner AND id IN (
        SELECT id FROM webchat.push_devices WHERE owner_id=owner ORDER BY updated_at DESC,id OFFSET 6);
END
$$;

REVOKE ALL ON FUNCTION webchat.due_followups(),webchat.due_pushes(),webchat.register_push_device(text,text,text,bytea) FROM PUBLIC,pa_webchat;
GRANT EXECUTE ON FUNCTION webchat.due_followups(),webchat.due_pushes(),webchat.register_push_device(text,text,text,bytea) TO pa_webchat;
