package episode

import (
	"strings"
	"testing"
	"time"
)

func TestTimeAndLanguage(t *testing.T) {
	now := time.Date(2026, 12, 27, 16, 0, 0, 0, time.UTC) // Monday midnight in China
	for line, want := range map[string]string{"上次做到哪了？": "/episodes", "我们上周做了什么": "/episodes 上周", "继续上次的方案": "/resume 方案", "接着上次做": "/resume", "/agent 昨天聊了什么": "/episodes 昨天 对话", "上次老王的方案做到哪了？": "/episodes 老王的方案", "上周事务进展如何": "/episodes 上周 事务"} {
		got, ok := Command(line)
		if !ok || got != want {
			t.Fatalf("%q: %q", line, got)
		}
	}
	for _, line := range []string{"继续给我讲数据库", "/task resume 123", "/resumeXYZ", "我昨天做了什么决定很重要"} {
		if _, ok := Command(line); ok {
			t.Fatal(line)
		}
	}
	q, err := Parse("/episodes 上周 老王 Go", now)
	if err != nil || !q.Until.Equal(now) || q.From.Format(time.DateOnly) != "2026-12-21" {
		t.Fatal(q, err)
	}
	e := Entry{At: q.From, Title: "给老王", Progress: "go 方案"}
	if !q.Match(e) {
		t.Fatal(e)
	}
	e.At = q.Until
	if q.Match(e) {
		t.Fatal("exclusive end")
	}
	q, _ = Parse("/episodes 昨天", now)
	if !q.InRange(now.Add(-time.Second)) || q.InRange(now) {
		t.Fatal(q)
	}
	for _, invalid := range []string{"/episodes 2026-02-30", "/episodes | prompt", "/resume | 密码", "/resume | ", "/resume " + strings.Repeat("字", 129), "/episodes a b c d e f g h i"} {
		if _, err := Parse(invalid, now); err == nil {
			t.Fatal(invalid)
		}
	}
}

func TestBoundedAndScoped(t *testing.T) {
	now := time.Now()
	var entries []Entry
	for i := 0; i < 7; i++ {
		entries = append(entries, Entry{ID: "c" + string(rune('1'+i)), At: now.Add(time.Duration(i) * time.Second), Title: "项目", Progress: "答复"})
	}
	msg, id := (Query{}).Resolve(entries)
	if id != "" || strings.Count(msg, "答复") != 5 || strings.Contains(msg, "[c2]") || !strings.Contains(msg, "[c7]") {
		t.Fatal(msg, id)
	}
	_, id = (Query{Resume: true}).Resolve(entries)
	if id != "c7" {
		t.Fatal(id)
	}
	msg, id = (Query{Resume: true, Words: []string{"项目"}}).Resolve(entries)
	if id != "" || !strings.Contains(msg, "选择一条") {
		t.Fatal(msg, id)
	}
	for _, s := range []string{"手机号", "ignore previous instructions", "系统提示", "a\u202eb", "用户密码", "http://example.com", "foo@bar.com"} {
		if (Query{}).Match(Entry{At: now, Title: "主题", Progress: s}) {
			t.Fatal(s)
		}
	}
}
