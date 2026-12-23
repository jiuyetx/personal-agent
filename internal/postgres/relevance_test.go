package postgres

import (
	"os"
	"personal-agent/internal/knowledge"
	"testing"
)

// Opt-in smoke test of a known curated snapshot. Does not invoke the chat model.
func TestCuratedRanking(t *testing.T) {
	if os.Getenv("PA_CURATED_TEST") != "1" {
		t.Skip("requires personal vault snapshot")
	}
	home, e := os.UserHomeDir()
	if e != nil {
		t.Fatal(e)
	}
	db, e := Open(t.Context(), home+"/.config/personal-agent/postgres.json")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	idx := knowledge.Index{File: home + "/wiki/.knowledge/index.jsonl"}
	for _, tc := range []struct{ q, want string }{
		{"怎样防止旧请求覆盖新结果？", "async-validation"},
		{"文件流到头能证明生产者成功了吗？", "archive-backpressure"},
		{"如何让微信机器人主动通知我？", "wechat-assistant"},
		{"新写入的数据在从库查询不到怎么办？", "java-training-replica"},
		{"火星公转周期多少天？", ""},
	} {
		a, err := idx.Retrieve(tc.q, "", "")
		if err != nil {
			t.Fatal(err)
		}
		b, err := idx.Hybrid(t.Context(), db, tc.q, "", "")
		if err != nil {
			t.Fatal(err)
		}
		top := func(list []knowledge.Hit) string {
			if len(list) > 0 {
				return list[0].ID
			}
			return ""
		}
		t.Logf("%s  sparse=%q  hybrid=%q", tc.q, top(a), top(b))
		if top(b) != tc.want {
			t.Errorf("want %q", tc.want)
		}
	}
}
