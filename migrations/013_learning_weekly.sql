-- Optional independent weekly projection for reconciliation with Go replay.
-- The host binds the scope and observation time for this transaction only.
BEGIN;
CREATE SCHEMA IF NOT EXISTS learning;
GRANT USAGE ON SCHEMA learning TO personal_agent;

CREATE OR REPLACE VIEW learning.weekly_progress WITH (security_barrier=true) AS
WITH params AS (
    SELECT nullif(current_setting('learning.owner',true),'') AS owner_id,
           current_setting('learning.project',true) AS project,
           nullif(current_setting('learning.as_of',true),'')::timestamptz AS observed_at
), events AS (
    SELECT e.*, p.observed_at
    FROM agent.learning_metric_events e JOIN params p
      ON e.session_id=p.owner_id AND e.project=p.project
    WHERE e.occurred_at <= p.observed_at AND e.recorded_at <= p.observed_at
), roots AS (
    SELECT session_id, project, root_plan, root_step, due_day,
           (due_day+1)::timestamp AT TIME ZONE 'Asia/Shanghai' AS deadline
    FROM events
    WHERE kind='confirmed' AND due_day < (observed_at AT TIME ZONE 'Asia/Shanghai')::date
), tasks AS (
    SELECT r.session_id, r.project, r.root_plan, r.root_step,
           date_trunc('week',r.due_day::timestamp)::date AS week_start,
           (array_agg(e.kind ORDER BY e.occurred_at DESC,e.sequence DESC)
               FILTER (WHERE e.kind IN ('completed','undone')))[1]='completed' AS done,
           (array_agg(e.kind ORDER BY e.occurred_at DESC,e.sequence DESC)
               FILTER (WHERE e.kind IN ('completed','undone') AND e.occurred_at < r.deadline))[1]='completed' AS on_time,
           max(e.occurred_at) FILTER (WHERE e.kind='completed') >= r.deadline AS late,
           count(*) FILTER (WHERE e.kind='carried') AS carries
    FROM roots r JOIN events e USING(session_id,project,root_plan,root_step)
    GROUP BY r.session_id,r.project,r.root_plan,r.root_step,r.due_day,r.deadline
)
SELECT session_id, project, week_start, count(*) AS due,
       count(*) FILTER (WHERE done) AS completed,
       count(*) FILTER (WHERE on_time) AS on_time,
       count(*) FILTER (WHERE done AND late) AS late,
       count(*) FILTER (WHERE carries>0) AS carried, sum(carries)::bigint AS carries
FROM tasks
GROUP BY session_id,project,week_start;
GRANT SELECT ON learning.weekly_progress TO personal_agent;
COMMIT;
