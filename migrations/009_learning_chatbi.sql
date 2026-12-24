BEGIN;
CREATE OR REPLACE VIEW agent.learning_metric_events AS
SELECT session_id, project, sequence,
       data->>'kind' AS kind,
       data->'root'->>'plan_id' AS root_plan,
       data->'root'->>'step' AS root_step,
       (data->>'due_date')::date AS due_day,
       (data->>'occurred_at')::timestamptz AS occurred_at,
       (data->>'recorded_at')::timestamptz AS recorded_at,
       coalesce(data->>'topic','') AS topic
FROM agent.learning_events;
GRANT SELECT ON agent.learning_metric_events TO personal_agent;
COMMIT;
