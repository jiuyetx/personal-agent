package analytics

import (
	"time"

	"personal-agent/internal/learning"
)

// Compile binds the authenticated scope, dates and observation time. The
// statement is fixed, so no question text can become a SQL identifier.
func Compile(scope learning.Scope, q Query, asOf time.Time) (string, []any, error) {
	if q.Topic != "" || q.Group != "" || q.validate() != nil || scope.Owner == "" || asOf.IsZero() {
		return "", nil, ErrQuery
	}
	return aggregateSQL, []any{scope.Owner, scope.Project, q.Start, q.End, asOf}, nil
}

func CompileTable(scope learning.Scope, q Query, asOf time.Time) (string, []any, error) {
	if q.validate() != nil || scope.Owner == "" || asOf.IsZero() {
		return "", nil, ErrQuery
	}
	return tableSQL, []any{scope.Owner, scope.Project, q.Start, q.End, asOf, q.Topic, string(q.Group), TableLimit + 1}, nil
}

const rootFacts = `
WITH scoped AS NOT MATERIALIZED (
    SELECT sequence, kind, root_plan, root_step, due_day, occurred_at, topic
    FROM agent.learning_metric_events
    WHERE session_id=$1 AND project=$2 AND occurred_at <= $5 AND recorded_at <= $5
),
roots AS (
    SELECT root_plan, root_step, due_day, topic, (due_day+1)::timestamp AT TIME ZONE 'Asia/Shanghai' AS deadline
    FROM scoped
    WHERE kind='confirmed' AND due_day >= $3::text::date AND due_day < $4::text::date
      AND (due_day+1)::timestamp AT TIME ZONE 'Asia/Shanghai' <= $5
), facts AS (
SELECT roots.root_plan, roots.root_step, roots.due_day, roots.topic,
       history.current_kind='completed' AS completed,
       history.deadline_kind='completed' AS on_time,
       history.current_kind='completed' AND history.status_at >= roots.deadline AS late,
       history.carries
FROM roots
CROSS JOIN LATERAL (
   SELECT
      (array_agg(kind ORDER BY occurred_at DESC, sequence DESC)
           FILTER (WHERE kind IN ('completed','undone')))[1] AS current_kind,
      (array_agg(kind ORDER BY occurred_at DESC, sequence DESC)
           FILTER (WHERE kind IN ('completed','undone') AND occurred_at < roots.deadline))[1] AS deadline_kind,
      (array_agg(occurred_at ORDER BY occurred_at DESC, sequence DESC)
           FILTER (WHERE kind IN ('completed','undone')))[1] AS status_at,
      count(*) FILTER (WHERE kind='carried') AS carries
   FROM scoped
   WHERE root_plan=roots.root_plan AND root_step=roots.root_step AND kind IN ('completed','undone','carried')
) AS history)`

const countColumns = `count(*),
       count(*) FILTER (WHERE completed),
       count(*) FILTER (WHERE on_time),
       count(*) FILTER (WHERE late),
       count(*) FILTER (WHERE carries>0),
       coalesce(sum(carries),0)::bigint`

const aggregateSQL = rootFacts + `
SELECT ` + countColumns + ` FROM facts`

const tableSQL = rootFacts + `
SELECT CASE $7::text
    WHEN 'topic' THEN coalesce(nullif(topic,''),'未标注')
    WHEN 'day' THEN to_char(due_day,'YYYY-MM-DD')
    WHEN 'week' THEN to_char(date_trunc('week',due_day::timestamp),'YYYY-MM-DD')
    WHEN 'task' THEN root_plan || '/' || root_step
    ELSE '汇总'
  END AS label, ` + countColumns + `
FROM facts
WHERE $6::text='' OR coalesce(nullif(topic,''),'未标注')=$6
GROUP BY label
ORDER BY label
LIMIT $8`
