BEGIN;
ALTER TABLE agent.learning_receipts
    ADD COLUMN IF NOT EXISTS learning_project text,
    ADD COLUMN IF NOT EXISTS duplicate_count bigint NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS last_duplicate_at timestamptz;
CREATE INDEX IF NOT EXISTS learning_receipts_recent_duplicates
    ON agent.learning_receipts(session_id,learning_project,last_duplicate_at)
    WHERE last_duplicate_at IS NOT NULL;
GRANT UPDATE (duplicate_count,last_duplicate_at) ON agent.learning_receipts TO personal_agent;
COMMIT;
