BEGIN;
CREATE OR REPLACE VIEW agent.learning_metric_events AS
SELECT session_id, project, sequence,
       data->>'kind' AS kind,
       data->'root'->>'plan_id' AS root_plan,
       data->'root'->>'step' AS root_step,
       (data->>'due_date')::date AS due_day,
       (data->>'occurred_at')::timestamptz AS occurred_at,
       (data->>'recorded_at')::timestamptz AS recorded_at
FROM agent.learning_events;
GRANT SELECT ON agent.learning_metric_events TO personal_agent;
CREATE INDEX IF NOT EXISTS learning_events_root
    ON agent.learning_events(session_id, project, (data->'root'->>'plan_id'), (data->'root'->>'step'));
ALTER TABLE agent.learning_tool_audit DROP CONSTRAINT IF EXISTS learning_tool_audit_tool_check;
ALTER TABLE agent.learning_tool_audit ADD CONSTRAINT learning_tool_audit_tool_check
    CHECK (tool IN ('learning_progress','learning_notes','learning_quizzes','learning_metrics','unknown'));
COMMIT;
