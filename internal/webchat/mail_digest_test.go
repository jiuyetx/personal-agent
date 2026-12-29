package webchat

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"personal-agent/internal/notify"
)

func TestNextDigestBeijing(t *testing.T) {
	at := time.Date(2027, 1, 1, 0, 30, 0, 0, time.UTC)
	for _, tc := range []struct{ now, want time.Time }{
		{at.Add(-time.Hour), at}, {at, at}, {at.Add(time.Second), at.Add(24 * time.Hour)},
	} {
		got := nextDigest(tc.now)
		if !got.Equal(tc.want) || got.Hour() != 8 || got.Minute() != 30 {
			t.Fatal(tc.now, got)
		}
	}
}

func TestDigestBoundariesAndFallback(t *testing.T) {
	end := nextDigest(time.Now())
	start := end.Add(-24 * time.Hour).UnixMilli()
	var p digestProgress
	s := testServer(t, nil, "")
	s.dailyLimit = 1 // no model call, deterministic fallback
	j := digestJob{cutoff: end, owner: 1}
	if report := s.digestReport(t.Context(), j, "me@example.test", p, nil); !strings.Contains(report.Answer, "没有新邮件") {
		t.Fatal(report)
	}
	p.add(mailPage{Next: "more", Items: []mailRow{
		{ID: "early", Received: start - 1, Inbox: true}, {ID: "late", Received: end.UnixMilli(), Inbox: true},
		{ID: "archived", Received: start, Inbox: false},
		{ID: "first", Received: start, Inbox: true, Priority: "高", Category: "安全", Subject: "验证码 987654"},
	}}, end)
	for i := range 30 {
		p.add(mailPage{Items: []mailRow{{ID: fmt.Sprint(i), Received: start + 1, Inbox: true, Priority: "低", Category: "推广"}}}, end)
	}
	p.add(mailPage{Items: []mailRow{
		{ID: "first", Received: start, Inbox: true, Priority: "高", Category: "安全"},
		{ID: "last", Received: end.UnixMilli() - 1, Inbox: true, Unread: true, Priority: "高", Category: "求职", Subject: "[面试邀请](malicious)"},
	}}, end)
	if len(p.Seen) != 32 || p.High != 2 || p.Unread != 1 || len(p.Highlights) != digestHighlights || p.Counts["推广"] != 30 {
		t.Fatal(p)
	}
	r := s.digestReport(t.Context(), j, "me@example.test", p, nil)
	if !strings.Contains(r.Answer, "面试邀请") || !strings.Contains(r.Answer, "模型暂不可用") || strings.Contains(r.Answer, "987654") || strings.Contains(r.Answer, "](") {
		t.Fatal(r)
	}
}

func TestDigestCarryAndLinks(t *testing.T) {
	items := []digestItem{
		{ID: "m1", Thread: "t1", Subject: "面试邀请", Category: "求职", Priority: "高", Unread: true},
		{ID: "m2", Thread: "t2", Subject: "已读的重要邮件", Category: "工作", Priority: "高"},
		{ID: "m3", Thread: "t3", Subject: "普通未读", Category: "资讯", Priority: "中", Unread: true},
		{ID: "m4", Subject: "无线程号", Category: "其他", Priority: "高", Unread: true},
	}
	carry := digestCarry(items)
	if len(carry) != 2 || carry[0].ID != "m1" || carry[1].ID != "m4" {
		t.Fatal("carry selection", carry)
	}
	if line := digestLine(items[0]); !strings.Contains(line, "[面试邀请](https://mail.google.com/mail/u/0/#all/t1)") {
		t.Fatal("missing gmail link", line)
	}
	if line := digestLine(items[3]); strings.Contains(line, "](") {
		t.Fatal("link without thread", line)
	}
	s := testServer(t, nil, "")
	s.dailyLimit = 1
	j := digestJob{cutoff: nextDigest(time.Now()), owner: 1}
	p := digestProgress{Seen: map[string]bool{"x": true}, Counts: map[string]int{"求职": 1}, Highlights: items[:1]}
	r := s.digestReport(t.Context(), j, "me@example.test", p, carry[:1])
	if !strings.Contains(r.Answer, "昨日未处理") || !strings.Contains(r.Answer, "#all/t1") || !strings.Contains(r.Answer, "需要关注") {
		t.Fatal("report missing sections", r.Answer)
	}
}

func TestDigestRelayContract(t *testing.T) {
	items := make([]digestItem, digestHighlights)
	for i := range items {
		items[i] = digestItem{Category: "求职", Priority: "高", Subject: strings.Repeat("面试邀请", 20), Preview: strings.Repeat("<&>📩", 40)}
	}
	body, err := digestPayload("synthetic", items)
	if err != nil {
		t.Fatal(err)
	}
	var request struct {
		Model         string
		Messages      []message
		Stream, Think bool
		Options       struct {
			NumPredict int `json:"num_predict"`
		}
	}
	if err := json.Unmarshal(body, &request); err != nil || request.Model != "synthetic" || request.Stream || request.Think || request.Options.NumPredict != 2048 || len(request.Messages) != 2 || bytes.Contains(body, []byte(`"tools"`)) {
		t.Fatal("invalid one-shot input", err)
	}
	sys, user := request.Messages[0], request.Messages[1]
	if sys.Role != "system" || sys.Content != "You are a chat assistant. You have no tools or access to files, notes, accounts or other conversations." || user.Role != "user" || len(user.Content) > 8192 {
		t.Fatal("violated model relay contract", len(user.Content))
	}
	_, data, _ := strings.Cut(user.Content, "\n")
	var decoded []digestItem
	if json.Unmarshal([]byte(data), &decoded) != nil || len(decoded) != len(items) || !strings.Contains(decoded[0].Subject, "面试邀请") {
		t.Fatal("clipped JSON or missing mail")
	}
}

func checkMailDigest(t *testing.T, db *store) {
	ctx := t.Context()
	const owner int64 = 728
	s := testServer(t, db, "http://127.0.0.1:12345")
	fn := &fakeNotifier{ch: make(chan notify.Notice, 2)}
	s.notifier = fn
	g := newGooglePlugin(Config{GoogleClientID: "local"}, db)
	s.googleApps = g
	h := s.routes()
	token, other := signIn(s, owner), signIn(s, owner+1)
	id, cal := randomID(), randomID()
	rec := grantRecord{Account: linkedAccount{"gmail", id, "mailbox@example.test", "read"}, Token: &oauth2.Token{AccessToken: "mock-secret"}, Epoch: opaque(), ClientID: "local"}
	if err := db.saveConnection(ctx, owner, rec); err != nil {
		t.Fatal(err)
	}
	calRec := rec
	calRec.Account.Kind, calRec.Account.ID = "calendar", cal
	if err := db.saveConnection(ctx, owner, calRec); err != nil {
		t.Fatal(err)
	}
	setting := func(user, key, action string, want int) digestStatus {
		t.Helper()
		resp := connectorCall(h, user, "digest", map[string]string{"account": key, "action": action})
		var out digestStatus
		if resp.Code != want || json.Unmarshal(resp.Body.Bytes(), &out) != nil || strings.Contains(resp.Body.String(), "mock-secret") {
			t.Fatal(action, resp.Code, resp.Body)
		}
		return out
	}
	setting("", id, "on", 401)
	setting(other, id, "on", 404)
	setting(token, cal, "on", 403)
	setting(token, id, "start-now", 400)
	if setting(token, id, "status", 200).Enabled {
		t.Fatal("enabled by default")
	}
	on := setting(token, id, "on", 200)
	if !on.Enabled || on != setting(token, id, "on", 200) || on.Cutoff != nextDigest(time.Now()).Unix() {
		t.Fatal(on)
	}
	if _, err := db.claimDigest(ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("ran before 08:30", err)
	}
	if err := db.scoped(ctx, owner+1, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM webchat.mail_digests").Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return errors.New("visible across owners")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	end := time.Unix(on.Cutoff, 0).Add(-24 * time.Hour)
	due := func() {
		t.Helper()
		if err := db.scoped(ctx, owner, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "UPDATE webchat.mail_digests SET cutoff=$1, next_run=now() WHERE account_id=$2", end, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	claim := func() digestJob {
		t.Helper()
		j, err := db.claimDigest(ctx)
		if err != nil || j.owner != owner || j.account != id || j.lease == "" {
			t.Fatal(j, err)
		}
		return j
	}
	due()
	abandoned := claim()
	if _, err := db.claimDigest(ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("duplicate claim", err)
	}
	due() // simulate a crash and lease expiration
	var lists, models atomic.Int32
	g.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer mock-secret" {
			t.Errorf("unexpected Gmail write or credentials")
		}
		key := path.Base(r.URL.Path)
		switch key {
		case "messages":
			if r.URL.Query().Get("q") != fmt.Sprintf("in:inbox after:%d before:%d", end.Unix()-86401, end.Unix()) {
				t.Error("wrong time window")
			}
			switch lists.Add(1) {
			case 1:
				return fakeGoogle(`{"messages":[{"id":"a"}],"nextPageToken":"private-page"}`), nil
			case 2:
				res := fakeGoogle(`{"error":{"code":503}}`)
				res.StatusCode = 503
				return res, nil
			case 3:
				if r.URL.Query().Get("pageToken") != "private-page" {
					t.Error("lost checkpoint")
				}
				return fakeGoogle(`{"messages":[{"id":"a"},{"id":"b"}]}`), nil
			}
		case "a", "b":
			if r.URL.Query().Get("format") != "metadata" {
				t.Error("requested full body")
			}
			subject := "面试邀请"
			if key == "b" {
				subject = "账单"
			}
			return fakeGoogle(fmt.Sprintf(`{"id":%q,"internalDate":"%d","labelIds":["INBOX","UNREAD"],"snippet":"private-preview","payload":{"headers":[{"name":"Subject","value":%q}]}}`, key, end.UnixMilli()-5, subject)), nil
		}
		t.Errorf("unexpected Google request %s", key)
		return nil, errInvalid
	})
	s.model.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		models.Add(1)
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"tools"`)) || bytes.Contains(body, []byte("mock-secret")) || !bytes.Contains(body, []byte("面试邀请")) || !bytes.Contains(body, []byte("账单")) {
			t.Error("model input")
		}
		return fakeGoogle(`{"done":true,"message":{"role":"assistant","content":"请先核对面试时间。"}}`), nil
	})
	s.runDigest(ctx, db, claim())
	if err := db.scoped(ctx, owner, func(tx pgx.Tx) error {
		var data []byte
		if err := tx.QueryRow(ctx, "SELECT state FROM webchat.mail_digests WHERE account_id=$1", id).Scan(&data); err != nil {
			return err
		}
		if len(data) == 0 || bytes.Contains(data, []byte("private-")) {
			return errors.New("unencrypted or missing page state")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.runDigest(ctx, db, claim())
	if v := setting(token, id, "status", 200); v.Problem != "retry" || v.Latest != "" || v.Cutoff != end.Unix() {
		t.Fatal(v)
	}
	if _, err := db.claimDigest(ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("retry without backoff")
	}
	due()
	// Actual service worker resumes after process restart. No chat, watch or
	// foreground client request is needed to create the daily conversation.
	stop := s.startDigestWorker(db)
	defer stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rows, err := db.list(ctx, owner)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	if err := db.saveDigest(ctx, abandoned, digestProgress{}, turn{Revision: 1, Question: "stale", Answer: "stale"}, nil); err != nil {
		t.Fatal(err)
	}
	status := setting(token, id, "status", 200)
	if status.Cutoff != on.Cutoff || status.Problem != "" || !validID.MatchString(status.Latest) || models.Load() != 1 || len(fn.ch) > 0 {
		t.Fatal(status, models.Load())
	}
	rows, err := db.list(ctx, owner)
	if err != nil || len(rows) != 1 || rows[0].ID != status.Latest || !strings.Contains(rows[0].Title, "邮件日报") {
		t.Fatal(rows, err)
	}
	turns, err := db.history(ctx, owner, status.Latest, 0)
	if err != nil || len(turns) != 1 || !strings.Contains(turns[0].Answer, "求职 1 封") || !strings.Contains(turns[0].Answer, "财务 1 封") || !strings.Contains(turns[0].Answer, "请先核对面试时间") {
		t.Fatal(turns, err)
	}
	if _, err := db.history(ctx, owner+1, status.Latest, 0); !errors.Is(err, errMissing) {
		t.Fatal("other owner could read report")
	}
	if err := db.remove(ctx, owner, status.Latest); err != nil {
		t.Fatal(err)
	}
	if setting(token, id, "status", 200).Latest != "" {
		t.Fatal("stale link after deleting report")
	}
	due()
	old := claim()
	if setting(token, id, "off", 200).Enabled {
		t.Fatal("still enabled")
	}
	setting(token, id, "on", 200)
	if err := db.saveDigest(ctx, old, digestProgress{}, turn{Revision: 1, Question: "late", Answer: "late"}, nil); err != nil {
		t.Fatal(err)
	}
	if items, err := db.list(ctx, owner); err != nil || len(items) > 0 {
		t.Fatal("late report after disabling")
	}
	rec.Epoch = opaque()
	if err := db.saveConnection(ctx, owner, rec); err != nil {
		t.Fatal(err)
	}
	if setting(token, id, "status", 200).Enabled {
		t.Fatal("relinked grant inherited opt-in")
	}
	setting(token, id, "on", 200)
	due()
	// Revoke consent while the last Google request is in flight. Collected
	// excerpts must not go to the model and no conversation may appear.
	g.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if path.Base(r.URL.Path) == "messages" {
			return fakeGoogle(`{"messages":[{"id":"c"}]}`), nil
		}
		if res := connectorCall(h, token, "disconnect", map[string]string{"account": id}); res.Code != 200 {
			t.Error("disconnect failed", res.Code)
		}
		return fakeGoogle(fmt.Sprintf(`{"id":"c","internalDate":"%d","labelIds":["INBOX"],"snippet":"revoked"}`, end.UnixMilli()-1)), nil
	})
	s.runDigest(ctx, db, claim())
	if items, err := db.list(ctx, owner); err != nil || len(items) != 0 || models.Load() != 1 {
		t.Fatal("processed revoked grant")
	}
	if _, err := db.claimDigest(ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("disconnect did not stop worker", err)
	}
}
