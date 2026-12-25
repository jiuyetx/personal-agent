package observe

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"personal-agent/internal/policy"
)

type journalKey struct{}
type Journal struct {
	dir  string
	mu   sync.Mutex
	last string
}

func WithJournal(ctx context.Context, root string) (context.Context, error) {
	if !filepath.IsAbs(root) {
		return ctx, errors.New("trace path must be absolute")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return ctx, err
	}
	f, err := os.Lstat(root)
	if err != nil || !f.IsDir() || f.Mode().Perm()&0077 != 0 {
		return ctx, errors.New("trace directory must be private")
	}
	j := &Journal{dir: root}
	if err := j.prune(); err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, journalKey{}, j), nil
}

func journal(ctx context.Context) *Journal { j, _ := ctx.Value(journalKey{}).(*Journal); return j }
func Enabled(ctx context.Context) bool     { return journal(ctx) != nil }

const filePattern = "agent-2006-01-02.jsonl"

func (j *Journal) prune() error {
	now := time.Now().UTC()
	day := now.Format(time.DateOnly)
	if j.last == day {
		return nil
	}
	list, e := os.ReadDir(j.dir)
	if e != nil {
		return e
	}
	for _, f := range list {
		date, e := time.Parse(filePattern, f.Name())
		if e == nil && f.Type().IsRegular() && !date.After(now.AddDate(0, 0, -7)) {
			if e = os.Remove(filepath.Join(j.dir, f.Name())); e != nil && !os.IsNotExist(e) {
				return e
			}
		}
	}
	j.last = day
	return nil
}

func (j *Journal) write(v Record) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if e := j.prune(); e != nil {
		return e
	}
	p := filepath.Join(j.dir, time.Now().UTC().Format(filePattern))
	if f, e := os.Lstat(p); e == nil && (!f.Mode().IsRegular() || f.Mode().Perm()&0077 != 0) {
		return errors.New("trace file must be private")
	}
	file, e := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if e != nil {
		return e
	}
	defer file.Close()
	if e = json.NewEncoder(file).Encode(v); e != nil {
		return e
	}
	return file.Sync()
}

func Save(ctx context.Context, status int) {
	if j := journal(ctx); j != nil && Active(ctx) {
		if j.write(Snapshot(ctx, status)) != nil {
			fmt.Fprintln(os.Stderr, "个人链路记录失败，请检查目录权限和磁盘空间。")
		}
	}
}

func Start(ctx context.Context, source, id string, at time.Time) context.Context {
	if !Enabled(ctx) || Active(ctx) {
		return ctx
	}
	ctx = New(ctx, source, id, at)
	Save(ctx, 0)
	return ctx
}

func End(ctx context.Context, err error) {
	status := 200
	if err != nil {
		status = 500
	}
	if errors.Is(err, ErrBudget) {
		status = 429
	}
	Save(ctx, status)
}

func (j *Journal) recent(id string) ([]Record, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	byID := map[string]Record{}
	var order []string
	now := time.Now().UTC()
	for day := 6; day >= 0; day-- {
		p := filepath.Join(j.dir, now.AddDate(0, 0, -day).Format(filePattern))
		info, e := os.Lstat(p)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("trace file inaccessible")
		}
		f, e := os.Open(p)
		if e != nil {
			return nil, e
		}
		scan := bufio.NewScanner(f)
		for scan.Scan() {
			var v Record
			if json.Unmarshal(scan.Bytes(), &v) != nil || !Valid(v.ID) || id != "" && v.ID != id {
				continue
			}
			if _, ok := byID[v.ID]; !ok {
				order = append(order, v.ID)
				if len(order) > 100 {
					delete(byID, order[0])
					order = order[1:]
				}
			}
			byID[v.ID] = v
		}
		f.Close()
		if scan.Err() != nil {
			return nil, scan.Err()
		}
	}
	rows := make([]Record, 0, len(order))
	for _, v := range byID {
		rows = append(rows, v)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Start.After(rows[j].Start) })
	return rows, nil
}

func Query(ctx context.Context, arg string) string {
	j := journal(ctx)
	if j == nil {
		return "当前模式未启用个人链路记录。"
	}
	id := strings.TrimSpace(arg)
	if id == "stats" {
		id = ""
	} else if id != "" && !Valid(id) {
		return "用法 /trace [stats 或 32 位 Trace ID]"
	}
	rows, e := j.recent(id)
	if e != nil {
		return "读取链路记录失败。"
	}
	if len(rows) == 0 {
		return "近七天未找到相关链路。"
	}
	var b strings.Builder
	if strings.TrimSpace(arg) == "stats" {
		var ms []int64
		var ok, count, fast, estimated, fallback, priced, tokens, blocked int
		var cost float64
		for _, v := range rows {
			if v.Status == 200 {
				ok++
			}
			if v.Status != 0 {
				ms = append(ms, v.Duration)
			}
			for _, c := range v.Calls {
				if c.Failure == "budget" {
					blocked++
					continue
				}
				count++
				if c.Tier == "fast" || c.Tier == "codex_fast" {
					fast++
				}
				if c.Estimated {
					estimated++
				}
				if c.Fallback {
					fallback++
				}
				tokens += c.Input + c.Output
				if c.Cost != nil {
					cost += *c.Cost
					priced++
				}
			}
		}
		sort.Slice(ms, func(i, j int) bool { return ms[i] < ms[j] })
		fmt.Fprintf(&b, "最近 %d 条 · 已完成 %d · 成功 %d", len(rows), len(ms), ok)
		if len(ms) > 0 {
			for _, p := range []int{50, 95, 99} {
				fmt.Fprintf(&b, " · P%d %.1f ms", p, float64(ms[(len(ms)*p+99)/100-1])/1000)
			}
		}
		fmt.Fprintf(&b, "\n模型调用 %d · 快速 %d · 回退 %d · Token %d（%d 次估算）", count, fast, fallback, tokens, estimated)
		if blocked > 0 {
			fmt.Fprintf(&b, " · 预算拦截 %d", blocked)
		}
		if priced > 0 {
			fmt.Fprintf(&b, "\n已定价 %d/%d · 估算 ¥%.6f", priced, count, cost)
		} else {
			b.WriteString("\n暂无可计算价格")
		}
		return b.String()
	}
	v := rows[0]
	fmt.Fprintf(&b, "%s · %s · 状态 %d · %.1f ms\n%s", v.Source, v.Start.Format(time.RFC3339), v.Status, float64(v.Duration)/1000, v.ID)
	for _, d := range v.Decisions {
		if policy.ValidRecord(d.Decision) {
			fmt.Fprintf(&b, "\n+%d ms 权限 %s %s (%s) %d μs", d.Offset/1000, d.Tool, d.Effect, d.Reason, d.Duration)
		}
	}
	sort.SliceStable(v.Spans, func(i, j int) bool { return v.Spans[i].Offset < v.Spans[j].Offset })
	for _, s := range v.Spans {
		fmt.Fprintf(&b, "\n+%d ms %s %.1f ms", s.Offset/1000, s.Stage, float64(s.Duration)/1000)
		if !s.OK {
			b.WriteString(" 失败")
		}
		if s.Count > 0 {
			fmt.Fprintf(&b, " ×%d", s.Count)
		}
	}
	for _, c := range v.Calls {
		fmt.Fprintf(&b, "\n+%d ms %s/%s %.1f ms · Token %d/%d", c.Offset/1000, c.Tier, c.Reason, float64(c.Duration)/1000, c.Input, c.Output)
		if c.Estimated {
			b.WriteString(" 估算")
		}
		if c.Cost != nil {
			fmt.Fprintf(&b, " ¥%.6f", *c.Cost)
		}
		if c.TTFT > 0 {
			fmt.Fprintf(&b, " 首字 %.1f ms", float64(c.TTFT)/1000)
		}
		if c.Queue > 0 {
			fmt.Fprintf(&b, " 排队 %d ms", c.Queue/1000)
		}
		if c.Fallback {
			b.WriteString(" 回退")
		}
		if !c.OK {
			b.WriteString(" " + c.Failure)
		}
	}
	return b.String()
}

// Resume continues an already sanitized checkpoint after a queue boundary.
func Resume(ctx context.Context, v Record) context.Context {
	if !Enabled(ctx) || !Valid(v.ID) || v.Start.IsZero() {
		return ctx
	}
	// Reapply label allowlists at the persistence boundary. Never let a stale
	// queue schema turn a provider string into a trace attribute.
	ctx = New(ctx, v.Source, v.ID, v.Start)
	r := current(ctx)
	r.failed = v.Status >= 400
	for _, d := range v.Decisions[:min(len(v.Decisions), 32)] {
		if d.Offset >= 0 && policy.ValidRecord(d.Decision) {
			r.Decisions = append(r.Decisions, d)
		}
	}
	r.Spans = append([]Span(nil), v.Spans[:min(len(v.Spans), 96)]...)
	for i := range r.Spans {
		r.Spans[i].Stage = stageLabel(r.Spans[i].Stage)
	}
	r.Calls = append([]Call(nil), v.Calls[:min(len(v.Calls), 32)]...)
	r.started = len(r.Calls)
	for i := range r.Calls {
		c := &r.Calls[i]
		c.Tier = tierLabel(c.Tier)
		c.Reason = reasonLabel(c.Reason)
		c.Failure = failureLabel(c.Failure)
	}
	return ctx
}
