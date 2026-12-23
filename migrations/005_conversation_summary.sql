BEGIN;
CREATE TABLE IF NOT EXISTS agent.conversation_summaries (
    session_id text PRIMARY KEY REFERENCES agent.sessions(id),
    reset_revision bigint NOT NULL CHECK (reset_revision >= 0),
    through_revision bigint NOT NULL CHECK (through_revision > reset_revision),
    content text NOT NULL CHECK (char_length(content) <= 900)
);
GRANT SELECT, INSERT, UPDATE, DELETE ON agent.conversation_summaries TO personal_agent;
COMMIT;
