package postgres

import (
	"context"
	"crypto/rand"
	"encoding/json"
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
	"personal-agent/internal/semantic"
)

// Only run with the dedicated disposable database created by deploy/check-qwen.sh.
func TestQwenLive(t *testing.T) {
	name := os.Getenv("PA_QWEN_TEST_DB")
	if name == "" {
		t.Skip("run deploy/check-qwen.sh on the operator Mac")
	}
	if !regexp.MustCompile(`^pa_qwen_[a-f0-9]{16}$`).MatchString(name) {
		t.Fatal("expected disposable database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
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
		_, e = s.Reply(ctx, "请记住，决策 验收代号="+code, nil)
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
