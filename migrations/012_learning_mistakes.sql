BEGIN;
CREATE TABLE IF NOT EXISTS agent.learning_mistakes (
    session_id text NOT NULL REFERENCES agent.learning_streams(session_id),
    project text NOT NULL,
    id text NOT NULL CHECK (id ~ '^[a-f0-9]{12}$'),
    revision integer NOT NULL CHECK (revision > 0),
    topic text NOT NULL CHECK (char_length(topic) BETWEEN 1 AND 24),
    question text NOT NULL CHECK (char_length(question) BETWEEN 1 AND 900),
    answer text NOT NULL CHECK (char_length(answer) <= 500),
    approved_at timestamptz NOT NULL,
    PRIMARY KEY (session_id, project, id)
);
GRANT SELECT, INSERT ON agent.learning_mistakes TO personal_agent;
COMMIT;
