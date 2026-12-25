-- Optional personal connector. No grants for the Webchat role.
BEGIN;
CREATE TABLE IF NOT EXISTS agent.google_accounts (
  owner_id text PRIMARY KEY,
  revision bigint NOT NULL CHECK (revision > 0),
  payload bytea NOT NULL
);
-- The encrypted payload includes credentials, sync checkpoints and action tickets.
CREATE TABLE IF NOT EXISTS agent.google_audit (
  owner_id text NOT NULL,
  trace_id text NOT NULL,
  stage text NOT NULL,
  elapsed_ms bigint NOT NULL CHECK (elapsed_ms >= 0),
  outcome text NOT NULL CHECK (outcome IN ('ok','error','started')),
  recorded_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS google_audit_recent ON agent.google_audit (owner_id, recorded_at DESC);
REVOKE ALL ON agent.google_accounts,agent.google_audit FROM PUBLIC;
GRANT SELECT,INSERT,UPDATE ON agent.google_accounts TO personal_agent;
GRANT SELECT,INSERT,DELETE ON agent.google_audit TO personal_agent;
COMMIT;
