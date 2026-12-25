package cli

import (
	"context"
	"fmt"
	"personal-agent/internal/chat"
	"personal-agent/internal/planner"
	"personal-agent/internal/semantic"
	"time"
)

func (a *App) Plan(ctx context.Context, goal string, at time.Time) (planner.Run, error) {
	model := a.Session.Model
	if _, local := model.(chat.Codex); local {
		model = planner.Local{}
	}
	scorer, _ := a.Session.Store.(semantic.Scorer)
	engine := planner.Engine{Owner: a.personalOwner(), Index: a.Index, Memory: a.Session.Memory, Model: model, Scorer: scorer}
	return engine.Build(ctx, a.Project, goal, at)
}
func (a *App) preview(ctx context.Context, goal string) error {
	p, e := a.Plan(ctx, goal, time.Now())
	if e != nil {
		return e
	}
	fmt.Fprintln(a.Out, "本机预览，不设置提醒或归档。")
	fmt.Fprintln(a.Out, p.Text())
	return nil
}
