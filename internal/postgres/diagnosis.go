package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"personal-agent/internal/diagnosis"
	"personal-agent/internal/learning"
	"personal-agent/internal/quiz"
)

// Pick the latest answer per skill before filtering failures. A passed
// retest must supersede the old failure in every coaching mode.
const studyWindow = 30 * 24 * time.Hour
const latestStudyAttemptsSQL = `WITH latest AS (
	SELECT DISTINCT ON (q.topic, regexp_replace(coalesce(nullif(q.spec->>'Key',''), a.question_id), '^retest-', ''))
		a.question_id,q.topic,coalesce(q.spec->>'Key','') AS skill,coalesce(q.spec->>'Version','') AS version,
		coalesce(review.decision,a.grade->>'status') AS decision,a.submitted_at
	FROM agent.quiz_attempts a JOIN agent.quiz_questions q USING(session_id,project,question_id)
	LEFT JOIN LATERAL (
		SELECT decision FROM agent.quiz_reviews r
		WHERE (r.session_id,r.project,r.question_id)=(a.session_id,a.project,a.question_id)
		  AND r.reviewed_at <= $3 ORDER BY revision DESC LIMIT 1
	) review ON true
	WHERE a.session_id=$1 AND a.project=$2 AND a.submitted_at > $4 AND a.submitted_at <= $3
	ORDER BY q.topic, regexp_replace(coalesce(nullif(q.spec->>'Key',''), a.question_id), '^retest-', ''),a.submitted_at DESC,a.question_id DESC
)`

// RecentStudyAttempts reads decisions as of the observation time.
func (s *Store) RecentStudyAttempts(ctx context.Context, scope learning.Scope, at time.Time) ([]diagnosis.Attempt, error) {
	var attempts []diagnosis.Attempt
	err := s.readLearning(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, latestStudyAttemptsSQL+`
			SELECT question_id,topic,skill,version,decision,submitted_at FROM latest
			ORDER BY submitted_at DESC,question_id DESC LIMIT 32`,
			scope.Owner, scope.Project, at, at.Add(-studyWindow))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a diagnosis.Attempt
			if err := rows.Scan(&a.ID, &a.Topic, &a.Key, &a.Version, &a.Decision, &a.At); err != nil {
				return err
			}
			attempts = append(attempts, a)
		}
		return rows.Err()
	})
	return attempts, err
}

// Decisions exposes only scoped grades to the read-only coach worker.
func (s *Store) Decisions(ctx context.Context, scope learning.Scope, ids []string, at time.Time) (map[string]quiz.Judgment, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var result map[string]quiz.Judgment
	err := s.readLearning(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = (quizRepository{tx: tx}).Decisions(ctx, scope, ids, at)
		return err
	})
	return result, err
}
