package webchat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"personal-agent/internal/chat"
)

type scheduledExecutionKey struct{}
type scheduledExecution struct{ taskID, goalID string }

func (s *server) delegationTools(st *store, owner int64) []chat.Tool {
	tools := []chat.Tool{
		{
			Name:        "goal_create",
			Description: "Create and plan a goal that the user explicitly delegates, with a weekly Sunday 20:00 Beijing review. Use goal_list first to avoid duplicating an existing goal.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"},"detail":{"type":"string"},"target_date":{"type":"string","description":"YYYY-MM-DD if the user provided a target date"}},"required":["title"],"additionalProperties":false}`),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var q struct {
					Title      string `json:"title"`
					Detail     string `json:"detail"`
					TargetDate string `json:"target_date"`
				}
				if decodeStrict(raw, &q) != nil {
					return "", errInvalid
				}
				goal, err := s.createGoal(ctx, st, owner, goalCreateBody{Title: q.Title, Detail: q.Detail, TargetDate: q.TargetDate, Plan: true})
				if err != nil {
					return "", err
				}
				out, err := json.Marshal(goal)
				return toolResultHint + "\n" + string(out), err
			},
		},
		{
			Name:        "mail_rule_add",
			Description: "Save an explicitly requested Gmail classification correction, for a sender or a keyword. This updates classification, not the device's notification permission.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"match":{"type":"string","enum":["sender","keyword"]},"value":{"type":"string"},"category":{"type":"string","enum":["求职","工作","财务","出行","安全","个人","资讯","社交","论坛","推广","其他"]}},"required":["match","value","category"],"additionalProperties":false}`),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var q mailRuleRequest
				if decodeStrict(raw, &q) != nil {
					return "", errInvalid
				}
				match, value, category, err := checkMailRule(q)
				if err != nil {
					return "", err
				}
				rule, err := st.addMailRule(ctx, owner, match, value, category)
				if err != nil {
					return "", err
				}
				return "分类规则已保存（" + rule.ID + "）。可在 Gmail 分类规则中移除。", nil
			},
		},
		{
			Name:        "workflow_start",
			Description: "Start a recoverable background report only when requested. inbox_agenda reads authorized Gmail and Google Calendar; goal_review uses a saved goal and private knowledge; web_brief accepts only go-releases or go-security. Completion and recovery appear in 进展. Use summary only if an AI summary is needed.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string","enum":["inbox_agenda","goal_review","web_brief"]},"gmail_account":{"type":"string"},"calendar_account":{"type":"string"},"goal_id":{"type":"string"},"page":{"type":"string","enum":["go-releases","go-security"]},"query":{"type":"string"},"summary":{"type":"boolean"}},"required":["kind"],"additionalProperties":false}`),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var q struct {
					Kind     string `json:"kind"`
					Gmail    string `json:"gmail_account"`
					Calendar string `json:"calendar_account"`
					Goal     string `json:"goal_id"`
					Page     string `json:"page"`
					Query    string `json:"query"`
					Summary  bool   `json:"summary"`
				}
				if decodeStrict(raw, &q) != nil {
					return "", errInvalid
				}
				in := workflowInput{ID: randomID(), Kind: q.Kind, Gmail: q.Gmail, Calendar: q.Calendar, Goal: q.Goal, Page: q.Page, Query: strings.TrimSpace(q.Query), Summary: q.Summary}
				v, err := s.newWorkflow(ctx, st, owner, in)
				if err != nil {
					return "", err
				}
				if _, err = st.workflowCreate(ctx, workflowRef{owner, in.ID}, v); err != nil {
					return "", err
				}
				return fmt.Sprintf("已在后台开始%s（%s）。可在「进展」查看、暂停或取消，完成后在「今日」查看。", workflowLabel(in.Kind), in.ID), nil
			},
		},
	}
	if s.googleApps != nil {
		tools = append(tools, chat.Tool{
			Name:        "gmail_daily_brief",
			Description: "Enable, disable or check the built-in Gmail briefing at 08:30 Beijing time. Enabling reads the inbox daily in the background even when the app is closed. Only enable after an explicit request for this recurring read. Use schedule_create for another time.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"account":{"type":"string","description":"Gmail connection ID if more than one is connected"},"action":{"type":"string","enum":["on","off","status"]}},"required":["action"],"additionalProperties":false}`),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var q struct {
					Account string `json:"account"`
					Action  string `json:"action"`
				}
				if decodeStrict(raw, &q) != nil {
					return "", errInvalid
				}
				if work, ok := ctx.Value(timelineWriteKey{}).(*timelineWrite); ok && q.Action == "on" {
					original := strings.ToLower(work.originalQuestion)
					if !containsAny(original, "日报", "每天", "daily") || !containsAny(original, "开启", "启用", "打开", "帮我", "请", "enable", "turn on") {
						return "请先明确是否开启指定邮箱的每日读取与日报。", nil
					}
				}
				rec, err := s.googleConn(ctx, owner, "gmail", q.Account)
				if err != nil {
					return "", err
				}
				setting, err := st.digestSetting(ctx, owner, rec, q.Action)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("Gmail 每日 08:30（北京时间）摘要，已开启=%t。可在「今日」查看成果；不修改邮箱内容。", setting.Enabled), nil
			},
		})
	}
	return tools
}

func (s *server) backgroundTools(tools []chat.Tool, scope scheduledExecution, owner int64) []chat.Tool {
	out := make([]chat.Tool, 0, len(tools))
	for _, tool := range tools {
		if tool.ReadOnly {
			out = append(out, tool)
			continue
		}
		st, ok := s.store.(*store)
		if tool.Name != "goal_update" || !ok {
			continue
		}
		// Only the genuine review task may update its own goal. The tool
		// cannot change lifecycle state or mark unsupported progress.
		tool.Run = func(ctx context.Context, raw json.RawMessage) (string, error) {
			var q struct {
				GoalID     string `json:"goal_id"`
				StepID     string `json:"step_id"`
				StepStatus string `json:"step_status"`
				Note       string `json:"note"`
			}
			if decodeStrict(raw, &q) != nil || q.GoalID != scope.goalID {
				return "", errDenied
			}
			row, payload, err := st.goalGet(ctx, owner, q.GoalID)
			if err != nil || row.Status != "active" || payload.ReviewTask != scope.taskID {
				return "", errDenied
			}
			if q.StepID != "" || q.StepStatus != "" {
				return "", errDenied
			}
			if _, err := s.updateGoal(ctx, st, owner, q.GoalID, "", "", "", q.Note); err != nil {
				return "", err
			}
			return "进展笔记已更新。", nil
		}
		tool.Description = "For the active goal being reviewed, save an evidence-based note only. Omit step_id, step_status and status."
		out = append(out, tool)
	}
	return out
}

func mayDelegate(question string) bool {
	q := strings.ToLower(question)
	for _, key := range []string{"提醒", "每天", "每周", "工作日", "定时", "周期", "目标", "复盘", "后台", "日报", "简报", "归类", "分类", "暂停", "取消", "跟进", "关注", "schedule", "remind", "every ", "each ", "goal", "workflow", "brief", "classif", "follow up", "pause", "resume", "send email", "reply to", "安排日程", "发送邮件", "回复邮件", "cancel"} {
		if strings.Contains(q, key) {
			return true
		}
	}
	return false
}
