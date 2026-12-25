package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"personal-agent/internal/learning"
	"personal-agent/internal/orchestrator"
	"personal-agent/internal/quiz"
	"personal-agent/internal/tools"
)

func (s *Store) ApplyWechatQuiz(ctx context.Context, owner, key string, apply func(context.Context, []byte, quiz.Repository) ([]byte, error)) ([]byte, error) {
	return s.applyWechatMessage(ctx, owner, key, nil, func(ctx context.Context, tx pgx.Tx, raw []byte) ([]byte, error) {
		return apply(ctx, raw, quizRepository{tx: tx})
	})
}

type quizRepository struct{ tx pgx.Tx }

func (q quizRepository) Issued(ctx context.Context, s learning.Scope, topic string) (int64, error) {
	var n int64
	err := q.tx.QueryRow(ctx, `SELECT count(*) FROM agent.quiz_questions WHERE session_id=$1 AND project=$2 AND ($3='' OR topic=$3)
		AND spec->>'OriginalID' IS NULL AND spec->>'RuleVersion'<>$4
		AND coalesce(spec->>'Key','') NOT LIKE 'retest-%'`, s.Owner, s.Project, topic, quiz.CapacityV1).Scan(&n)
	return n, err
}

func (q quizRepository) SaveTicket(ctx context.Context, s learning.Scope, t quiz.Ticket) error {
	_, err := q.tx.Exec(ctx, `INSERT INTO agent.quiz_questions
		(session_id,project,question_id,topic,spec,issued_at,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7)`,
		s.Owner, s.Project, t.ID, t.Topic, t.Spec, t.IssuedAt, t.ExpiresAt)
	return err
}

const latestQuizReview = `LEFT JOIN LATERAL (
	SELECT decision,reason,reviewed_at FROM agent.quiz_reviews r
	WHERE (r.session_id,r.project,r.question_id)=(a.session_id,a.project,a.question_id)
	ORDER BY revision DESC LIMIT 1
) review ON true`

func (q quizRepository) Get(ctx context.Context, s learning.Scope, id string) (quiz.Record, error) {
	return readQuizRecord(ctx, q.tx, s, id)
}

func (s *Store) QuizRecord(ctx context.Context, scope learning.Scope, id string) (quiz.Record, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return readQuizRecord(ctx, s.pool, scope, id)
}

type quizRowReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func readQuizRecord(ctx context.Context, reader quizRowReader, s learning.Scope, id string) (quiz.Record, error) {
	var result quiz.Record
	var ticket, attempt, review []byte
	err := reader.QueryRow(ctx, `SELECT to_jsonb(q),to_jsonb(a),to_jsonb(review) FROM agent.quiz_questions q
		LEFT JOIN agent.quiz_attempts a USING(session_id,project,question_id)
		`+latestQuizReview+`
		WHERE q.session_id=$1 AND q.project=$2 AND q.question_id=$3`, s.Owner, s.Project, id).Scan(&ticket, &attempt, &review)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, quiz.ErrNotFound
	}
	if err != nil {
		return result, err
	}
	if err = json.Unmarshal(ticket, &result.Ticket); err != nil {
		return result, err
	}
	if len(attempt) > 0 {
		if err = json.Unmarshal(attempt, &result.Attempt); err != nil {
			return result, err
		}
	}
	if len(review) > 0 {
		if err = json.Unmarshal(review, &result.Review); err != nil {
			return result, err
		}
	}
	return result, nil
}

func (q quizRepository) SaveAttempt(ctx context.Context, s learning.Scope, id string, a quiz.Attempt) error {
	tag, err := q.tx.Exec(ctx, `INSERT INTO agent.quiz_attempts
		(session_id,project,question_id,answer,grade,submitted_at) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`,
		s.Owner, s.Project, id, a.Answer, a.Grade, a.SubmittedAt)
	if err == nil && tag.RowsAffected() == 0 {
		return quiz.ErrAnswered
	}
	return err
}

func (q quizRepository) SaveReview(ctx context.Context, s learning.Scope, id string, r quiz.Review) error {
	_, err := q.tx.Exec(ctx, `INSERT INTO agent.quiz_reviews
		(session_id,project,question_id,decision,reason,reviewed_at) VALUES($1,$2,$3,$4,$5,$6)`, s.Owner, s.Project, id, r.Decision, r.Reason, r.ReviewedAt)
	return err
}

func (q quizRepository) History(ctx context.Context, s learning.Scope, topic string) ([]quiz.Entry, error) {
	rows, err := q.tx.Query(ctx, `SELECT a.question_id,q.topic,coalesce(review.decision,a.grade->>'status'),
		review.decision IS NOT NULL,a.submitted_at FROM agent.quiz_attempts a
		JOIN agent.quiz_questions q USING(session_id,project,question_id)
		`+latestQuizReview+`
		WHERE a.session_id=$1 AND a.project=$2 AND ($3='' OR q.topic=$3)
		ORDER BY a.submitted_at DESC,a.question_id LIMIT 5`, s.Owner, s.Project, topic)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []quiz.Entry
	for rows.Next() {
		var e quiz.Entry
		if err := rows.Scan(&e.ID, &e.Topic, &e.Decision, &e.Reviewed, &e.SubmittedAt); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

func (q quizRepository) Decisions(ctx context.Context, s learning.Scope, ids []string, at time.Time) (map[string]quiz.Judgment, error) {
	out := make(map[string]quiz.Judgment)
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.tx.Query(ctx, `SELECT a.question_id,coalesce(review.decision,a.grade->>'status'),
			q.topic, coalesce(q.spec->>'Key',''), q.spec->>'Version',
			coalesce(q.spec->>'OriginalID',''), a.submitted_at
		FROM agent.quiz_attempts a JOIN agent.quiz_questions q USING(session_id,project,question_id)
		LEFT JOIN LATERAL (
			SELECT decision FROM agent.quiz_reviews r
			WHERE (r.session_id,r.project,r.question_id)=(a.session_id,a.project,a.question_id)
			  AND r.reviewed_at <= $4 ORDER BY revision DESC LIMIT 1
		) review ON true
		WHERE a.session_id=$1 AND a.project=$2 AND a.question_id=ANY($3::text[]) AND a.submitted_at <= $4`,
		s.Owner, s.Project, ids, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var j quiz.Judgment
		if err := rows.Scan(&id, &j.Decision, &j.Topic, &j.Key, &j.Version, &j.OriginalID, &j.SubmittedAt); err != nil {
			return nil, err
		}
		out[id] = j
	}
	return out, rows.Err()
}

func (s *Store) QuizSummary(ctx context.Context, scope learning.Scope, topic string) (tools.QuizSummary, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	summary := tools.QuizSummary{Scope: scope}
	err := s.pool.QueryRow(ctx, `SELECT count(*),
		count(*) FILTER(WHERE coalesce(review.decision,a.grade->>'status')='pass'),
		count(*) FILTER(WHERE coalesce(review.decision,a.grade->>'status')='pending')
		FROM agent.quiz_attempts a JOIN agent.quiz_questions q USING(session_id,project,question_id)
		`+latestQuizReview+`
		WHERE a.session_id=$1 AND a.project=$2 AND ($3='' OR q.topic=$3)`, scope.Owner, scope.Project, topic).
		Scan(&summary.Attempts, &summary.Passed, &summary.Pending)
	return summary, err
}

// LatestStudyMistake returns scoped quiz metadata without loading an answer.
func (s *Store) LatestStudyMistake(ctx context.Context, scope learning.Scope, asOf time.Time) (orchestrator.Mistake, error) {
	var m orchestrator.Mistake
	err := s.pool.QueryRow(ctx, latestStudyAttemptsSQL+`
		SELECT question_id,topic,skill,version,decision FROM latest
		WHERE decision IN ('fail','pending')
		ORDER BY submitted_at DESC,question_id DESC LIMIT 1`, scope.Owner, scope.Project, asOf, asOf.Add(-studyWindow)).
		Scan(&m.ID, &m.Topic, &m.Key, &m.Version, &m.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return orchestrator.Mistake{}, nil
	}
	m.Scope = scope
	return m, err
}
