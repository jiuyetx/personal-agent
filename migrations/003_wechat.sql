BEGIN;
CREATE TABLE IF NOT EXISTS agent.wechat_state (
 session_id text PRIMARY KEY,
 data jsonb NOT NULL CHECK(jsonb_typeof(data)='object'),
 updated_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT,INSERT,UPDATE ON agent.wechat_state TO personal_agent;
COMMIT;
