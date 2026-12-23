package postgres

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"personal-agent/internal/chat"
	"personal-agent/internal/cli"
	"personal-agent/internal/knowledge"
	"personal-agent/internal/memory"
	"personal-agent/internal/planner"
	"personal-agent/internal/semantic"
)

// Only run with the dedicated disposable database created by deploy/check-qwen.sh.
func qwenTest(t *testing.T, ctx context.Context) (chat.Bridge, func() *Store) {
	t.Helper()
	name := os.Getenv("PA_QWEN_TEST_DB")
	if name == "" {
		t.Skip("run deploy/check-qwen.sh on the operator Mac")
	}
	if !regexp.MustCompile(`^pa_qwen_[a-f0-9]{16}$`).MatchString(name) {
		t.Fatal("expected disposable database")
	}
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	home, e := os.UserHomeDir()
	check(e)
	read := func(file string) []byte {
		v, e := os.ReadFile(filepath.Join(home, ".config/personal-agent", file))
		check(e)
		return v
	}
	var c config
	check(json.Unmarshal(read("postgres.json"), &c))
	c.Database = name
	data, e := json.Marshal(c)
	check(e)
	path := filepath.Join(t.TempDir(), "test.json")
	check(os.WriteFile(path, data, 0600))
	var cloud struct{ URL string }
	check(json.Unmarshal(read("cloud.json"), &cloud))
	model := chat.Bridge{URL: cloud.URL, Key: strings.TrimSpace(string(read("bridge.key")))}
	openDB := func() *Store {
		db, err := Open(ctx, path)
		check(err)
		db.Embed = semantic.Client{URL: model.URL, Key: model.Key}
		return db
	}
	return model, openDB
}

func TestQwenLive(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	model, openDB := qwenTest(t, ctx)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Run("会话摘要与重置", func(t *testing.T) {
		db := openDB()
		defer db.Close()
		session := "isolated-summary"
		for i := int64(0); i < 12; i++ {
			q := fmt.Sprintf("准备考核题目 %d，背景是蓝鹭项目。", i)
			if i == 2 {
				q = "密码请勿写入摘要：雨天练习"
			}
			if e := db.Commit(ctx, session, i, &chat.Turn{Question: q, Answer: "复习并发与事务。"}); e != nil {
				t.Fatal(e)
			}
		}
		s := chat.Session{ID: session, Store: db, Model: model}
		if _, e := s.Reply(ctx, "请把本轮回复限定为 OK。", nil); e != nil {
			t.Fatal(e)
		}
		w, e := db.SummaryWindow(ctx, session, 13)
		if e != nil || w.Previous != 6 || !strings.Contains(w.Text, "蓝鹭") || strings.Contains(w.Text, "雨天练习") {
			t.Fatal(w, e)
		}
		snap, e := s.Load(ctx)
		if e != nil || len(snap.History) != 6 || snap.Revision != 13 {
			t.Fatal(snap, e)
		}
		if e = s.Reset(ctx); e != nil {
			t.Fatal(e)
		}
		if ok, e := db.SaveSummary(ctx, session, chat.SummaryWindow{Reset: 0, Through: 6}, "旧背景"); e != nil || ok {
			t.Fatal(ok, e)
		}
		w, e = db.SummaryWindow(ctx, session, 14)
		if e != nil || w.Text != "" || len(w.Older) > 0 {
			t.Fatal(w, e)
		}
	})
	t.Run("定期记忆检查", func(t *testing.T) {
		db := openDB()
		defer db.Close()
		defer func() {
			if _, e := db.pool.Exec(ctx, "UPDATE agent.memories SET status='forgotten' WHERE scope='audit'"); e != nil {
				t.Error(e)
			}
		}()

		for i, x := range []struct {
			input, status string
			days          int
		}{
			{"事实 通勤时长=四十分钟", "active", 0},
			{"事实 上班路程时间=四十分钟", "active", 0},
			{"事实 通勤时长=二十分钟", "pending", 0},
			{"事实 临时通勤地点=北门 | 1d", "active", -2},
		} {
			item, e := memory.Parse(x.input, "audit", time.Now().AddDate(0, 0, x.days))
			if e != nil {
				t.Fatal(e)
			}
			_, e = db.pool.Exec(ctx, "INSERT INTO agent.memories(kind,scope,topic,content,status,source,expires_at) VALUES($1,$2,$3,$4,$5,'audit-test',$6)", item.Kind, item.Scope, item.Topic, item.Value, x.status, item.Expires)
			if e != nil {
				t.Fatal(i, e)
			}
		}
		result, e := db.MemoryAudit(ctx)
		if e != nil {
			t.Fatal(e)
		}
		t.Log(result)
		for _, part := range []string{"已过期 1 条", "待确认 1 条", "重复候选", "冲突候选"} {
			if !strings.Contains(result, part) {
				t.Fatal(result)
			}
		}
	})
	t.Run("多工具计划", func(t *testing.T) {
		db := openDB()
		defer db.Close()
		svc := memory.Start(db, t.TempDir(), func(e error) { t.Error(e) })
		defer svc.Close()
		fact, err := memory.Parse("偏好 练习方式=每段练习不超过25分钟", "java", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		item, err := db.Save(ctx, fact)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := db.Review(ctx, item.ID, false); err != nil {
				t.Error(err)
			}
		}()
		app := cli.App{Session: chat.Session{Model: model, Store: db, Memory: svc}, Project: "java", Index: knowledge.Index{File: "sample.ndjson"}}
		at := time.Date(2026, 12, 31, 12, 30, 0, 0, planner.China)
		r, err := app.Plan(ctx, "结合我的练习偏好和26GB归档的背压、EOF笔记，安排明天的面试复习计划，上午九点提醒我", at)
		if err != nil {
			t.Fatal(err)
		}
		t.Log(r.Trace, r.Text())
		if r.Status != planner.Draft || r.Date != "2027-01-01" || len(r.Sources) != 1 || r.Sources[0] != "zip-001" || !strings.Contains(strings.Join(r.Trace, " "), "search_memory(1)") {
			t.Fatal("missing context")
		}
	})
	t.Run("向量召回与冲突", func(t *testing.T) {
		db := openDB()
		defer db.Close()
		svc := memory.Start(db, t.TempDir(), func(e error) { t.Error(e) })
		defer svc.Close()
		x, e := memory.Parse("事实 通勤方式=上下班乘坐地铁", "life", time.Now())
		if e != nil {
			t.Fatal(e)
		}
		a, e := db.Save(ctx, x)
		if e != nil {
			t.Fatal(e)
		}
		q := "我平时怎么去公司？"
		sim, e := db.Scores(ctx, q, []semantic.Doc{a.Document()})
		if e != nil {
			t.Fatal(e)
		}
		t.Logf("memory cosine %.3f", sim[0])
		lines, e := svc.Search(ctx, "life", q, false)
		if e != nil || len(lines) != 1 || !strings.Contains(lines[0], "地铁") {
			t.Fatal(lines, e)
		}
		if lines, e = svc.Search(ctx, "other", q, false); e != nil || len(lines) != 0 {
			t.Fatal(lines, e)
		}
		var out strings.Builder
		app := cli.App{Out: &out, Session: chat.Session{Model: model, Store: db, Memory: svc, ID: "memory-probe"}, Project: "life"}
		words, e := model.Complete(ctx, chat.Request{PlanMemory: true, Question: q})
		if e != nil || words == "" {
			t.Fatal("search_memory", words, e)
		}
		t.Log("search_memory", words)
		if e = app.Execute(ctx, "/agent 查记忆 "+q); e != nil || !strings.Contains(out.String(), "地铁") {
			t.Fatal("agent recall", out.String(), e)
		}
		x.Topic = "出行偏好"
		x.Value = "工作日坐地铁去公司"
		b, e := db.Save(ctx, x)
		if e != nil || b.Status != "pending" || !strings.Contains(b.Source, "冲突") {
			t.Fatal(b, e)
		}
		if _, e = db.Merge(ctx, "other", a.ID, b.ID, "合并"); e == nil {
			t.Fatal("cross scope")
		}
		if _, e = db.Merge(ctx, "life", a.ID, b.ID, ""); e == nil {
			t.Fatal("different values were not reviewed")
		}
		merged, e := db.Merge(ctx, "life", a.ID, b.ID, "工作日上下班乘坐地铁")
		if e != nil {
			t.Fatal(e)
		}
		if _, e = db.Scores(ctx, q, []semantic.Doc{merged.Document()}); e != nil {
			t.Fatal(e)
		}
		if e = db.Review(ctx, merged.ID, false); e != nil {
			t.Fatal(e)
		}
		var n int
		if e = db.pool.QueryRow(ctx, "SELECT count(*) FROM agent.embeddings WHERE memory_id IS NOT NULL").Scan(&n); e != nil || n != 0 {
			t.Fatal(n, e)
		}
		idx := knowledge.Index{File: "sample.ndjson"}

		docs, err := idx.Documents()
		if err != nil {
			t.Fatal(err)
		}
		if e = db.Refresh(ctx, docs); e != nil {
			t.Fatal(e)
		}
		if e = db.Refresh(ctx, docs[:1]); e != nil {
			t.Fatal(e)
		}
		if e = db.pool.QueryRow(ctx, "SELECT count(*) FROM agent.embeddings").Scan(&n); e != nil || n != 1 {
			t.Fatal(n, e)
		}
		// Contrast with a query sharing no indexed bigram.
		q = "聚会时应拿哪种色彩的水杯？"
		sparse, e := idx.Retrieve(q, "", "demo")
		if e != nil || len(sparse) != 0 {
			t.Fatal(sparse, e)
		}
		hits, e := idx.Hybrid(ctx, db, q, "", "demo")
		if e != nil || len(hits) == 0 || hits[0].ID != "tea-001" {
			t.Fatal("dense miss", hits, e)
		}
		t.Log("sparse 0, hybrid", hits[0].ID)
		hits, e = idx.Hybrid(ctx, db, q, "", "java")
		if e != nil || len(hits) != 0 {
			t.Fatal("project leak", hits, e)
		}
	})
	t.Run("同一笔记跨段取证", func(t *testing.T) {
		// Neither 360-rune window alone contains both checks.
		note := knowledge.Note{ID: "rag-bridge", Title: "远帆联调", Project: "demo", Path: "demo.md",
			Text: "远帆联调的入场标志是青瓷。" + strings.Repeat("演练期间由值班人员依次记录时间、场地和器材情况。", 20) + "远帆联调的离场标志是白鹭。"}
		raw, err := json.Marshal(note)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "notes.ndjson")
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		db := openDB()
		defer db.Close()
		var out strings.Builder
		app := cli.App{Session: chat.Session{Model: model, Store: db}, Index: knowledge.Index{File: path}, Project: "demo", Out: &out}
		if err = app.Execute(ctx, "/agent 远帆联调的入场标志和离场标志分别是什么？"); err != nil {
			t.Fatal(err)
		}
		answer, _, _ := strings.Cut(out.String(), "\n[rag-bridge] 远帆联调")
		for _, term := range []string{"青瓷", "白鹭", "[rag-bridge]"} {
			if !strings.Contains(answer, term) {
				t.Errorf("cross-passage answer missing %q: %s", term, answer)
			}
		}
	})
	t.Run("只读工具", func(t *testing.T) {
		q := "下次茶会在哪里，应该带什么颜色的杯子？"
		keys, e := model.Complete(ctx, chat.Request{Question: q, PlanSearch: true})
		if e != nil || !strings.Contains(keys, "茶会") {
			t.Fatal(keys, e)
		}
		t.Log("search_notes", keys)
		db := openDB()
		defer db.Close()
		var out strings.Builder
		app := cli.App{Session: chat.Session{Model: model, Store: db}, Index: knowledge.Index{File: "sample.ndjson"}, Project: "demo", Out: &out}
		if e = app.Execute(ctx, "/agent "+q); e != nil {
			t.Fatal(e)
		}
		t.Log(out.String())
		for _, term := range []string{"松树厅", "蓝色", "[tea-001]"} {
			if !strings.Contains(out.String(), term) {
				t.Error("missing", term)
			}
		}
	})
	for _, tc := range []struct{ name, q, want string }{
		{"否定", "只提取已确定的会议地点。原计划是南楼，后来改成东楼，西楼还在候选。仅输出楼名。", "东楼"},
		{"指代", "小陈把白色水杯交给小梁，后者把它收进背包。谁收起了水杯？只回答姓名。", "小梁"},
		{"跨年", "北京时间2026年12月31日23:50，过25分钟后是什么时间？只输出 YYYY-MM-DD HH:MM。", "2027-01-01 00:15"},
		{"条件", "仅当库存不低于8且通过审核才发货。甲有8件已通过，乙有9件待审核，丙有7件已通过。只回答可以发货的编号。", "甲"},
		{"修正", "把周三上午十点的会议推迟两小时，日期不改。仅输出周几和24小时制时间，格式如周一09:00。", "周三12:00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, e := model.Complete(ctx, chat.Request{Question: tc.q})
			if e != nil || strings.TrimSpace(a) != tc.want {
				t.Errorf("got %q, want %q (%v)", a, tc.want, e)
			}
		})
	}
	code := "青禾-" + rand.Text()[:7]
	func() {
		db := openDB()
		defer db.Close()
		svc := memory.Start(db, t.TempDir(), func(e error) { t.Error(e) })
		defer svc.Close()
		s := chat.Session{ID: "A", Project: "garden", Store: db, Memory: svc, Model: model}
		_, e := s.Reply(ctx, "请记住，决策 验收代号="+code, nil)
		check(e)
		check(svc.Wait(ctx))
	}()
	db := openDB()
	defer db.Close()
	svc := memory.Start(db, t.TempDir(), func(e error) { t.Error(e) })
	defer svc.Close()
	ask := func(id, project, want string) {
		t.Helper()
		s := chat.Session{ID: id, Project: project, Store: db, Memory: svc, Model: model}
		snap, e := s.Load(ctx)
		check(e)
		if len(snap.History) != 0 {
			t.Fatal("expected empty session")
		}
		a, e := s.Reply(ctx, "当前项目的验收代号是什么？只输出代号，没有资料只输出未知。", nil)
		check(e)
		if strings.TrimSpace(a) != want {
			t.Errorf("session %s: got %q, want %q", id, a, want)
		} else {
			t.Log("empty history", id, "OK")
		}
	}
	ask("B", "garden", code)
	ask("C", "other", "未知")
	item, e := memory.Parse("决策 验收代号=松塔-"+rand.Text()[:7], "garden", time.Now())
	check(e)
	updated, e := db.Save(ctx, item)
	check(e)
	ask("D", "garden", updated.Value)
	s := chat.Session{ID: "B", Project: "garden", Store: db, Memory: svc, Model: model}
	hits, e := (knowledge.Index{File: "sample.ndjson"}).Search("茶会", "demo", 1)
	check(e)
	if len(hits) != 1 {
		t.Fatal("fixture retrieval failed")
	}
	h := hits[0]
	evidence := []chat.Evidence{{ID: h.ID, Title: h.Title, Snippet: h.Snippet}}
	a, e := s.Reply(ctx, "茶会在哪个厅？请附上资料编号。", evidence)
	check(e)
	if !strings.Contains(a, "松树厅") || !strings.Contains(a, "[tea-001]") {
		t.Errorf("citation: %q", a)
	}
	a, e = s.Reply(ctx, "从资料中找出项目的验收代号，资料没有时请只回答未知。", evidence)
	check(e)
	if strings.TrimSpace(a) != "未知" {
		t.Errorf("evidence isolation: %q", a)
	}
	check(db.Review(ctx, updated.ID, false))
	ask("E", "garden", "未知")
}
