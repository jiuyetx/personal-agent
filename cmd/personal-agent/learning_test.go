package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestLearningWeekCLI(t *testing.T) {
	now := time.Date(2026, time.December, 23, 0, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	args := []string{"week", "2026-12-14"}
	if err := runLearningWeek(&out, args, "../../testdata/learning-events.ndjson", "local", "go", now); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"2026-12-14 至 2026-12-20", "原截止前完成 6/10（60.0%）",
		"已完成 8/10（80.0%）", "逾期补完 2 项", "曾顺延 3/10（30.0%），共顺延 4 次",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, out.String())
		}
	}
	out.Reset()
	if err := runLearningWeek(&out, args, "../../testdata/learning-events.ndjson", "other", "go", now); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "无可重放的学习记录") {
		t.Fatal(out.String())
	}
}

func TestReadLearningEventsRejectsBrokenRecords(t *testing.T) {
	for _, data := range []string{"\n{", "\n{} {}", "\n{\"invented\":42}", "\nnull"} {
		_, err := readLearningEvents(strings.NewReader(data))
		if err == nil || !strings.Contains(err.Error(), "第 2 行") {
			t.Errorf("input %q, error = %v", data, err)
		}
	}
}
