package quiz

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"personal-agent/internal/learning"
)

type Repository interface {
	Issued(context.Context, learning.Scope, string) (int64, error)
	SaveTicket(context.Context, learning.Scope, Ticket) error
	Get(context.Context, learning.Scope, string) (Record, error)
	SaveAttempt(context.Context, learning.Scope, string, Attempt) error
	SaveReview(context.Context, learning.Scope, string, Review) error
	History(context.Context, learning.Scope, string) ([]Entry, error)
	Decisions(context.Context, learning.Scope, []string, time.Time) (map[string]Judgment, error)
}

type Service struct {
	Repository Repository
	Grader     Grader
	// OnGrade runs after a successful insert in the caller's transaction.
	// Only the question ID, decision and original submission time are shared.
	OnGrade func(string, Decision, time.Time)
}

var idPattern = regexp.MustCompile(`^[0-9a-f]{12}$`)

func ValidID(id string) bool { return idPattern.MatchString(id) }

const help = "用法 /quiz [go|java|postgres|rag]、/quiz code go、/answer 题号 答案、/quiz review 题号、/quiz correct 题号 pass|fail 理由、/quiz history [考点]。"

func (s Service) Execute(ctx context.Context, scope learning.Scope, line string, at time.Time) (string, error) {
	parts := strings.Fields(line)
	if len(parts) == 0 {
		return help, nil
	}
	if parts[0] == "/answer" {
		id, answer := split(rest(line))
		if !ValidID(id) || len([]rune(answer)) < 1 || len([]rune(answer)) > 3000 || strings.ContainsRune(answer, 0) {
			return "用法 /answer 题号 答案（最多 3000 字）。", nil
		}
		return s.answer(ctx, scope, id, answer, at)
	}
	if parts[0] != "/quiz" {
		return help, nil
	}
	cmd, tail := split(rest(line))
	switch cmd {
	case "code":
		if topic, ok := NormalizeTopic(tail); !ok || topic != "go" {
			return "用法 /quiz code go，领取 Go 条件表达式题。", nil
		}
		t, err := s.Issue(ctx, scope, capacityQuestion, at, at.Add(24*time.Hour))
		if err != nil {
			return "", err
		}
		return t.Display(), nil
	case "history":
		topic, ok := NormalizeTopic(tail)
		if !ok {
			return help, nil
		}
		return s.history(ctx, scope, topic)
	case "review", "correct":
		id, args := split(tail)
		if !ValidID(id) {
			return help, nil
		}
		r, err := s.Repository.Get(ctx, scope, id)
		if errors.Is(err, ErrNotFound) {
			return ErrNotFound.Error() + "。", nil
		}
		if err != nil {
			return "", err
		}
		if cmd == "review" {
			if args != "" {
				return help, nil
			}
			return r.Feedback(true), nil
		}
		v, reason := split(args)
		decision := Decision(v)
		if (decision != Pass && decision != Fail) || len([]rune(reason)) < 1 || len([]rune(reason)) > 500 || strings.ContainsRune(reason, 0) {
			return help, nil
		}
		if r.Attempt == nil {
			return "请先提交答卷，再进行复核纠错。", nil
		}
		review := Review{Decision: decision, Reason: reason, ReviewedAt: at}
		if err := s.Repository.SaveReview(ctx, scope, id, review); err != nil {
			return "", err
		}
		r.Review = &review
		if s.OnGrade != nil {
			s.OnGrade(id, decision, r.Attempt.SubmittedAt)
		}
		return r.Feedback(false), nil
	default:
		topic, ok := NormalizeTopic(rest(line))
		if !ok {
			return "暂未收录该考点。可用 go、java、postgres、rag，或直接发送 /quiz。", nil
		}
		count, err := s.Repository.Issued(ctx, scope, topic)
		if err != nil {
			return "", err
		}
		q, ok := Pick(topic, count)
		if !ok {
			return help, nil
		}
		t, err := s.Issue(ctx, scope, q, at, at.Add(24*time.Hour))
		if err != nil {
			return "", err
		}
		return t.Display(), nil
	}
}

func (s Service) Issue(ctx context.Context, scope learning.Scope, q Question, at, expires time.Time) (Ticket, error) {
	var id [6]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Ticket{}, err
	}
	t := Ticket{ID: hex.EncodeToString(id[:]), Topic: q.Topic, Spec: q, IssuedAt: at, ExpiresAt: expires}
	return t, s.Repository.SaveTicket(ctx, scope, t)
}

func split(text string) (string, string) {
	text = strings.TrimSpace(text)
	i := strings.IndexAny(text, " \t\r\n")
	if i < 0 {
		return text, ""
	}
	return text[:i], strings.TrimSpace(text[i:])
}

func rest(line string) string { _, tail := split(line); return tail }

func (s Service) answer(ctx context.Context, scope learning.Scope, id, answer string, at time.Time) (string, error) {
	r, err := s.Repository.Get(ctx, scope, id)
	if errors.Is(err, ErrNotFound) {
		return ErrNotFound.Error() + "。", nil
	}
	if err != nil {
		return "", err
	}
	if r.Attempt != nil {
		return "该题已提交。可发 /quiz review " + id + " 查看结果。", nil
	}
	if at.Before(r.IssuedAt) {
		return "该题尚未开放，请核对领题时间。", nil
	}
	if !at.Before(r.ExpiresAt) {
		return "该题已过期。请用 /quiz 领取新题。", nil
	}
	g, err := s.Grader.Score(r.Spec, answer)
	if errors.Is(err, ErrRule) {
		return ErrRule.Error() + "，请领取新题。", nil
	}
	if err != nil {
		return "", err
	}
	a := Attempt{Answer: answer, Grade: g, SubmittedAt: at}
	if err := s.Repository.SaveAttempt(ctx, scope, id, a); err != nil {
		if errors.Is(err, ErrAnswered) {
			return ErrAnswered.Error() + "。", nil
		}
		return "", err
	}
	r.Attempt = &a
	if s.OnGrade != nil {
		s.OnGrade(id, g.Status, at)
	}
	return r.Feedback(false), nil
}

func (s Service) history(ctx context.Context, scope learning.Scope, topic string) (string, error) {
	items, err := s.Repository.History(ctx, scope, topic)
	if err != nil {
		return "", err
	}
	if len(items) == 0 {
		return "当前项目暂无该范围的已提交答卷。", nil
	}
	var b strings.Builder
	fmt.Fprintln(&b, "当前项目最近 5 份答卷")
	for _, r := range items {
		review := ""
		if r.Reviewed {
			review = " · 已复核"
		}
		fmt.Fprintf(&b, "%s · %s · %s%s\n", r.ID, r.Topic, Status(r.Decision), review)
	}
	return strings.TrimSpace(b.String()), nil
}
