package cli

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"personal-agent/internal/chat"
	"personal-agent/internal/observe"
	"personal-agent/internal/policy"
	"personal-agent/internal/semantic"
)

const (
	researchTimeout       = 90 * time.Second
	researchPlanTimeout   = 10 * time.Second
	researchVectorTimeout = 15 * time.Second
)

var citation = regexp.MustCompile(`\[([^\[\]\n]+)\]`)

func planSearch(ctx context.Context, model chat.Model, question string) string {
	ctx, cancel := context.WithTimeout(ctx, researchPlanTimeout)
	defer cancel()
	keywords, err := model.Complete(ctx, chat.Request{Question: question, PlanSearch: true})
	if err != nil || ctx.Err() != nil {
		return ""
	}
	keywords = strings.TrimSpace(keywords)
	if utf8.RuneCountInString(keywords) > 128 {
		return ""
	}
	return keywords
}

// Only the configured Ollama bridge can plan a search. The host chooses the
// index and scope; a tool response can never be interpreted as a CLI command.
func (a *App) research(ctx context.Context, q string) error {
	if q == "" || len([]rune(q)) > 1000 {
		return fmt.Errorf("用法 /agent 问题（最多 1000 字）")
	}
	ctx, cancel := context.WithTimeout(ctx, researchTimeout)
	defer cancel()
	for _, prefix := range []string{"查记忆", "查询记忆", "搜索记忆"} {
		if strings.HasPrefix(q, prefix) {
			query := strings.TrimLeft(strings.TrimPrefix(q, prefix), " ：:")
			if query == "" {
				return fmt.Errorf("用法 /agent 查记忆 问题")
			}
			if bridge, ok := a.Session.Model.(chat.Bridge); ok {
				if words, e := bridge.Complete(ctx, chat.Request{Question: query, PlanMemory: true}); e == nil && words != "" {
					query += " " + words
				}
			}
			return a.memoryCommand(ctx, "/recall", query)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := a.authorize(ctx, "search_notes", policy.Read); err != nil {
		return err
	}
	keywords := ""
	if bridge, ok := a.Session.Model.(chat.Bridge); ok {
		keywords = planSearch(ctx, bridge, q)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	scorer, _ := a.Session.Store.(semantic.Scorer)
	vectorCtx, stop := context.WithTimeout(ctx, researchVectorTimeout)
	hits, e := a.Index.Hybrid(vectorCtx, scorer, q, keywords, a.Project)
	stop()
	if err := ctx.Err(); err != nil {
		return err
	}
	if e != nil {
		return e
	}
	if len(hits) == 0 {
		fmt.Fprintln(a.Out, "精选笔记中没有找到相关内容。")
		return nil
	}
	var refs []chat.Evidence
	titles := map[string]string{}
	for _, h := range hits {
		snippet := h.Snippet
		switch a.Session.Model.(type) {
		case chat.Codex, *chat.Codex:
			snippet = h.Passage()
		}
		refs = append(refs, chat.Evidence{ID: h.ID, Date: h.Date, Title: h.Title, Snippet: snippet})
		titles[h.ID] = h.Title
	}
	answer, e := a.Session.Reply(ctx, q+"\n仅依据资料作答，使用原始编号标注来源 [id]。证据不足时只回答“资料不足”。", refs)
	if err := ctx.Err(); err != nil {
		return err
	}
	if e != nil {
		return e
	}
	started := time.Now()
	citations := citation.FindAllStringSubmatch(answer, -1)
	if len(citations) == 0 {
		answer = ""
	}
	for _, c := range citations {
		if _, ok := titles[c[1]]; !ok {
			answer = ""
			break
		}
	}
	var validation error
	if answer == "" {
		validation = fmt.Errorf("citation mismatch")
	}
	observe.Step(ctx, "citations", started, validation, len(citations))
	if answer == "" {
		fmt.Fprintln(a.Out, "资料不足或引用无法核对。可用 /read 查看以下候选笔记。")
	} else {
		fmt.Fprintln(a.Out, answer)
	}
	for _, h := range hits {
		fmt.Fprintf(a.Out, "[%s] %s\n", h.ID, h.Title)
	}
	return nil
}
