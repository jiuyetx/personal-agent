-- Run as the schema owner inside the dedicated personal_agent database.
BEGIN;
CREATE SCHEMA IF NOT EXISTS agent;
CREATE TABLE IF NOT EXISTS agent.sessions (
    id text PRIMARY KEY CHECK (char_length(id) BETWEEN 1 AND 100),
    revision bigint NOT NULL DEFAULT 0,
    reset_at_revision bigint NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (revision >= reset_at_revision AND reset_at_revision >= 0)
);
CREATE TABLE IF NOT EXISTS agent.turns (
    session_id text NOT NULL REFERENCES agent.sessions(id),
    revision bigint NOT NULL CHECK (revision > 0),
    question text NOT NULL,
    answer text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (session_id, revision)
);
REVOKE ALL ON DATABASE personal_agent FROM PUBLIC;
GRANT CONNECT ON DATABASE personal_agent TO personal_agent;
GRANT USAGE ON SCHEMA agent TO personal_agent;
GRANT SELECT, INSERT ON agent.sessions, agent.turns TO personal_agent;
GRANT UPDATE (revision,reset_at_revision,updated_at) ON agent.sessions TO personal_agent;
COMMIT;
