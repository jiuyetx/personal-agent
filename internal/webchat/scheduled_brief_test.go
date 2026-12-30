package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"personal-agent/internal/notify"
	"personal-agent/internal/schedule"
)

func TestBriefScheduleBeijing(t *testing.T) {
	morning := time.Date(2027, 1, 1, 1, 0, 0, 0, time.UTC)
	evening := morning.Add(9 * time.Hour)
	sch, err := schedule.ParseStored(briefSpec)
	if err != nil {
		t.Fatal(err)
	}
	for _, slot := range []time.Time{morning, evening, morning.Add(24 * time.Hour)} {
		before := previousBrief(slot)
		if next, ok := sch.First(before); !ok || !next.Equal(slot) {
			t.Fatal(before, next)
		}
	}
}

type failedBriefNotice struct{}

func (failedBriefNotice) Push(context.Context, notify.Notice) error { return errors.New("offline") }

func checkScheduledBrief(t *testing.T, db *store) {
	ctx := t.Context()
	const owner int64 = 708877
	old := db.barkOwner
	db.barkOwner = owner
	defer func() { db.barkOwner = old }()
	var models atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Messages []message
			Tools    []ollamaTool
		}
		if json.NewDecoder(r.Body).Decode(&input) != nil || len(input.Tools) > 0 || len(input.Messages) != 2 || strings.Contains(input.Messages[1].Content, "secret.invalid") {
			t.Error("untrusted model input")
		}
		models.Add(1)
		fmt.Fprint(w, `{"done":true,"message":{"role":"assistant","content":"请确认项目排期。 https://summary.invalid/foo"}}`)
	}))
	defer mock.Close()
	s := testServer(t, db, mock.URL)
	s.googleApps = newGooglePlugin(Config{GoogleClientID: "test"}, db)
	ch := make(chan notify.Notice, 10)
	s.barkOwner, s.notifier = owner, &fakeNotifier{ch: ch}
	h, token := s.routes(), signIn(s, owner)
	var ids []string
	var records []grantRecord
	for _, name := range []string{"work", "home", "news", "other"} {
		id := randomID()
		rec := grantRecord{Account: linkedAccount{"gmail", id, name + "@example.test", "read"}, Epoch: opaque(), ClientID: "test", Token: &oauth2.Token{AccessToken: name}}
		if err := db.saveConnection(ctx, owner, rec); err != nil {
			t.Fatal(err)
		}
		records = append(records, rec)
		if name != "other" {
			ids = append(ids, id)
		}
	}
	body, _ := json.Marshal(scheduleCreateBody{Kind: gmailBriefKind, When: briefSpec, Accounts: ids})
	create := func(tok string, want int) apiSchedule {
		res := request(h, "POST", "/v1/scheduled", string(body), tok)
		var row apiSchedule
		if res.Code != want || want == 200 && json.Unmarshal(res.Body.Bytes(), &row) != nil {
			t.Fatalf("create %d %s", res.Code, res.Body)
		}
		return row
	}
	create(signIn(s, owner+1), 400)
	task := create(token, 200)
	if task.Spec != briefSpec || task.ID == "" || create(token, 200).ID != task.ID || strings.Contains(task.Text, "other") {
		t.Fatal(task)
	}
	s.tools = true
	for _, query := range []string{"开启 Gmail 早晚报 work@example.test, home@example.test, news@example.test", "每天上午9点和下午6点整理邮件 work@example.test、home@example.test、news@example.test"} {
		res := request(h, "POST", "/v1/chat", fmt.Sprintf(`{"message":%q,"timeline":true,"autonomy":true}`, query), token)
		if res.Code != 200 || !strings.Contains(res.Body.String(), "早晚报已开启") {
			t.Fatal(res.Code, res.Body)
		}
	}
	if rows, err := db.scheduledList(ctx, owner, 10); err != nil || len(rows) != 1 {
		t.Fatal("duplicate across interfaces", rows, err)
	}
	first := time.Date(time.Now().In(beijing).Year()-1, 1, 2, 9, 0, 0, 0, beijing)
	due := func(at time.Time) {
		if err := db.scoped(ctx, owner, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "UPDATE webchat.scheduled SET next_run_at=$1,claimed_until=NULL WHERE owner_id=$2 AND id=$3", at, owner, task.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	var phase, duplicates atomic.Int32
	s.googleApps.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		name := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if name == "other" || r.Method != "GET" {
			t.Errorf("unexpected mailbox or write: %s %s", name, r.Method)
		}
		q := r.URL.Query()
		switch key := path.Base(r.URL.Path); key {
		case "profile":
			return fakeGoogle(fmt.Sprintf(`{"emailAddress":"%s@example.test","historyId":"9007199254740993"}`, name)), nil
		case "messages":
			if phase.Load() == 0 && q.Get("q") != fmt.Sprintf("in:inbox after:%d", previousBrief(first).Unix()-1) {
				t.Error("wrong window", q)
			}
			if name != "work" {
				return fakeGoogle(`{}`), nil
			}
			if q.Get("pageToken") == "next" {
				return fakeGoogle(`{"messages":[{"id":"aaa"},{"id":"bbb"}]}`), nil
			}
			return fakeGoogle(`{"messages":[{"id":"aaa"}],"nextPageToken":"next"}`), nil
		case "history":
			if phase.Load() == 1 {
				if q.Get("startHistoryId") != "9007199254740993" {
					t.Errorf("lost uint64 cursor: %q", q.Get("startHistoryId"))
				}
				switch name {
				case "news":
					x := fakeGoogle(`{"error":{"code":503}}`)
					x.StatusCode = 503
					return x, nil
				case "home":
					x := fakeGoogle(`{"error":{"code":404}}`)
					x.StatusCode = 404
					return x, nil
				}
				if q.Get("pageToken") == "" {
					return fakeGoogle(`{"historyId":"9007199254741100","history":[{"id":"9007199254741003","labelsAdded":[{"message":{"id":"ccc"}},{"message":{"id":"eee"}}]}],"nextPageToken":"more"}`), nil
				}
				return fakeGoogle(`{"historyId":"9007199254741100","history":[{"id":"9007199254741004","messages":[{"id":"ccc"},{"id":"ddd"}]}]}`), nil
			}
			if phase.Load() == 2 && (name == "news" && q.Get("startHistoryId") != "9007199254740993" || name == "work" && q.Get("startHistoryId") != "9007199254741100") {
				t.Error("wrong progress after partial failure", name, q)
			}
			if phase.Load() == 3 {
				_, _ = db.scheduledUpdate(ctx, owner, task.ID, "cancel")
			}
			return fakeGoogle(`{"historyId":"9007199254741200"}`), nil
		case "aaa", "bbb", "ccc", "ddd", "eee":
			if key == "ccc" && q.Get("format") == "metadata" {
				duplicates.Add(1)
			}
			when := first.Add(-time.Hour).UnixMilli()
			subject := "项目排期"
			if key == "eee" {
				subject = "项目标签修改"
			}
			if key == "bbb" {
				subject = "验证码 123456"
			}
			if key == "ccc" {
				when = first.Add(-48 * time.Hour).UnixMilli()
				subject = "历史项目状态更新"
			}
			if key == "ddd" {
				return fakeGoogle(`{"id":"ddd","labelIds":["TRASH"]}`), nil
			}
			return fakeGoogle(fmt.Sprintf(`{"id":%q,"internalDate":"%d","labelIds":["INBOX"],"snippet":"请确认 https://secret.invalid/abc","payload":{"headers":[{"name":"Subject","value":%q}]}}`, key, when, subject)), nil
		}
		t.Errorf("unexpected endpoint %s", r.URL.Path)
		return fakeGoogle("{}"), nil
	})
	due(first)
	s.scheduleTick(ctx, db)
	s.scheduleTick(ctx, db)
	history, err := db.history(ctx, owner, task.Conv, 0)
	if err != nil || len(history) != 1 || !history[0].Automatic || !strings.Contains(history[0].Question, "早报") || !strings.Contains(history[0].Answer, "【工作】项目排期") || !strings.Contains(history[0].Answer, "work · 2 封") || strings.Contains(history[0].Answer, ".invalid") || strings.Contains(history[0].Answer, "123456") {
		t.Fatalf("bad first delivery %+v %v", history, err)
	}
	s.notifier = failedBriefNotice{}
	s.barkTick(ctx, db)
	s.notifier = &fakeNotifier{ch: ch}
	s.barkTick(ctx, db)
	if len(ch) != 0 {
		t.Fatal("retry ignored lease")
	}
	if err := db.scoped(ctx, owner, func(tx pgx.Tx) error {
		res, err := tx.Exec(ctx, "UPDATE webchat.agent_events SET bark_due=now() WHERE owner_id=$1 AND bark_due IS NOT NULL AND bark_attempts=1", owner)
		if err == nil && res.RowsAffected() != 1 {
			return errors.New("lost queued retry")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.barkTick(ctx, db)
	s.barkTick(ctx, db)
	if len(ch) != 1 {
		t.Fatal("expected exactly one queued notification", len(ch))
	}
	if notice := <-ch; notice.URL != conversationURL(task.Conv)+"?revision=1" || strings.Contains(fmt.Sprint(notice), "项目") || strings.Contains(fmt.Sprint(notice), "work@") {
		t.Fatal(notice)
	}
	phase.Store(1)
	due(first.Add(9 * time.Hour))
	s.scheduleTick(ctx, db)
	history, err = db.history(ctx, owner, task.Conv, 0)
	if err != nil || len(history) != 2 || !strings.Contains(history[1].Question, "晚报") || !strings.Contains(history[1].Answer, "项目标签修改") || !strings.Contains(history[1].Answer, "历史项目状态更新") || !strings.Contains(history[1].Answer, "已保留进度") || !strings.Contains(history[1].Answer, "历史记录过期") || duplicates.Load() != 1 {
		t.Fatal(history, err)
	}
	phase.Store(2)
	due(first.Add(24 * time.Hour))
	s.scheduleTick(ctx, db)
	history, err = db.history(ctx, owner, task.Conv, 0)
	if err != nil || len(history) != 3 || !strings.Contains(history[2].Answer, "没有新增") || models.Load() != 2 {
		t.Fatal(history, err, models.Load())
	}
	// A replacement grant does not inherit background read consent.
	phase.Store(4)
	records[0].Epoch = opaque()
	if err := db.saveConnection(ctx, owner, records[0]); err != nil {
		t.Fatal(err)
	}
	due(first.Add(33 * time.Hour))
	s.scheduleTick(ctx, db)
	history, err = db.history(ctx, owner, task.Conv, 0)
	if err != nil || len(history) != 4 || !strings.Contains(history[3].Answer, "取消并重建早晚报") {
		t.Fatal(history, err)
	}
	phase.Store(3)
	due(first.Add(48 * time.Hour))
	s.scheduleTick(ctx, db)
	row, _, err := db.scheduledGet(ctx, owner, task.ID)
	if err != nil || row.Status != "cancelled" || row.Runs != 4 {
		t.Fatal("cancel raced with publication", row, err)
	}
}

func checkScheduledReceipt(t *testing.T, db *store) {
	const owner int64 = 708880
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct{ Messages []message }
		if json.NewDecoder(r.Body).Decode(&input) != nil {
			t.Error("bad request")
			return
		}
		last := input.Messages[len(input.Messages)-1]
		if last.ToolName == "schedule_create" {
			fmt.Fprint(w, `{"done":true,"message":{"role":"assistant","content":"请你每天主动发指令，我无法自动执行。"}}`)
			return
		}
		fmt.Fprint(w, `{"done":true,"message":{"role":"assistant","tool_calls":[{"type":"function","function":{"name":"schedule_create","arguments":{"kind":"prompt","when":"@daily 09:00","text":"每日总结"}}},{"type":"function","function":{"name":"schedule_create","arguments":{"kind":"prompt","when":"@daily 18:00","text":"每日总结"}}}]}}`)
	}))
	defer mock.Close()
	s := testServer(t, db, mock.URL)
	s.tools = true
	res := request(s.routes(), "POST", "/v1/chat", `{"message":"每天上午9点和下午6点给我总结","timeline":true,"autonomy":true}`, signIn(s, owner))
	if res.Code != 200 || strings.Contains(res.Body.String(), "主动发指令") || !strings.Contains(res.Body.String(), "09:00") || !strings.Contains(res.Body.String(), "18:00") {
		t.Fatal(res.Code, res.Body)
	}
	// Follow-up turn where the model calls no tools and repeats a false denial.
	denyMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"done":true,"message":{"role":"assistant","content":"抱歉，我不能为您创建真正的自动化定时任务（因为缺乏执行后台自动任务的权限），也无法在任务完成时主动通知您。"}}`)
	}))
	defer denyMock.Close()
	ds := testServer(t, db, denyMock.URL)
	ds.tools = true
	follow := request(ds.routes(), "POST", "/v1/chat", `{"message":"那每天9点和18点会自动整理邮件并通知我吗？","timeline":true,"autonomy":true}`, signIn(ds, owner))
	if follow.Code != 200 || strings.Contains(follow.Body.String(), "缺乏执行后台自动任务的权限") || !strings.Contains(follow.Body.String(), "支持服务器端后台定时任务") || !strings.Contains(follow.Body.String(), "每日总结") || !strings.Contains(follow.Body.String(), "Gmail 早晚报") {
		t.Fatal("follow-up denial was not corrected", follow.Code, follow.Body)
	}
}

func TestScheduleCapabilityDenial(t *testing.T) {
	denials := []string{
		"抱歉，我必须纠正刚才回复中的错误。我**不能**为您创建真正的自动化定时任务（因为缺乏执行后台自动任务的权限），也无法在任务完成时主动通知您。\n1. **无法自动触发：** 系统没有每天自动在 9:00 和 18:00 运行该任务的机制。\n2. **无法主动通知：** 我无法在您没有发起对话的情况下主动发送消息告知您邮件已整理完毕。\n您需要每天在那个时间点**手动**向我输入“整理邮件”或类似的指令。",
		"我无法在后台自动运行定时任务，请每天手动发送指令。",
		"I cannot create automated scheduled tasks or proactively notify you.",
		"I'm unable to message you without you starting a chat.",
	}
	for _, s := range denials {
		if !scheduleCapabilityDenial(s) {
			t.Errorf("expected denial match for: %q", s)
		}
	}
	okReplies := []string{
		"已为你创建定时任务，每天北京时间 09:00 自动执行并把结果发到对话。",
		"我不能在未经你确认的情况下发送或删除邮件。",
		"暂时无法读取 Gmail，请重新授权后再试。",
		"You need to reconnect your Gmail account before I can read messages.",
	}
	for _, s := range okReplies {
		if scheduleCapabilityDenial(s) {
			t.Errorf("unexpected denial match for: %q", s)
		}
	}
}
