package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestInterestDailyTimeAndNovelty(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	spec, next, err := interestDailySchedule("", now)
	if err != nil || spec != "0 8 * * *" || next.In(beijing).Hour() != 8 {
		t.Fatal(spec, next, err)
	}
	for _, bad := range []string{"every 1h", "@daily 8:00", "@daily 24:00", "0 8 * * *", "@daily 08:99"} {
		if _, _, err := interestDailySchedule(bad, now); err == nil {
			t.Fatal(bad)
		}
	}
	p := newInterestProgress()
	var ready []interestItem
	for i := 0; i < 4; i++ {
		id := fmt.Sprint(i)
		p.Authors[id] = now
		ready = append(ready, interestItem{topic: "港卡", identity: id, keys: []string{id}})
	}
	// The group limit also applies when reserving a new author.
	ready = []interestItem{{topic: "求职", identity: "job1", keys: []string{"1"}}, {topic: "求职", identity: "job2", keys: []string{"2"}}, {topic: "AI 工程", identity: "old1", keys: []string{"3"}}, {topic: "AI 工程", identity: "old2", keys: []string{"4"}}, {topic: "AI 工程", identity: "old3", keys: []string{"5"}}, {topic: "AI 工程", identity: "new", keys: []string{"6"}}}
	for _, id := range []string{"old1", "old2", "old3"} {
		p.Authors[id] = now
	}
	chosen := reserveInterestNovelty(ready, nil, p)
	if len(chosen) != 5 || chosen[4].identity != "new" {
		t.Fatalf("novelty %+v", chosen)
	}
	if got := reserveInterestNovelty(ready[:5], nil, p); len(got) != 4 {
		t.Fatalf("slot not reserved %d", len(got))
	}
}

func checkScheduledInterest(t *testing.T, db *store, dsn string, key []byte) {
	t.Helper()
	ctx := t.Context()
	owner := int64(708912)
	oldBarkOwner := db.barkOwner
	db.barkOwner = owner
	defer func() { db.barkOwner = oldBarkOwner }()
	src := interestSource{"AI", "author", []string{"github.com"}}
	grant := interestGrant{Owner: owner, Sources: []interestSource{src}}
	now := time.Now()
	date := now.In(beijing).Format("2006-01-02 15:04")
	index, _ := json.Marshal([]any{[]any{9001, "AI", "author", date, "Agent 上下文压缩"}})
	detail, _ := json.Marshal([]string{"https://github.com/example/agent", "Agent 的上下文压缩后仍然可以检索原始对话用于核查。"})
	reader := &interestReader{grants: map[int64]interestGrant{owner: grant}, check: func(context.Context, bool) (time.Time, error) { return time.Now(), nil }, linkOK: func(context.Context, string) bool { return true }, read: func(j bool, id string, _ int64) ([]byte, error) {
		if j {
			return []byte(`[]`), nil
		}
		if id == "" {
			return index, nil
		}
		if id == "9001" {
			return detail, nil
		}
		return nil, errInterest
	}}
	s := testServer(t, db, "")
	s.interest = reader
	h := s.routes()
	tok := signIn(s, owner)
	other := signIn(s, owner+1)
	body := `{"kind":"interest_brief","when":"@daily 08:00"}`
	if r := request(h, "POST", "/v1/scheduled", body, other); r.Code != 403 {
		t.Fatalf("unauthorized %d %s", r.Code, r.Body)
	}
	res := request(h, "POST", "/v1/scheduled", body, tok)
	if res.Code != 200 {
		t.Fatalf("create %d %s", res.Code, res.Body)
	}
	var task apiSchedule
	if json.Unmarshal(res.Body.Bytes(), &task) != nil || task.Kind != interestBriefKind {
		t.Fatal(res.Body)
	}
	if r := request(h, "POST", "/v1/scheduled", `{"kind":"interest_brief","include_jobs":true}`, tok); r.Code != 403 {
		t.Fatalf("jobs grant %d", r.Code)
	}
	if r := request(h, "POST", "/v1/scheduled", body, tok); r.Code != 409 {
		t.Fatalf("duplicate task %d", r.Code)
	}
	if r := request(h, "POST", "/v1/interest-preview", `{"days":0,"jobs":true}`, tok); r.Code != 400 {
		t.Fatalf("jobs not granted %d", r.Code)
	}
	if r := request(h, "POST", "/v1/scheduled/"+task.ID, `{"action":"pause"}`, other); r.Code != 404 {
		t.Fatalf("cross user pause %d", r.Code)
	}
	due := func() schedRow {
		at := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
		if err := db.scoped(ctx, owner, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "UPDATE webchat.scheduled SET next_run_at=$3,claimed_until=NULL WHERE owner_id=$1 AND id=$2", owner, task.ID, at)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		row, _, err := db.scheduledGet(ctx, owner, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	first := due()
	regular, err := db.scheduledCreate(ctx, owner, "reminder", "0 8 * * *", randomID(), "合成提醒", time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	normalClaims, err := db.claimScheduled(ctx, 16)
	if err != nil {
		t.Fatal(err)
	}
	foundRegular := false
	for _, c := range normalClaims {
		if c.Owner == owner && c.ID == task.ID {
			t.Fatal("interest claim entered Gmail queue")
		}
		if c.Owner == owner && c.ID == regular.ID {
			foundRegular = true
		}
	}
	if !foundRegular {
		t.Fatal("normal task not claimed independently")
	}
	if _, err = db.scheduledUpdate(ctx, owner, regular.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.scheduledReschedule(ctx, owner, task.ID, "every 1h", time.Now().Add(time.Hour)); !errors.Is(err, errInvalid) {
		t.Fatalf("invalid reschedule %v", err)
	}
	before, err := db.interestState(ctx, owner, first)
	if err != nil {
		t.Fatal(err)
	}
	preview := request(h, "POST", "/v1/interest-preview", `{"days":0}`, tok)
	if preview.Code != 200 {
		t.Fatalf("preview %d %s", preview.Code, preview.Body)
	}
	afterPreview, err := db.interestState(ctx, owner, first)
	if err != nil || !reflect.DeepEqual(before, afterPreview) {
		t.Fatal("preview consumed progress", err)
	}
	// Two schedulers cannot claim the same slot concurrently.
	var claims sync.WaitGroup
	var lock sync.Mutex
	found := 0
	for range 2 {
		claims.Add(1)
		go func() {
			defer claims.Done()
			rows, e := db.claimInterestScheduled(ctx, 16)
			if e != nil {
				t.Error(e)
				return
			}
			lock.Lock()
			defer lock.Unlock()
			for _, claim := range rows {
				if claim.Owner == owner && claim.ID == task.ID {
					found++
				}
			}
		}()
	}
	claims.Wait()
	if found != 1 {
		t.Fatalf("claimed %d times", found)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); s.fireScheduled(ctx, db, owner, task.ID) }()
	}
	wg.Wait()
	history, err := db.history(ctx, owner, task.Conv, 0)
	if err != nil || len(history) != 1 {
		t.Fatalf("duplicate delivery %+v %v", history, err)
	}
	if !strings.Contains(history[0].Answer, "上下文压缩") {
		t.Fatal(history[0].Answer)
	}
	next, _, err := db.scheduledGet(ctx, owner, task.ID)
	if err != nil || next.Runs != 1 || next.InterestChecked == nil || next.InterestProblem {
		t.Fatalf("progress %+v %v", next, err)
	}
	reopened, err := openStore(ctx, dsn, key)
	if err != nil {
		t.Fatal(err)
	}
	state, err := reopened.interestState(ctx, owner, next)
	reopened.db.Close()
	if err != nil || len(state.Seen) == 0 {
		t.Fatalf("restart progress %+v %v", state, err)
	}
	fake := interestItem{topic: "AI 工程", title: "sample", summary: "sample", evidence: true, identity: "x", keys: []string{"x"}, record: interestRecord{source: src.key(), id: "42", link: "https://github.com/example/x", at: now}}
	if err = s.commitInterest(ctx, db, owner, first, &grant, newInterestProgress(), interestSnapshot{checked: map[string]time.Time{src.key(): now}}, []interestItem{fake}, next.NextRunAt, false); !errors.Is(err, errConflict) {
		t.Fatalf("retry accepted %v", err)
	}
	_ = due()
	s.fireScheduled(ctx, db, owner, task.ID)
	after, _, err := db.scheduledGet(ctx, owner, task.ID)
	if err != nil || after.Runs != 2 || after.InterestChecked == nil {
		t.Fatalf("empty period %+v %v", after, err)
	}
	history, err = db.history(ctx, owner, task.Conv, 0)
	if err != nil || len(history) != 1 {
		t.Fatal("empty delivery", err, len(history))
	}
	pausedSlot := due()
	device := randomID()
	eventIDForQueue := randomID()
	if err = db.replaceSession(ctx, "", s.auth.digest(tok), owner); err != nil {
		t.Fatal(err)
	}
	if err = db.scoped(ctx, owner, func(tx pgx.Tx) error {
		token := db.aead.Seal(nil, nil, []byte(strings.Repeat("a", 64)), pushBinding(owner, device))
		_, err := tx.Exec(ctx, "SELECT webchat.register_push_device($1,$2,$3,$4)", device, s.auth.digest(tok), "sandbox", token)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	db.barkOwner = 0
	if err = db.scoped(ctx, owner, func(tx pgx.Tx) error {
		return db.recordAgentEvent(ctx, tx, owner, eventIDForQueue, false, true, agentEvent{Outcome: "interest_brief", ScheduleID: task.ID, Target: task.Conv, TargetKind: "turn", Revision: 1})
	}); err != nil {
		t.Fatal(err)
	}
	db.barkOwner = owner
	barkID := eventID("interest-brief", fmt.Sprintf("%s/%d", task.ID, first.NextRunAt.UnixMicro()))
	if err = db.scoped(ctx, owner, func(tx pgx.Tx) error {
		if _, e := tx.Exec(ctx, "UPDATE webchat.agent_events SET bark_attempts=1 WHERE owner_id=$1 AND id=$2", owner, barkID); e != nil {
			return e
		}
		_, e := tx.Exec(ctx, "UPDATE webchat.push_queue SET lease='synthetic-lease' WHERE owner_id=$1 AND event_id=$2", owner, eventIDForQueue)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	event := agentEvent{Outcome: "interest_brief", ScheduleID: task.ID}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.withInterestNotice(ctx, db, owner, event, func(context.Context) { close(entered); <-release })
	}()
	<-entered
	paused := make(chan error, 1)
	go func() { _, e := db.scheduledUpdate(ctx, owner, task.ID, "pause"); paused <- e }()
	select {
	case e := <-paused:
		t.Fatalf("pause overtook in-flight notice: %v", e)
	case <-time.After(60 * time.Millisecond):
	}
	close(release)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if err = <-paused; err != nil {
		t.Fatal(err)
	}
	sent := false
	if err = s.withInterestNotice(ctx, db, owner, event, func(context.Context) { sent = true }); !errors.Is(err, errDenied) || sent {
		t.Fatal("paused notice sent", err)
	}
	var queued int
	if err = db.scoped(ctx, owner, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM webchat.push_queue WHERE owner_id=$1 AND event_id=$2", owner, eventIDForQueue).Scan(&queued)
	}); err != nil || queued != 0 {
		t.Fatalf("queued after pause=%d err=%v", queued, err)
	}
	var pending int
	if err = db.scoped(ctx, owner, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM webchat.agent_events WHERE owner_id=$1 AND interest_schedule_id=$2 AND bark_due IS NOT NULL", owner, task.ID).Scan(&pending)
	}); err != nil || pending != 0 {
		t.Fatalf("paused pending=%d err=%v", pending, err)
	}
	if err = s.commitInterest(ctx, db, owner, pausedSlot, &grant, state, interestSnapshot{checked: map[string]time.Time{src.key(): now}}, []interestItem{fake}, after.NextRunAt, false); !errors.Is(err, errConflict) {
		t.Fatalf("paused delivery %v", err)
	}
	moved := request(h, "POST", "/v1/scheduled/"+task.ID, `{"action":"reschedule","when":"@daily 09:30"}`, tok)
	if moved.Code != 200 || !strings.Contains(moved.Body.String(), `"status":"paused"`) {
		t.Fatalf("paused reschedule %d %s", moved.Code, moved.Body)
	}
	if _, err = db.scheduledUpdate(ctx, owner, task.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	for _, claim := range []interestNoticeClaim{{event: barkID, attempt: 1, bark: true}, {event: eventIDForQueue, device: device, lease: "synthetic-lease"}} {
		sent = false
		if err = s.withInterestNotice(ctx, db, owner, event, func(context.Context) { sent = true }, claim); !errors.Is(err, errDenied) || sent {
			t.Fatal("stale claim sent after pause/resume", err)
		}
	}
	third := due()
	inFlight, err := db.interestState(ctx, owner, third)
	if err != nil {
		t.Fatal(err)
	}
	inFlight.Jobs["uncommitted"] = "must-not-save"
	delete(reader.grants, owner)
	if err = s.commitInterest(ctx, db, owner, third, &grant, inFlight, interestSnapshot{checked: map[string]time.Time{src.key(): now}}, []interestItem{fake}, third.NextRunAt.Add(24*time.Hour), false); err != nil {
		t.Fatal(err)
	}
	revoked, _, err := db.scheduledGet(ctx, owner, task.ID)
	if err != nil || !revoked.InterestProblem || revoked.Runs != 3 {
		t.Fatalf("grant revoked %+v %v", revoked, err)
	}
	history, err = db.history(ctx, owner, task.Conv, 0)
	if err != nil || len(history) != 1 {
		t.Fatal("revoked delivery", third, err)
	}
	retained, err := db.interestState(ctx, owner, revoked)
	if err != nil || retained.Jobs["uncommitted"] != "" {
		t.Fatal("revocation saved in-flight progress", err)
	}
	reader.grants[owner] = grant
	cancelledSlot := due()
	if _, err = db.scheduledUpdate(ctx, owner, task.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	if err = s.commitInterest(ctx, db, owner, cancelledSlot, &grant, state, interestSnapshot{checked: map[string]time.Time{src.key(): now}}, []interestItem{fake}, after.NextRunAt, false); !errors.Is(err, errConflict) {
		t.Fatalf("cancelled delivery %v", err)
	}
	var events int
	if err = db.scoped(ctx, owner, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM webchat.agent_events WHERE owner_id=$1", owner).Scan(&events)
	}); err != nil || events != 2 {
		t.Fatalf("delivery events=%d err=%v", events, err)
	}
	if pushBody("interest_brief") != "个人兴趣简报已生成。" {
		t.Fatal("notification leaked content")
	}
	bad, err := db.createScheduledPayload(ctx, owner, interestBriefKind, "0 8 * * *", randomID(), schedPayload{Text: "", Interest: &grant}, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	s.fireScheduled(ctx, db, owner, bad.ID)
	bad, _, err = db.scheduledGet(ctx, owner, bad.ID)
	if err != nil || bad.Status != "failed" || !bad.InterestProblem {
		t.Fatalf("corrupt metadata %+v %v", bad, err)
	}
	if err = db.scoped(ctx, owner, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM webchat.agent_events WHERE owner_id=$1", owner).Scan(&events)
	}); err != nil || events != 2 {
		t.Fatal("corrupt metadata generated a notification", events, err)
	}
}

func checkInterestPartialFailure(t *testing.T, db *store) {
	t.Helper()
	ctx := t.Context()
	owner := int64(708913)
	a := interestSource{"AI", "one", []string{"github.com"}}
	b := interestSource{"AI", "two", []string{"github.com"}}
	grant := interestGrant{Owner: owner, Sources: []interestSource{a, b}}
	date := time.Now().In(beijing).Format("2006-01-02 15:04")
	index, _ := json.Marshal([]any{[]any{9101, "AI", "one", date, "Agent 甲上下文压缩"}, []any{9102, "AI", "two", date, "Agent 乙上下文压缩"}})
	bodyA, _ := json.Marshal([]string{"https://github.com/one/agent", "Agent 的上下文压缩后可以检索原始历史并核对细节。"})
	bodyB, _ := json.Marshal([]string{"https://github.com/two/agent", "Agent 的上下文压缩后可以检查任务记录与重要约束。"})
	failA, failB := true, false
	linkAvailable := false
	reader := &interestReader{grants: map[int64]interestGrant{owner: grant}, check: func(context.Context, bool) (time.Time, error) { return time.Now(), nil }, linkOK: func(context.Context, string) bool { return linkAvailable }, read: func(_ bool, id string, _ int64) ([]byte, error) {
		switch id {
		case "":
			return index, nil
		case "9101":
			if !failA {
				return bodyA, nil
			}
		case "9102":
			if !failB {
				return bodyB, nil
			}
		}
		return nil, errInterest
	}}
	s := testServer(t, db, "")
	s.interest = reader
	row, err := db.createScheduledPayload(ctx, owner, interestBriefKind, "0 8 * * *", randomID(), schedPayload{Text: "个人兴趣简报", Interest: &grant}, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	fire := func() schedRow {
		s.fireScheduled(ctx, db, owner, row.ID)
		x, _, err := db.scheduledGet(ctx, owner, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	due := func() {
		if err := db.scoped(ctx, owner, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "UPDATE webchat.scheduled SET next_run_at=now()-interval '1 minute' WHERE owner_id=$1 AND id=$2", owner, row.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	blocked := fire()
	if history, err := db.history(ctx, owner, row.Conv, 0); err != nil && !errors.Is(err, errMissing) || len(history) != 0 {
		t.Fatal("failed link generated a message or history failed", err)
	}
	if blocked.Runs != 1 {
		t.Fatal("failed link did not advance successful source check")
	}
	linkAvailable = true
	due()
	first := fire()
	state, err := db.interestState(ctx, owner, first)
	if err != nil || !state.Checked[a.key()].IsZero() || state.Checked[b.key()].IsZero() || !first.InterestProblem {
		t.Fatalf("first partial %+v %v", state, err)
	}
	firstB := state.Checked[b.key()]
	failA = false
	failB = true
	due()
	second := fire()
	state, err = db.interestState(ctx, owner, second)
	if err != nil || state.Checked[a.key()].IsZero() || !state.Checked[b.key()].Equal(firstB) {
		t.Fatalf("retry partial %+v %v", state, err)
	}
	history, err := db.history(ctx, owner, row.Conv, 0)
	if err != nil || len(history) != 2 {
		t.Fatalf("partial messages %d %v", len(history), err)
	}
	beforeA := state.Checked[a.key()]
	failA = true
	due()
	third := fire()
	state, err = db.interestState(ctx, owner, third)
	if err != nil || !third.InterestProblem || !state.Checked[a.key()].Equal(beforeA) || !state.Checked[b.key()].Equal(firstB) {
		t.Fatalf("complete failure %+v %v", state, err)
	}
	history, err = db.history(ctx, owner, row.Conv, 0)
	if err != nil || len(history) != 2 {
		t.Fatal("all failed must not write a message")
	}
	response := request(s.routes(), "GET", "/v1/scheduled", "", signIn(s, owner))
	if response.Code != 200 || !strings.Contains(response.Body.String(), "skip_reasons") || strings.Contains(response.Body.String(), "/var/lib") {
		t.Fatalf("missing or unsafe failure details %d %s", response.Code, response.Body)
	}
}

func TestInterestJobBaselineAndPending(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, beijing)
	job := func(id, title string) interestRecord {
		return interestRecord{jobsSource, id, title, "腾讯 · 深圳 · AI 应用", "https://careers.tencent.com/jobdesc.html?postId=" + id, now.Add(-24 * time.Hour)}
	}
	a, b, c := job("1", "AI工程师甲"), job("2", "AI工程师乙"), job("3", "AI工程师丙")
	snapshot := func(rows ...interestRecord) interestSnapshot {
		return interestSnapshot{records: rows, checked: map[string]time.Time{jobsSource: now}, reasons: map[string]int{}}
	}
	p := newInterestProgress()
	initial := prepareInterest(snapshot(a, b, c), &p, now)
	if len(initial) != 3 || len(p.Jobs) != 3 {
		t.Fatalf("initial %d %+v", len(initial), p)
	}
	p.Checked[jobsSource] = now
	for _, item := range initial[:2] {
		delete(p.PendingJobs, interestKey("job-id", item.record.id))
		p.Seen[interestJobVersion(item.record)] = now
	}
	if got := prepareInterest(snapshot(a, b, c), &p, now.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("unselected stock treated as new %d", len(got))
	}
	changed := b
	changed.title = "AI工程师乙升级"
	d := job("4", "AI工程师丁")
	got := prepareInterest(snapshot(a, changed, c, d), &p, now.Add(time.Hour))
	if len(got) != 2 || len(p.PendingJobs) != 2 {
		t.Fatalf("new or changed %d %+v", len(got), p.PendingJobs)
	}
	delete(p.PendingJobs, interestKey("job-id", d.id))
	p.Seen[interestJobVersion(d)] = now
	got = prepareInterest(snapshot(a, changed, c, d), &p, now.Add(2*time.Hour))
	if len(got) != 1 || got[0].record.id != b.id {
		t.Fatalf("pending job lost or repeated %+v", got)
	}
	got = prepareInterest(snapshot(a, c, d), &p, now.Add(3*time.Hour))
	if len(got) != 0 || len(p.PendingJobs) != 0 {
		t.Fatalf("removed job recommended %+v", got)
	}
}
