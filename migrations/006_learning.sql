BEGIN;
CREATE TABLE IF NOT EXISTS agent.learning_streams (
    session_id text PRIMARY KEY REFERENCES agent.wechat_state(session_id),
    captured_at timestamptz NOT NULL
);
CREATE TABLE IF NOT EXISTS agent.learning_receipts (
    session_id text NOT NULL REFERENCES agent.learning_streams(session_id),
    message_key text NOT NULL,
    PRIMARY KEY (session_id, message_key)
);
CREATE TABLE IF NOT EXISTS agent.learning_events (
    sequence bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    session_id text NOT NULL REFERENCES agent.learning_streams(session_id),
    project text NOT NULL,
    event_id text NOT NULL,
    arrival_plan text,
    arrival_step integer CHECK (arrival_step > 0),
    data jsonb NOT NULL CHECK (jsonb_typeof(data)='object'),
    CHECK ((arrival_plan IS NULL) = (arrival_step IS NULL)),
    UNIQUE (session_id, event_id),
    UNIQUE (session_id, project, arrival_plan, arrival_step)
);
CREATE INDEX IF NOT EXISTS learning_events_scope
    ON agent.learning_events(session_id, project, sequence);
CREATE OR REPLACE VIEW agent.learning_report_events AS
    SELECT session_id, project, sequence, data FROM agent.learning_events;
GRANT SELECT, INSERT ON agent.learning_streams, agent.learning_receipts, agent.learning_events TO personal_agent;
GRANT SELECT ON agent.learning_report_events TO personal_agent;
COMMIT;
