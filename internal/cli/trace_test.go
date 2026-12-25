package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"personal-agent/internal/knowledge"
	"personal-agent/internal/observe"
)

func TestTraceLocalSearch(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	ctx, e := observe.WithJournal(t.Context(), dir)
	if e != nil {
		t.Fatal(e)
	}
	var out bytes.Buffer
	app := App{Index: knowledge.Index{File: "../../testdata/sample.ndjson"}, Out: &out, Limit: 3}
	if e = app.Execute(ctx, "/search 茶会"); e != nil {
		t.Fatal(e)
	}
	out.Reset()
	if e = app.Execute(ctx, "/trace"); e != nil || !strings.Contains(out.String(), "knowledge") || !strings.Contains(out.String(), "状态 200") {
		t.Fatal(e, out.String())
	}
	out.Reset()
	if e = app.Execute(ctx, "/trace stats"); e != nil || !strings.Contains(out.String(), "最近 1 条") {
		t.Fatal(e, out.String())
	}
	files, _ := os.ReadDir(dir)
	for _, file := range files {
		data, e := os.ReadFile(filepath.Join(dir, file.Name()))
		if e != nil || bytes.Contains(data, []byte("茶会")) || bytes.Contains(data, []byte("sample.ndjson")) {
			t.Fatal("private data in journal")
		}
	}
	out.Reset()
	if e = app.Execute(t.Context(), "/trace"); e != nil || !strings.Contains(out.String(), "未启用") {
		t.Fatal(e, out.String())
	}
}
