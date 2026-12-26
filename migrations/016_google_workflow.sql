BEGIN;
CREATE TABLE IF NOT EXISTS agent.google_workflow_events (
  owner_id text NOT NULL REFERENCES agent.google_accounts(owner_id),
  workflow_id text NOT NULL CHECK (workflow_id ~ '^[a-zA-Z0-9]{16,32}$'),
  revision bigint NOT NULL CHECK (revision > 0),
  stage text NOT NULL CHECK (stage IN ('llm','approval','api','verify','compensate','commit')),
  outcome text NOT NULL CHECK (outcome IN ('started','ok','error','invalid','uncertain','conflict')),
  phase text NOT NULL CHECK (phase IN ('generating','validated','failed','pending','calling_api','verifying','verified','compensating','compensated','completed','needs_review','closed')),
  elapsed_ms bigint NOT NULL CHECK (elapsed_ms >= 0),
  recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY (owner_id, revision)
);
CREATE INDEX IF NOT EXISTS google_workflow_recent ON agent.google_workflow_events (owner_id, recorded_at DESC);
CREATE INDEX IF NOT EXISTS google_workflow_run ON agent.google_workflow_events (owner_id, workflow_id, revision DESC);
REVOKE ALL ON agent.google_workflow_events FROM PUBLIC;
GRANT SELECT, INSERT ON agent.google_workflow_events TO personal_agent;
COMMIT;
