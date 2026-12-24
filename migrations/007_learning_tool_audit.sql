BEGIN;
CREATE TABLE IF NOT EXISTS agent.learning_tool_audit (
    session_id text NOT NULL REFERENCES agent.learning_streams(session_id),
    request_id text NOT NULL CHECK (char_length(request_id) BETWEEN 1 AND 120),
    project text NOT NULL,
    tool text NOT NULL CHECK (tool IN ('learning_progress','learning_notes','learning_quizzes','unknown')),
    access text NOT NULL CHECK (access IN ('read','suggest','write','unknown')),
    outcome text NOT NULL DEFAULT 'started'
        CHECK (outcome IN ('started','ok','denied','invalid','unavailable','failed')),
    reason text NOT NULL DEFAULT '' CHECK (char_length(reason) <= 40),
    started_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    finished_at timestamptz,
    duplicates bigint NOT NULL DEFAULT 0 CHECK (duplicates >= 0),
    PRIMARY KEY (session_id, request_id),
    CHECK ((outcome = 'started') = (finished_at IS NULL))
);
GRANT SELECT, INSERT ON agent.learning_tool_audit TO personal_agent;
GRANT UPDATE (outcome, reason, finished_at, duplicates) ON agent.learning_tool_audit TO personal_agent;
COMMIT;
