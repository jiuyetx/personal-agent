-- personal_agent only. No backfill of previous conversations.
BEGIN;
CREATE TABLE IF NOT EXISTS agent.memories (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind text NOT NULL CHECK (kind IN ('偏好','事实','决策')),
    scope text NOT NULL,
    topic text NOT NULL,
    content text NOT NULL,
    status text NOT NULL CHECK (status IN ('active','pending','replaced','forgotten')),
    source text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz,
    CHECK (kind <> '决策' OR scope <> 'global')
);
CREATE UNIQUE INDEX IF NOT EXISTS one_memory_per_topic
    ON agent.memories(scope,kind,topic,status) WHERE status IN ('active','pending');
CREATE TABLE IF NOT EXISTS agent.memory_jobs (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    session_id text NOT NULL,
    revision bigint NOT NULL,
    project text NOT NULL,
    processed_at timestamptz,
    FOREIGN KEY(session_id,revision) REFERENCES agent.turns(session_id,revision),
    UNIQUE(session_id,revision)
);
CREATE INDEX IF NOT EXISTS unprocessed_memory_jobs ON agent.memory_jobs(id) WHERE processed_at IS NULL;
CREATE TABLE IF NOT EXISTS agent.memory_imports (
    fingerprint text PRIMARY KEY,
    imported_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT,INSERT ON agent.memories,agent.memory_jobs,agent.memory_imports TO personal_agent;
GRANT UPDATE(status,content,topic) ON agent.memories TO personal_agent;
GRANT UPDATE(processed_at) ON agent.memory_jobs TO personal_agent;
COMMIT;
