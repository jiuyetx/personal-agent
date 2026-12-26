package knowledge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"personal-agent/internal/semantic"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIndex(t *testing.T) {
	i := Index{File: "../../testdata/sample.ndjson"}
	for _, tc := range []struct{ query, project, id string }{
		{"26gb 背压", "java", "zip-001"}, {"26GB归档", "", "zip-001"}, {"松树厅", "", "tea-001"},
		{"茶会", "java", ""}, {"不存在的词", "", ""},
	} {
		t.Run(tc.query, func(t *testing.T) {
			hits, err := i.Search(tc.query, tc.project, 1)
			if err != nil {
				t.Fatal(err)
			}
			if tc.id == "" && len(hits) != 0 || tc.id != "" && (len(hits) != 1 || hits[0].ID != tc.id) {
				t.Fatalf("unexpected hits: %+v", hits)
			}
		})
	}
	if n, err := i.Read("tea-001"); err != nil || !strings.Contains(n.Text, "松树厅") {
		t.Fatal(n, err)
	}
	if _, err := i.Read("../../go.mod"); err == nil {
		t.Fatal("must reject a path")
	}
	if _, err := i.Search(" ", "", 1); err == nil {
		t.Fatal("empty query")
	}
}

func TestReloadAndRejectBrokenIndex(t *testing.T) {
	i := Index{File: filepath.Join(t.TempDir(), "index.jsonl")}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(i.File, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const row = `{"id":"a","title":"测试","path":"a.md","text":"中文"}`
	for _, bad := range []string{"{", "{}", row + "\n" + row} {
		write(bad)
		if _, err := i.Load(); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	write(row)
	if _, err := i.Read("a"); err != nil {
		t.Fatal(err)
	}
	write("")
	if _, err := i.Read("a"); err == nil {
		t.Fatal("stale entry after refresh")
	}
}

func TestIndexRowsCache(t *testing.T) {
	i := Index{File: filepath.Join(t.TempDir(), "index.jsonl")}
	row := func(id string) string {
		return `{"id":"` + id + `","title":"测试","path":"` + id + `.md","text":"内容"}`
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(i.File, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(row("a"))
	if _, err := i.Load(); err != nil {
		t.Fatal(err)
	}
	before := indexReads.Load()
	for range 3 {
		if _, err := i.Load(); err != nil {
			t.Fatal(err)
		}
	}
	if got := indexReads.Load(); got != before {
		t.Fatalf("cache miss: reads %d -> %d", before, got)
	}
	write(row("b") + "\n" + row("c"))
	notes, err := i.Load()
	if err != nil || len(notes) != 2 {
		t.Fatal(notes, err)
	}
	if got := indexReads.Load(); got != before+1 {
		t.Fatalf("stat change must re-read, reads %d -> %d", before, got)
	}
	// Same size with a newer mtime must also invalidate.
	write(row("d") + "\n" + row("e"))
	future := time.Now().Add(time.Second)
	if err := os.Chtimes(i.File, future, future); err != nil {
		t.Fatal(err)
	}
	if _, err := i.Load(); err != nil {
		t.Fatal(err)
	}
	if got := indexReads.Load(); got != before+2 {
		t.Fatalf("mtime change must re-read, reads %d -> %d", before, got)
	}
}

func TestIndexRowsCacheConcurrent(t *testing.T) {
	i := Index{File: filepath.Join(t.TempDir(), "index.jsonl")}
	if err := os.WriteFile(i.File, []byte(`{"id":"a","title":"测试","path":"a.md","text":"内容"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				if _, err := i.Load(); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestRanking(t *testing.T) {
	i := Index{File: filepath.Join(t.TempDir(), "index.jsonl")}
	if err := os.WriteFile(i.File, []byte(`{"id":"a","title":"Java","path":"a.md","text":"缓存"}
{"id":"b","title":"经验","path":"b.md","text":"Java 缓存 并发"}`), 0600); err != nil {
		t.Fatal(err)
	}
	hits, err := i.Search("java 并发", "", 2)
	if err != nil || len(hits) != 2 || hits[0].ID != "b" {
		t.Fatal(hits, err)
	}
}

func TestRetrieve(t *testing.T) {
	i := Index{File: "../../testdata/sample.ndjson"}
	for _, tc := range []struct{ q, keys, scope, id string }{
		{"下次茶会在哪里，需要带什么？", "", "demo", "tea-001"},
		{"茶会地点", "", "java", ""},
		{"怎么判断任务完成？", "EOF 归档", "java", "zip-001"},
		{"木星的公转周期", "", "", ""},
	} {
		hits, e := i.Retrieve(tc.q, tc.keys, tc.scope)
		if e != nil || tc.id == "" && len(hits) != 0 || tc.id != "" && (len(hits) == 0 || hits[0].ID != tc.id) {
			t.Fatal(tc, hits, e)
		}
	}
}

type unavailable struct{}

func (unavailable) Scores(context.Context, string, []semantic.Doc) ([]float64, error) {
	return nil, errors.New("offline")
}
func TestHybridFallback(t *testing.T) {
	idx := Index{File: "../../testdata/sample.ndjson"}
	hits, e := idx.Hybrid(t.Context(), unavailable{}, "茶会", "", "demo")
	if e != nil || len(hits) != 1 || hits[0].ID != "tea-001" {
		t.Fatal(e, hits)
	}
}

type weakSimilarity struct{}

func (weakSimilarity) Scores(_ context.Context, _ string, d []semantic.Doc) ([]float64, error) {
	return make([]float64, len(d)), nil
}
func TestRejectIncidentalOverlap(t *testing.T) {
	idx := Index{File: "../../testdata/sample.ndjson"}
	hits, e := idx.Hybrid(t.Context(), weakSimilarity{}, "蓝色星球的公转周期", "", "demo")
	if e != nil || len(hits) != 0 {
		t.Fatal(e, hits)
	}
	hits, e = idx.Hybrid(t.Context(), weakSimilarity{}, "蓝色杯子", "", "demo")
	if e != nil || len(hits) != 1 {
		t.Fatal(e, hits)
	}
}

func TestSearchProjectKeepsDefaultScope(t *testing.T) {
	idx := Index{File: "../../testdata/sample.ndjson"}
	global, err := idx.Search("茶会", "", 3)
	if err != nil || len(global) != 1 {
		t.Fatal(global, err)
	}
	for _, project := range []string{"", "java"} {
		hits, err := idx.SearchProject("茶会", project, 3)
		if err != nil || len(hits) != 0 {
			t.Fatal(project, hits, err)
		}
	}
}
