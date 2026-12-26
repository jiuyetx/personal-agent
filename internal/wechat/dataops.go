package wechat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"personal-agent/internal/analytics"
	"personal-agent/internal/dataops"
	"personal-agent/internal/knowledge"
	"personal-agent/internal/learning"
	"personal-agent/internal/postgres"
)

type dataOpsSettings struct {
	Enabled  bool
	Project  string
	Notified map[string][]dataops.Kind     `json:",omitempty"`
	Checks   map[string]dataops.Checkpoint `json:",omitempty"`
}

type qualityReader struct {
	db    *postgres.Store
	index knowledge.Index
}

func (b *bot) qualityReader() qualityReader { return qualityReader{db: b.db, index: b.app.Index} }

func (r qualityReader) assess(ctx context.Context, scope learning.Scope, at time.Time) (dataops.Assessment, error) {
	a, _, err := r.snapshot(ctx, scope, at)
	return a, err
}

func (r qualityReader) snapshot(ctx context.Context, scope learning.Scope, at time.Time) (dataops.Assessment, state, error) {
	raw, err := r.db.LearningQuality(ctx, scope, at)
	if err != nil {
		return dataops.Assessment{}, state{}, err
	}
	var s state
	if err = json.Unmarshal(raw.State, &s); err != nil {
		return dataops.Assessment{}, state{}, err
	}
	in := dataops.Input{Scope: scope, At: at, PolledAt: s.LearningPollAt,
		Index: dataops.InspectIndex(r.index.File, at), Events: raw.Events, TooMany: raw.TooMany, DuplicatedKeys: raw.DuplicatedKeys}
	for _, p := range s.Plans {
		if p.Project != scope.Project || !trackable(&p) {
			continue
		}
		for i := range p.Steps {
			step := i + 1
			if p.Moved[step] != "" {
				continue
			}
			in.Endpoints = append(in.Endpoints, dataops.Endpoint{Ref: learning.StepRef{PlanID: p.ID, Step: step},
				PlannedMinutes: p.Steps[i].Minutes, ActualMinutes: p.ActualMinutes[step],
				CompletedAt: p.Completed[step], DueDate: p.Date})
		}
	}
	return dataops.Assess(in), s, nil
}

// Numeric reports depend on completed learning events, not on the notes.
func (r qualityReader) LearningReport(ctx context.Context, scope learning.Scope, week, at time.Time) (learning.Report, error) {
	a, err := r.assess(ctx, scope, at)
	if err != nil || a.EventBlocked {
		return learning.Report{}, dataops.ErrIncomplete
	}
	return r.db.LearningReport(ctx, scope, week, at)
}

func (r qualityReader) LearningTable(ctx context.Context, scope learning.Scope, q analytics.Query, at time.Time) (analytics.Table, error) {
	a, err := r.assess(ctx, scope, at)
	if err != nil || a.EventBlocked {
		return analytics.Table{}, dataops.ErrIncomplete
	}
	return r.db.LearningTable(ctx, scope, q, at)
}

func messageSourceTime(ms int64, received time.Time) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	created := time.UnixMilli(ms)
	if created.Year() < 2000 || created.After(received) {
		return time.Time{}
	}
	return created
}

const evaluationHeld = "数据水位未齐，暂停综合学习评价。可用 /dataops 查看原因，补齐后重算。"

func (b *bot) evaluationReady(ctx context.Context, project string, at time.Time) bool {
	if b.db == nil || b.app == nil {
		return false
	}
	a, err := b.qualityReader().assess(ctx, learning.Scope{Owner: b.app.Session.ID, Project: project}, at)
	return err == nil && !a.Blocked
}

func (b *bot) scanDataOps(ctx context.Context, project string, at time.Time, notify bool) (string, error) {
	scope := learning.Scope{Owner: b.app.Session.ID, Project: project}
	a, err := b.qualityReader().assess(ctx, scope, at)
	if err != nil {
		return "", err
	}
	if b.DataOps.Checks == nil {
		b.DataOps.Checks = map[string]dataops.Checkpoint{}
	}
	check, _ := dataops.Advance(b.DataOps.Checks[project], a, scope)
	b.DataOps.Checks[project] = check
	if notify && b.pushReady() {
		var opened []string
		for _, f := range a.Findings {
			found := false
			for _, k := range b.DataOps.Notified[project] {
				if k == f.Kind {
					found = true
					break
				}
			}
			if !found {
				opened = append(opened, "- "+f.Detail)
			}
		}
		if b.DataOps.Notified == nil {
			b.DataOps.Notified = map[string][]dataops.Kind{}
		}
		b.DataOps.Notified[project] = check.Active
		if len(opened) > 0 {
			b.queue(fmt.Sprintf("学习预警 · %s\n%s\n可发 /dataops 查看水位。", digestScope(project), strings.Join(opened, "\n")), b.Token)
		}
	}
	return a.Display(check), nil
}

func (b *bot) sweepDataOps(ctx context.Context, at time.Time) bool {
	if !b.qualityEnabled || b.db == nil || at.Before(b.nextQualityScan) {
		return false
	}
	b.nextQualityScan = at.Add(5 * time.Minute)
	watched := b.DataOps.Project
	_, err := b.scanDataOps(ctx, b.Project, at, b.DataOps.Enabled && b.Project == watched)
	changed := err == nil
	if b.DataOps.Enabled && watched != b.Project {
		_, err := b.scanDataOps(ctx, watched, at, true)
		changed = changed || err == nil
	}
	return changed
}

func (b *bot) dataOpsCommand(ctx context.Context, line string, at time.Time) string {
	if b.db == nil {
		return "学习 DataOps 需要 PostgreSQL 学习仓储。"
	}
	args := strings.Fields(line)
	if len(args) == 2 {
		switch args[1] {
		case "on":
			if !b.DataOps.Enabled || b.Project != b.DataOps.Project {
				b.DataOps.Project = b.Project
				b.nextQualityScan = time.Time{}
			}
			b.DataOps.Enabled = true
			return "已开启学习预警。每 5 分钟检查 " + digestScope(b.Project) + "；同一异常持续期间只提醒一次。"
		case "off":
			b.DataOps.Enabled = false
			return "已关闭定期学习预警。仍可发 /dataops 检查。"
		}
	}
	if len(args) != 1 {
		return "用法 /dataops、/dataops on 或 /dataops off。"
	}
	reply, err := b.scanDataOps(ctx, b.Project, at, false)
	if err != nil {
		return "暂时无法核对学习数据，请稍后重试。"
	}
	return reply
}

// dataopsRoutes registers /dataops commands after the seen mark.
func dataopsRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		if r.cmd != "/dataops" {
			return false, nil
		}
		r.b.queue(r.b.dataOpsCommand(r.ctx, r.line, r.now), r.in.Token)
		return true, r.b.save()
	}}
}

// evaluationRoutes holds daily evaluation commands while data quality is not
// ready; ready evaluations fall through to the workflow command table.
func evaluationRoutes() []routeHandler {
	return []routeHandler{func(r *routeRequest) (bool, error) {
		if !r.b.qualityEnabled || (r.cmd != "/brief" && r.cmd != "/review-day") || r.b.evaluationReady(r.ctx, r.b.Project, r.now) {
			return false, nil
		}
		r.b.queue(evaluationHeld, r.in.Token)
		return true, r.b.save()
	}}
}
