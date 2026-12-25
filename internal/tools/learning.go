// Package tools governs read tools offered by the learning coach.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"personal-agent/internal/analytics"
	"personal-agent/internal/dataops"
	"personal-agent/internal/knowledge"
	"personal-agent/internal/learning"
	"personal-agent/internal/quiz"
)

const (
	Progress = "learning_progress"
	Notes    = "learning_notes"
	Quizzes  = "learning_quizzes"
	Metrics  = "learning_metrics"
)

type Access string

const (
	Read    Access = "read"
	Suggest Access = "suggest"
	Write   Access = "write"
)

type Outcome string

const (
	Started     Outcome = "started"
	OK          Outcome = "ok"
	Denied      Outcome = "denied"
	Invalid     Outcome = "invalid"
	Unavailable Outcome = "unavailable"
	Failed      Outcome = "failed"
)

type Call struct {
	Tool      string
	Access    Access
	Arguments []byte
}

// Entry contains only server-assigned metadata. It never holds query arguments,
// answers, note excerpts, or raw provider errors.
type Entry struct {
	Scope     learning.Scope
	RequestID string
	Tool      string
	Access    Access
}

type Audit interface {
	// ClaimLearningTool returns false for a repeated request and records the duplicate.
	ClaimLearningTool(context.Context, Entry) (bool, error)
	FinishLearningTool(context.Context, Entry, Outcome, string) error
}

type ProgressReader interface {
	LearningReport(context.Context, learning.Scope, time.Time, time.Time) (learning.Report, error)
}

type MetricsReader interface {
	LearningTable(context.Context, learning.Scope, analytics.Query, time.Time) (analytics.Table, error)
}

type NoteReader interface {
	SearchProjectAt(query, project string, limit int, at time.Time) ([]knowledge.Hit, []knowledge.Revision, error)
}

type QuizSummary struct {
	Scope                     learning.Scope
	Attempts, Passed, Pending int
}

type QuizReader interface {
	QuizSummary(context.Context, learning.Scope, string) (QuizSummary, error)
}

type Result struct {
	Outcome   Outcome
	Text      string
	Duplicate bool
	Query     *analytics.Query
	Sources   []knowledge.Revision
}

type handler func(context.Context, learning.Scope, []byte, time.Time, *analytics.Conversation) (Result, string)

type Registry struct {
	owner    string
	audit    Audit
	handlers map[string]handler
}

var ErrAudit = errors.New("学习工具审计暂不可用")

func NewLearning(owner string, audit Audit, progress ProgressReader, notes NoteReader, quizzes QuizReader, metrics MetricsReader) *Registry {
	return &Registry{owner: owner, audit: audit, handlers: map[string]handler{
		Progress: progressTool(progress),
		Notes:    notesTool(notes),
		Quizzes:  quizTool(quizzes),
		Metrics:  metricsTool(metrics),
	}}
}

// Invoke requires a scope and request ID assigned by the authenticated host.
// The model or user arguments can select a tool and supply query fields only.
func (r *Registry) Invoke(ctx context.Context, scope learning.Scope, requestID string, call Call, at time.Time) (Result, error) {
	return r.InvokeWithLearningContext(ctx, scope, requestID, call, at, nil)
}

// InvokeWithLearningContext accepts the host's last successful query. Tool
// arguments cannot provide or replace the saved scope.
func (r *Registry) InvokeWithLearningContext(ctx context.Context, scope learning.Scope, requestID string, call Call, at time.Time, previous *analytics.Conversation) (Result, error) {
	if r.owner == "" || requestID == "" {
		return Result{Outcome: Denied, Text: "学习工具需要已验证的会话。"}, nil
	}
	action, known := r.handlers[call.Tool]
	tool := call.Tool
	if !known {
		tool = "unknown"
	}
	access := call.Access
	if access != Read && access != Suggest && access != Write {
		access = "unknown"
	}
	trusted := scope.Owner == r.owner
	entry := Entry{Scope: learning.Scope{Owner: r.owner}, RequestID: requestID, Tool: tool, Access: access}
	if trusted {
		entry.Scope.Project = scope.Project
	}
	if r.audit == nil {
		return Result{}, ErrAudit
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	claimed, err := r.audit.ClaimLearningTool(ctx, entry)
	if err != nil {
		return Result{}, ErrAudit
	}
	if !claimed {
		return Result{Duplicate: true}, nil
	}

	var result Result
	var reason string
	switch {
	case !trusted:
		result, reason = Result{Outcome: Denied, Text: "无权查询该学习空间。"}, "identity"
	case !known:
		result, reason = Result{Outcome: Denied, Text: "该学习工具未注册。可用 week、notes、quiz、ask。"}, "unknown_tool"
	case access != Read:
		result, reason = Result{Outcome: Denied, Text: "学习工具只允许查询。"}, "access"
	default:
		result, reason = action(ctx, scope, call.Arguments, at, previous)
	}
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	if err := r.audit.FinishLearningTool(finish, entry, result.Outcome, reason); err != nil {
		return Result{}, ErrAudit
	}
	return result, nil
}

// arguments accepts an object containing zero or one named string. Reject
// repeated keys as well as unknown fields, nulls and trailing values.
func argument(raw []byte, key string) (string, bool) {
	if len(raw) > 2048 {
		return "", false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return "", false
	}
	var value string
	if d.More() {
		field, err := d.Token()
		if err != nil || field != key {
			return "", false
		}
		var v *string
		if d.Decode(&v) != nil || v == nil || d.More() {
			return "", false
		}
		value = strings.TrimSpace(*v)
		if strings.ContainsFunc(value, unicode.IsControl) || len([]rune(value)) > 128 {
			return "", false
		}
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return "", false
	}
	_, err = d.Token()
	return value, err == io.EOF
}

func progressTool(reader ProgressReader) handler {
	return func(ctx context.Context, scope learning.Scope, raw []byte, at time.Time, _ *analytics.Conversation) (Result, string) {
		day, ok := argument(raw, "date")
		week := at
		if day != "" && ok {
			var err error
			week, err = time.Parse(time.DateOnly, day)
			ok = err == nil
		}
		if !ok {
			return Result{Outcome: Invalid, Text: "用法 /learn week [YYYY-MM-DD]。"}, "arguments"
		}
		if reader == nil {
			return Result{Outcome: Unavailable, Text: "学习进度仓储尚未接入。"}, "backend_unavailable"
		}
		r, err := reader.LearningReport(ctx, scope, week, at)
		if errors.Is(err, dataops.ErrIncomplete) {
			return Result{Outcome: Unavailable, Text: dataops.ErrIncomplete.Error() + "。可发 /dataops 查看水位。"}, "data_quality"
		}
		if err != nil {
			return Result{Outcome: Failed, Text: "学习周报暂时无法查询，请稍后重试。"}, "backend_error"
		}
		if r.Scope != scope {
			return Result{Outcome: Denied, Text: "学习进度来源超出授权范围。"}, "result_scope"
		}
		return Result{Outcome: OK, Text: r.String()}, "success"
	}
}

func notesTool(reader NoteReader) handler {
	return func(ctx context.Context, scope learning.Scope, raw []byte, at time.Time, _ *analytics.Conversation) (Result, string) {
		query, ok := argument(raw, "query")
		if !ok || query == "" || len(strings.Fields(query)) > 16 || !strings.ContainsFunc(query, func(r rune) bool {
			return unicode.IsLetter(r) || unicode.IsDigit(r)
		}) {
			return Result{Outcome: Invalid, Text: "用法 /learn notes 关键词（最多 128 字）。"}, "arguments"
		}
		if reader == nil {
			return Result{Outcome: Unavailable, Text: "笔记索引尚未接入。"}, "backend_unavailable"
		}
		if ctx.Err() != nil {
			return Result{Outcome: Failed, Text: "查询已超时，请稍后重试。"}, "timeout"
		}
		const limit = 3
		hits, refs, err := reader.SearchProjectAt(query, scope.Project, limit, at)
		if err != nil {
			return Result{Outcome: Failed, Text: "精选笔记暂时无法查询，请稍后重试。"}, "backend_error"
		}
		var out strings.Builder
		for _, h := range hits {
			if h.Project != scope.Project {
				return Result{Outcome: Denied, Text: "笔记来源超出授权范围。"}, "result_scope"
			}
		}
		if len(hits) == 0 {
			return Result{Outcome: OK, Text: "当前项目未找到相关的精选笔记。"}, "empty"
		}
		if len(refs) != len(hits) || len(hits) > limit {
			return Result{Outcome: Failed, Text: "无法核对笔记版本。"}, "invalid_result"
		}
		fmt.Fprintln(&out, "以下为当前项目的笔记摘录")
		for i, h := range hits {
			if h.ID == "" || refs[i].ID != h.ID || refs[i].Fingerprint == "" {
				return Result{Outcome: Failed, Text: "无法核对笔记版本。"}, "invalid_result"
			}
			fmt.Fprintf(&out, "[%s] %s\n  %s\n", excerpt(h.ID, 80), excerpt(h.Title, 100), excerpt(h.Snippet, 200))
		}
		return Result{Outcome: OK, Text: strings.TrimSpace(out.String()), Sources: refs}, "success"
	}
}

func excerpt(text string, maxLen int) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, text)
	runes := []rune(strings.Join(strings.Fields(text), " "))
	return string(runes[:min(maxLen, len(runes))])
}

func quizTool(reader QuizReader) handler {
	return func(ctx context.Context, scope learning.Scope, raw []byte, _ time.Time, _ *analytics.Conversation) (Result, string) {
		topic, ok := argument(raw, "topic")
		topic, supported := quiz.NormalizeTopic(topic)
		if !ok || !supported {
			return Result{Outcome: Invalid, Text: "用法 /learn quiz [go|java|postgres|rag]。"}, "arguments"
		}
		if reader == nil {
			return Result{Outcome: Unavailable, Text: "测验记录仓储尚未接入。"}, "backend_unavailable"
		}
		r, err := reader.QuizSummary(ctx, scope, topic)
		if err != nil {
			return Result{Outcome: Failed, Text: "测验记录暂时无法查询，请稍后重试。"}, "backend_error"
		}
		if r.Scope != scope {
			return Result{Outcome: Denied, Text: "测验记录超出授权范围。"}, "result_scope"
		}
		if r.Passed < 0 || r.Attempts < r.Passed || r.Pending < 0 || r.Pending > r.Attempts-r.Passed {
			return Result{Outcome: Failed, Text: "测验统计暂不可用。"}, "invalid_result"
		}
		if r.Attempts == 0 {
			return Result{Outcome: OK, Text: "当前范围暂无测验记录。"}, "empty"
		}
		return Result{Outcome: OK, Text: fmt.Sprintf("当前范围有 %d 次测验记录，%d 次通过，%d 次待复核。", r.Attempts, r.Passed, r.Pending)}, "success"
	}
}

func metricsTool(reader MetricsReader) handler {
	return func(ctx context.Context, scope learning.Scope, raw []byte, at time.Time, previous *analytics.Conversation) (Result, string) {
		question, ok := argument(raw, "question")
		if !ok || question == "" {
			return Result{Outcome: Invalid, Text: "用法 /learn ask 上周完成率。"}, "arguments"
		}
		q, err := analytics.Resolve(question, scope, previous, at)
		if err != nil {
			return Result{Outcome: Invalid, Text: err.Error() + "。"}, "metric_question"
		}
		if reader == nil {
			return Result{Outcome: Unavailable, Text: "学习指标仓储尚未接入。"}, "backend_unavailable"
		}
		table, err := reader.LearningTable(ctx, scope, q, at)
		if errors.Is(err, dataops.ErrIncomplete) {
			return Result{Outcome: Unavailable, Text: dataops.ErrIncomplete.Error() + "。可发 /dataops 查看水位。"}, "data_quality"
		}
		if err != nil {
			return Result{Outcome: Failed, Text: "学习指标暂时无法查询，请稍后重试。"}, "backend_error"
		}
		if q.MissingDuration(table) {
			return Result{Outcome: OK, Text: q.FormatTable(table)}, "empty"
		}
		return Result{Outcome: OK, Text: q.FormatTable(table), Query: &q}, "success"
	}
}
