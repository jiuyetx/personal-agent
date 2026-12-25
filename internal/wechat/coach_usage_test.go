package wechat

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"personal-agent/internal/diagnosis"
	"personal-agent/internal/postgres"
)

func TestCoachUsagePostgres(t *testing.T) {
	db, err := postgres.Open(t.Context(), learningTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	at := w12Day(18, 15)
	e := newW12Trial(t, db, w12Scenario{ID: "usage", Profile: "fail"})
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Swap(false) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"ret":0}`)
	}))
	defer server.Close()
	e.b.Account.Base = server.URL
	flush := func(stamp time.Time) {
		t.Helper()
		if err := e.b.flush(t.Context(), stamp); err != nil {
			t.Fatal(err)
		}
	}
	e.mustSend("/coach 45", at, "草稿")
	e.mustSend("/coach stats", at, "暂无数据")
	fail.Store(true)
	flush(at)
	if e.b.CoachUsage["go"] != nil {
		t.Fatal("failed attempt counted as displayed")
	}
	flush(at.Add(5 * time.Second))
	if len(e.b.Pending) != 0 {
		t.Fatal("not all messages delivered")
	}
	if err := e.b.startLearning(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	id := e.b.CoachProposals["go"].Options[0].ID
	e.mustSend("/coach choose "+id+" a", at.Add(10*time.Second), "待确认")
	e.mustSend("/coach choose "+id+" b", at.Add(11*time.Second), "待确认")
	e.mustSend("/approve "+id+" track", at.Add(20*time.Second), "已确认")
	e.mustSend("/approve "+id+" track", at.Add(21*time.Second), "已确认")
	e.mustSend("/coach 30", at.Add(30*time.Second), "草稿")
	flush(at.Add(30 * time.Second))
	id = e.b.CoachProposals["go"].Options[0].ID
	e.mustSend("/coach skip "+id+" 时间", at.Add(40*time.Second), "已跳过")
	e.mustSend("/coach skip "+id+" 时间", at.Add(41*time.Second), "没有可跳过")
	e.mustSend("/project private", at.Add(42*time.Second), "private")
	e.mustSend("/coach stats", at.Add(43*time.Second), "暂无数据")
	e.mustSend("/project go", at.Add(44*time.Second), "go")
	e.mustSend("/coach stats", at.Add(45*time.Second), "已送达 2 份，已选择 1 份，已确认 1 份")
	w11Expect(t, e.b.coachStats(), "1/2（50.0%）", "15.0 秒", "时间 1")
	flush(at.Add(46 * time.Second))

	// Abandon the first of two fragments, then acknowledge the second.
	p := newCoachProposal("go", at, diagnosis.Recommend(30, nil, nil, true))
	e.b.queueCoach(strings.Repeat("测", 1001), "ctx", &reviewCitationGuard{Project: "go", Evaluation: true}, &p, at)
	e.b.Pending[0].Attempts = 4
	fail.Store(true)
	flush(at.Add(time.Minute))
	if e.b.CoachUsage["go"].Shown != 2 {
		t.Fatal("partial delivery counted as displayed")
	}
}
