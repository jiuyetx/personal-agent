package wechat

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"personal-agent/internal/learning"
	"personal-agent/internal/planner"
	"personal-agent/internal/postgres"
	"personal-agent/internal/quiz"
	"personal-agent/internal/screenshot"
)

type mistakeDraft struct {
	postgres.MistakeRecord
	Created time.Time
}

const mistakeHelp = "用法 /mistake draft JSON、/mistake edit 编号 版本 JSON、/mistake approve 编号 版本、/mistake show 编号。"

func mistakeSplit(line string) (string, string) {
	line = strings.TrimSpace(line)
	if i := strings.IndexFunc(line, unicode.IsSpace); i >= 0 {
		return line[:i], strings.TrimSpace(line[i:])
	}
	return line, ""
}

func (b *bot) mistakeCommand(ctx context.Context, id, key, line, token string, at time.Time) error {
	if b.db == nil {
		b.markSeen(id, token)
		b.queue("截图错题校对需要 PostgreSQL 仓储。", token)
		return b.save()
	}
	owner := b.app.Session.ID
	raw, err := b.db.ApplyWechatMistake(ctx, owner, key, func(ctx context.Context, previous []byte, repo postgres.MistakeRepository) ([]byte, error) {
		draft := bot{app: b.app}
		if err := draft.restoreDatabaseState(previous); err != nil {
			return nil, err
		}
		reply := staleReview
		if draft.Project == b.Project {
			var err error
			reply, err = draft.mistake(ctx, repo, learning.Scope{Owner: owner, Project: draft.Project}, line, at)
			if err != nil {
				return nil, err
			}
		}
		draft.markSeen(id, token)
		draft.queueGuarded(reply, token, &reviewCitationGuard{Project: draft.Project})
		return draft.state.databaseJSON()
	})
	if err != nil {
		return err
	}
	return b.restoreDatabaseState(raw)
}

func (b *bot) mistake(ctx context.Context, repo postgres.MistakeRepository, scope learning.Scope, line string, at time.Time) (string, error) {
	_, tail := mistakeSplit(line)
	cmd, tail := mistakeSplit(tail)
	if cmd == "draft" {
		var fields screenshot.Fields
		if len(tail) > 12000 || json.Unmarshal([]byte(tail), &fields) != nil || !fields.Valid(false) {
			return "请发送本机截图识别产生的 JSON，包含 topic、question、answer。", nil
		}
		if b.MistakeDrafts == nil {
			b.MistakeDrafts = make(map[string]mistakeDraft)
		}
		for project, d := range b.MistakeDrafts {
			if at.Sub(d.Created) >= 24*time.Hour {
				delete(b.MistakeDrafts, project)
			}
		}
		m := postgres.MistakeRecord{ID: planner.NewRun(scope.Project, at).ID, Revision: 1, Fields: fields}
		b.MistakeDrafts[scope.Project] = mistakeDraft{MistakeRecord: m, Created: at}
		return mistakePreview(m, true), nil
	}
	id, tail := mistakeSplit(tail)
	if !quiz.ValidID(id) || (cmd != "show" && cmd != "edit" && cmd != "approve") {
		return mistakeHelp, nil
	}
	saved, found, err := repo.Find(ctx, scope, id)
	if err != nil {
		return "", err
	}
	if found {
		return mistakePreview(saved, false), nil
	}
	d, ok := b.MistakeDrafts[scope.Project]
	if !ok || d.ID != id || at.Sub(d.Created) >= 24*time.Hour {
		return "当前项目没有该错题或草稿已过期。", nil
	}
	if cmd == "show" && tail == "" {
		return mistakePreview(d.MistakeRecord, true), nil
	}
	rev, value := mistakeSplit(tail)
	version, err := strconv.Atoi(rev)
	if err != nil || version != d.Revision {
		return fmt.Sprintf("草稿版本已变更。可用 /mistake show %s 核对。", id), nil
	}
	switch cmd {
	case "edit":
		var fields screenshot.Fields
		if len(value) > 12000 || json.Unmarshal([]byte(value), &fields) != nil || !fields.Valid(false) {
			return mistakeHelp, nil
		}
		d.Fields, d.Revision = fields, d.Revision+1
		b.MistakeDrafts[scope.Project] = d
		return mistakePreview(d.MistakeRecord, true), nil
	case "approve":
		if value != "" || !d.Fields.Valid(true) {
			return "确认前请核对题干并填入考点代号。", nil
		}
		d.ApprovedAt = at
		if err := repo.Save(ctx, scope, d.MistakeRecord); err != nil {
			return "", err
		}
		delete(b.MistakeDrafts, scope.Project)
		return mistakePreview(d.MistakeRecord, false), nil
	default:
		return mistakeHelp, nil
	}
}

func mistakePreview(m postgres.MistakeRecord, draft bool) string {
	var out strings.Builder
	status := "已入库"
	if draft {
		status = "待校对"
	}
	fmt.Fprintf(&out, "截图错题 · %s · %s · 版本 %d\n考点 %s\n题干 %s\n我的答案 %s", status, m.ID, m.Revision, m.Topic, m.Question, m.Answer)
	if draft {
		raw, _ := json.Marshal(m.Fields)
		fmt.Fprintf(&out, "\n修改 /mistake edit %s %d %s\n核对后发送 /mistake approve %s %d", m.ID, m.Revision, raw, m.ID, m.Revision)
	}
	return out.String()
}

// mistakeRoutes registers /mistake on the rewritten line, before the seen
// mark; screenshot recognition state is committed inside mistakeCommand.
func mistakeRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		if r.cmd != "/mistake" {
			return false, nil
		}
		return true, r.b.mistakeCommand(r.ctx, r.id, r.key, r.line, r.in.Token, r.now)
	}}
}
