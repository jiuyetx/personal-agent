package postgres

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"personal-agent/internal/google"
)

// GoogleWorkflowHealth aggregates fixed labels and timings for one personal
// account. Start events and intentional workflow waits do not skew latency.
func (s *Store) GoogleWorkflowHealth(ctx context.Context, owner string) ([]google.StageHealth, error) {
	rows, err := s.pool.Query(ctx, `
 SELECT stage, count(*), count(*) FILTER (WHERE outcome <> 'ok'),
        (percentile_disc(0.95) WITHIN GROUP (ORDER BY elapsed_ms))::bigint
 FROM agent.google_workflow_events
 WHERE owner_id=$1 AND recorded_at > now()-interval '24 hours' AND outcome <> 'started'
 GROUP BY stage ORDER BY stage`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var stats []google.StageHealth
	for rows.Next() {
		var h google.StageHealth
		if err := rows.Scan(&h.Stage, &h.Count, &h.Errors, &h.P95MS); err != nil {
			return nil, err
		}
		stats = append(stats, h)
	}
	return stats, rows.Err()
}

// GoogleWorkflowTrace reads one authorized workflow's fixed labels in order.
func (s *Store) GoogleWorkflowTrace(ctx context.Context, owner, id string) (string, error) {
	rows, err := s.pool.Query(ctx, `
 SELECT stage,outcome,phase,elapsed_ms FROM agent.google_workflow_events
 WHERE owner_id=$1 AND workflow_id=$2 ORDER BY revision DESC LIMIT 40`, owner, id)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var stage, outcome, phase string
		var elapsed int64
		if err := rows.Scan(&stage, &outcome, &phase, &elapsed); err != nil {
			return "", err
		}
		lines = append(lines, fmt.Sprintf("%s · %s · %s · %d ms", stage, outcome, phase, elapsed))
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "该审批尚无工作流记录。", nil
	}
	slices.Reverse(lines)
	return "Google 工作流 Trace · 最近 40 个事件\n" + strings.Join(lines, "\n"), nil
}
