-- Only expose the recorded values. Pre-migration events have neither field.
BEGIN;
CREATE OR REPLACE VIEW agent.learning_metric_events AS
SELECT session_id, project, sequence,
       data->>'kind' AS kind,
       data->'root'->>'plan_id' AS root_plan,
       data->'root'->>'step' AS root_step,
       (data->>'due_date')::date AS due_day,
       (data->>'occurred_at')::timestamptz AS occurred_at,
       (data->>'recorded_at')::timestamptz AS recorded_at,
       coalesce(data->>'topic','') AS topic,
       nullif((data->>'planned_minutes')::integer,0) AS planned_minutes,
       nullif((data->>'actual_minutes')::integer,0) AS actual_minutes
FROM agent.learning_events;
GRANT SELECT ON agent.learning_metric_events TO personal_agent;

-- Keep the 013 columns and grants in place. Append the two sums and their
-- known-value counts to distinguish an empty sample from zero minutes.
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
    SELECT session_id, project, root_plan, root_step, due_day, planned_minutes,
           (due_day+1)::timestamp AT TIME ZONE 'Asia/Shanghai' AS deadline
    FROM events
    WHERE kind='confirmed' AND due_day < (observed_at AT TIME ZONE 'Asia/Shanghai')::date
), tasks AS (
    SELECT r.session_id, r.project, r.root_plan, r.root_step, r.planned_minutes,
           date_trunc('week',r.due_day::timestamp)::date AS week_start,
           (array_agg(e.kind ORDER BY e.occurred_at DESC,e.sequence DESC)
               FILTER (WHERE e.kind IN ('completed','undone')))[1]='completed' AS done,
           (array_agg(e.actual_minutes ORDER BY e.occurred_at DESC,e.sequence DESC)
               FILTER (WHERE e.kind IN ('completed','undone')))[1] AS actual_minutes,
           (array_agg(e.kind ORDER BY e.occurred_at DESC,e.sequence DESC)
               FILTER (WHERE e.kind IN ('completed','undone') AND e.occurred_at < r.deadline))[1]='completed' AS on_time,
           max(e.occurred_at) FILTER (WHERE e.kind='completed') >= r.deadline AS late,
           count(*) FILTER (WHERE e.kind='carried') AS carries
    FROM roots r JOIN events e USING(session_id,project,root_plan,root_step)
    GROUP BY r.session_id,r.project,r.root_plan,r.root_step,r.due_day,r.deadline,r.planned_minutes
)
SELECT session_id, project, week_start, count(*) AS due,
       count(*) FILTER (WHERE done) AS completed,
       count(*) FILTER (WHERE on_time) AS on_time,
       count(*) FILTER (WHERE done AND late) AS late,
       count(*) FILTER (WHERE carries>0) AS carried, sum(carries)::bigint AS carries,
       coalesce(sum(planned_minutes),0) AS planned_minutes, count(planned_minutes) AS planned_count,
       coalesce(sum(actual_minutes) FILTER (WHERE done),0) AS actual_minutes,
       count(actual_minutes) FILTER (WHERE done) AS timed_count
FROM tasks
GROUP BY session_id,project,week_start;
COMMIT;
