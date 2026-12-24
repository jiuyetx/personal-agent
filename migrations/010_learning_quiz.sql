BEGIN;
CREATE TABLE IF NOT EXISTS agent.quiz_questions (
    session_id text NOT NULL REFERENCES agent.learning_streams(session_id),
    project text NOT NULL,
    question_id text NOT NULL CHECK (question_id ~ '^[0-9a-f]{12}$'),
    topic text NOT NULL CHECK (topic IN ('go','java','postgres','rag')),
    spec jsonb NOT NULL CHECK (
        jsonb_typeof(spec)='object' AND coalesce(spec->>'Version','') <> ''
        AND coalesce(spec->>'RuleVersion','') <> ''
    ),
    issued_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > issued_at),
    PRIMARY KEY(session_id, project, question_id)
);
CREATE INDEX IF NOT EXISTS quiz_questions_topic ON agent.quiz_questions(session_id,project,topic);
CREATE TABLE IF NOT EXISTS agent.quiz_attempts (
    session_id text NOT NULL,
    project text NOT NULL,
    question_id text NOT NULL,
    answer text NOT NULL CHECK (char_length(answer) BETWEEN 1 AND 3000),
    grade jsonb NOT NULL CHECK (
        jsonb_typeof(grade)='object' AND coalesce(grade->>'rule_version','') <> ''
        AND coalesce(grade->>'status','') IN ('pass','fail','pending')
    ),
    submitted_at timestamptz NOT NULL,
    PRIMARY KEY(session_id,project,question_id),
    FOREIGN KEY(session_id,project,question_id) REFERENCES agent.quiz_questions(session_id,project,question_id)
);
CREATE INDEX IF NOT EXISTS quiz_attempts_recent ON agent.quiz_attempts(session_id,project,submitted_at DESC,question_id);
CREATE TABLE IF NOT EXISTS agent.quiz_reviews (
    revision bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    session_id text NOT NULL,
    project text NOT NULL,
    question_id text NOT NULL,
    decision text NOT NULL CHECK (decision IN ('pass','fail')),
    reason text NOT NULL CHECK (char_length(reason) BETWEEN 1 AND 500),
    reviewed_at timestamptz NOT NULL,
    FOREIGN KEY(session_id,project,question_id) REFERENCES agent.quiz_attempts(session_id,project,question_id)
);
CREATE INDEX IF NOT EXISTS quiz_reviews_latest ON agent.quiz_reviews(session_id,project,question_id,revision DESC);
GRANT SELECT,INSERT ON agent.quiz_questions,agent.quiz_attempts,agent.quiz_reviews TO personal_agent;
COMMIT;
