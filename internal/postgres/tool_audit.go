package postgres

import (
	"context"
	"fmt"

	"personal-agent/internal/tools"
)

func (s *Store) ClaimLearningTool(ctx context.Context, e tools.Entry) (bool, error) {
	var first bool
	err := s.pool.QueryRow(ctx, `INSERT INTO agent.learning_tool_audit AS a
		(session_id, request_id, project, tool, access) VALUES($1,$2,$3,$4,$5)
		ON CONFLICT (session_id, request_id) DO UPDATE SET duplicates = a.duplicates + 1
		RETURNING duplicates = 0`, e.Scope.Owner, e.RequestID, e.Scope.Project, e.Tool, e.Access).Scan(&first)
	return first, err
}

func (s *Store) FinishLearningTool(ctx context.Context, e tools.Entry, result tools.Outcome, reason string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE agent.learning_tool_audit
		SET outcome=$3, reason=$4, finished_at=clock_timestamp()
		WHERE session_id=$1 AND request_id=$2 AND outcome='started'`, e.Scope.Owner, e.RequestID, result, reason)
	if err == nil && tag.RowsAffected() != 1 {
		return fmt.Errorf("未找到待完成的学习工具审计记录")
	}
	return err
}
