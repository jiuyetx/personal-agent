package webchat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type followupSettings struct {
	Gmail      string    `json:"gmail"`
	Calendar   string    `json:"calendar"`
	QuietStart int       `json:"quiet_start"`
	QuietEnd   int       `json:"quiet_end"`
	Changed    time.Time `json:"-"`
}

type followupOption struct {
	Label string `json:"label"`
	Work  string `json:"work,omitempty"`
}

type agentEvent struct {
	Title      string           `json:"title,omitempty"`
	Detail     string           `json:"detail,omitempty"`
	Options    []followupOption `json:"options,omitempty"`
	Selected   int              `json:"selected,omitempty"`
	Target     string           `json:"target,omitempty"`
	TargetKind string           `json:"target_kind,omitempty"`
	Revision   int64            `json:"revision,omitempty"`
}

func eventID(kind, entity string) string {
	id := sha256.Sum256([]byte(kind + "\x00" + entity))
	return hex.EncodeToString(id[:16])
}

func eventBinding(owner int64, id string) []byte {
	return fmt.Appendf(nil, "webchat/followup/v1/%d/%s", owner, id)
}

func ensureFollowups(ctx context.Context, tx pgx.Tx, owner int64) error {
	_, err := tx.Exec(ctx, "INSERT INTO webchat.followup_settings(owner_id) VALUES($1) ON CONFLICT DO NOTHING", owner)
	return err
}

func (s *store) recordAgentEvent(ctx context.Context, tx pgx.Tx, owner int64, id string, visible, push bool, data agentEvent) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	sealed := s.aead.Seal(nil, nil, raw, eventBinding(owner, id))
	res, err := tx.Exec(ctx, `INSERT INTO webchat.agent_events(owner_id,id,visible,payload) VALUES($1,$2,$3,$4)
		ON CONFLICT (owner_id,id) DO NOTHING`, owner, id, visible, sealed)
	if err != nil || res.RowsAffected() == 0 || !push {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO webchat.push_queue(owner_id,event_id,device_id)
		SELECT owner_id,$2,id FROM webchat.push_devices WHERE owner_id=$1 AND updated_at > now()-interval '30 days'
		ON CONFLICT DO NOTHING`, owner, id)
	return err
}

func (s *store) agentEventOpen(owner int64, id string, sealed []byte) (agentEvent, error) {
	var out agentEvent
	raw, err := s.aead.Open(nil, nil, sealed, eventBinding(owner, id))
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(raw, &out)
	return out, err
}

func (s *store) activeFollowup(ctx context.Context, owner int64, id string) (agentEvent, error) {
	var result agentEvent
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var payload []byte
		err := tx.QueryRow(ctx, `SELECT payload FROM webchat.agent_events WHERE owner_id=$1 AND id=$2 AND visible
			AND selected=0 AND created_at > now()-interval '7 days'`, owner, id).Scan(&payload)
		if errors.Is(err, pgx.ErrNoRows) {
			return errConflict
		}
		if err != nil {
			return err
		}
		result, err = s.agentEventOpen(owner, id, payload)
		return err
	})
	return result, err
}

func selectFollowup(ctx context.Context, tx pgx.Tx, owner int64, id string, selection int) error {
	tag, err := tx.Exec(ctx, `UPDATE webchat.agent_events SET selected=$3
		WHERE owner_id=$1 AND id=$2 AND visible AND selected=0 AND created_at > now()-interval '7 days'`, owner, id, selection)
	if err == nil && tag.RowsAffected() != 1 {
		return errConflict
	}
	return err
}

func (s *store) followupSettings(ctx context.Context, owner int64) (followupSettings, error) {
	value := followupSettings{QuietStart: -1, QuietEnd: -1}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, "SELECT gmail,calendar,quiet_start,quiet_end,changed_at FROM webchat.followup_settings WHERE owner_id=$1", owner).
			Scan(&value.Gmail, &value.Calendar, &value.QuietStart, &value.QuietEnd, &value.Changed)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return value, err
}

func setQuietTx(ctx context.Context, tx pgx.Tx, owner int64, start, end int) error {
	_, err := tx.Exec(ctx, `INSERT INTO webchat.followup_settings(owner_id,quiet_start,quiet_end) VALUES($1,$2,$3)
		ON CONFLICT(owner_id) DO UPDATE SET quiet_start=excluded.quiet_start,quiet_end=excluded.quiet_end`, owner, start, end)
	return err
}

var quietPattern = regexp.MustCompile(`(?:^|[\s，,])([0-2]?[0-9]):([0-5][0-9])[\s]*(?:[-–—到至]|to)[\s]*([0-2]?[0-9]):([0-5][0-9])(?:[\s，,。]|$)`)

func quietFromChat(question string) (int, int, bool) {
	q := strings.TrimSpace(strings.ToLower(question))
	switch q {
	case "关闭免打扰", "关闭免打扰。", "取消免打扰", "取消免打扰。", "turn off quiet hours":
		return -1, -1, true
	}
	if !containsAny(q, "免打扰", "quiet hours") || containsAny(q, "怎么", "什么", "示例", "例如", "假设", "不要开启", "how") {
		return 0, 0, false
	}
	// Padding permits natural-language prefixes immediately before the hours.
	q = strings.ReplaceAll(q, "免打扰", " ")
	find := quietPattern.FindStringSubmatch(q)
	if len(find) == 0 {
		for _, prefix := range []string{"晚上", "早上", "上午", "每天", "从", "开启", "设置", "设为", "时间", "是"} {
			q = strings.ReplaceAll(q, prefix, " ")
		}
		find = quietPattern.FindStringSubmatch(q)
	}
	if len(find) == 0 {
		return 0, 0, false
	}
	h1, _ := strconv.Atoi(find[1])
	m1, _ := strconv.Atoi(find[2])
	h2, _ := strconv.Atoi(find[3])
	m2, _ := strconv.Atoi(find[4])
	start, end := h1*60+m1, h2*60+m2
	return start, end, h1 < 24 && h2 < 24 && start != end
}

func quietUntil(now time.Time, start, end int) time.Time {
	if start < 0 || end < 0 || start == end {
		return now
	}
	local := now.In(beijing)
	current := local.Hour()*60 + local.Minute()
	today := time.Date(local.Year(), local.Month(), local.Day(), end/60, end%60, 0, 0, beijing)
	if start < end && current >= start && current < end || start > end && current < end {
		return today
	}
	if start > end && current >= start {
		return today.AddDate(0, 0, 1)
	}
	return now
}

func (s *server) followupsAPI(w http.ResponseWriter, r *http.Request) {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	st, ok := s.store.(*store)
	if !ok {
		reply(w, 503, nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if r.Method == "POST" {
		var q struct {
			Kind    string `json:"kind"`
			Account string `json:"account,omitempty"`
			Event   string `json:"event,omitempty"`
		}
		if !readV2Body(w, r, &q) {
			return
		}
		switch q.Kind {
		case "dismiss":
			if q.Account != "" || !validID.MatchString(q.Event) {
				reply(w, 400, nil)
				return
			}
			err = st.scoped(ctx, owner, func(tx pgx.Tx) error { return selectFollowup(ctx, tx, owner, q.Event, -1) })
		case "gmail", "calendar":
			if q.Event != "" || q.Account != "" && !validID.MatchString(q.Account) {
				reply(w, 400, nil)
				return
			}
			if q.Account != "" {
				if s.googleApps == nil {
					reply(w, 403, nil)
					return
				}
				if _, err = s.googleConn(ctx, owner, q.Kind, q.Account); err != nil {
					reply(w, status(err), nil)
					return
				}
			}
			err = st.scoped(ctx, owner, func(tx pgx.Tx) error {
				if err := ensureFollowups(ctx, tx, owner); err != nil {
					return err
				}
				// The column name has been restricted to the two connector fields.
				_, err := tx.Exec(ctx, "UPDATE webchat.followup_settings SET "+q.Kind+"=$2,changed_at=now(),next_scan=now() WHERE owner_id=$1 AND "+q.Kind+"<>$2", owner, q.Account)
				return err
			})
		default:
			err = errInvalid
		}
		if err != nil {
			reply(w, status(err), nil)
			return
		}
	}
	value, err := st.followupSettings(ctx, owner)
	reply(w, status(err), value)
}

func (s *server) startFollowups(st *store) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				s.followupTick(ctx, st, time.Now())
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (s *server) followupTick(ctx context.Context, st *store, now time.Time) {
	query, cancel := context.WithTimeout(ctx, 5*time.Second)
	rows, err := st.db.Query(query, "SELECT owner_id FROM webchat.due_followups()")
	var owners []int64
	if err == nil {
		for rows.Next() {
			var owner int64
			if rows.Scan(&owner) == nil {
				owners = append(owners, owner)
			}
		}
		rows.Close()
	}
	cancel()
	for _, owner := range owners {
		if ctx.Err() != nil {
			return
		}
		job, finish := context.WithTimeout(ctx, 26*time.Second)
		s.scanFollowups(job, st, owner, now)
		finish()
	}
}

type pendingFollowup struct {
	id      string
	message agentEvent
	push    bool
}

func (s *server) scanFollowups(ctx context.Context, st *store, owner int64, now time.Time) {
	var settings followupSettings
	err := st.scoped(ctx, owner, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `UPDATE webchat.followup_settings SET next_scan=$2+interval '15 minutes'
			WHERE owner_id=$1 AND next_scan<=$2 RETURNING gmail,calendar,quiet_start,quiet_end,changed_at`, owner, now).
			Scan(&settings.Gmail, &settings.Calendar, &settings.QuietStart, &settings.QuietEnd, &settings.Changed)
	})
	if err != nil {
		return
	}
	events := goalFollowups(ctx, st, owner, now)
	events = append(events, personalDueFollowups(ctx, st, owner, now)...)
	if s.googleApps != nil {
		if settings.Gmail != "" {
			events = append(events, s.mailFollowups(ctx, owner, settings, now)...)
		}
		if settings.Calendar != "" {
			events = append(events, s.calendarFollowups(ctx, st, owner, settings, now)...)
		}
	}
	_ = st.scoped(ctx, owner, func(tx pgx.Tx) error {
		var current time.Time
		if err := tx.QueryRow(ctx, "SELECT changed_at FROM webchat.followup_settings WHERE owner_id=$1 FOR SHARE", owner).Scan(&current); err != nil {
			return err
		}
		if !current.Equal(settings.Changed) {
			return nil
		}
		for _, e := range events {
			if err := st.recordAgentEvent(ctx, tx, owner, e.id, true, e.push, e.message); err != nil {
				return err
			}
		}
		return nil
	})
}

func goalFollowups(ctx context.Context, st *store, owner int64, now time.Time) []pendingFollowup {
	var dismissed int
	err := st.scoped(ctx, owner, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM webchat.agent_events WHERE owner_id=$1 AND visible
			AND selected=-1 AND created_at>$2`, owner, now.AddDate(0, 0, -14)).Scan(&dismissed)
	})
	if err != nil || dismissed >= 2 {
		return nil
	}
	rows, payload, err := st.goalList(ctx, owner)
	if err != nil {
		return nil
	}
	var result []pendingFollowup
	today := now.In(beijing).Format(time.DateOnly)
	inThree := now.In(beijing).AddDate(0, 0, 3).Format(time.DateOnly)
	for i, g := range rows {
		if g.Status != "active" {
			continue
		}
		kind, key, detail := "", "", ""
		if g.TargetDate != nil {
			due := g.TargetDate.Format(time.DateOnly)
			if due >= today && due <= inThree {
				kind, key, detail = "目标即将到期", g.ID+"/"+due, "目标日期 "+due
			}
		}
		if kind == "" && g.Updated.Before(now.AddDate(0, 0, -7)) {
			for _, step := range payload[i].Steps {
				if step.Status == "pending" {
					kind, key, detail = "这个目标可以继续了", fmt.Sprintf("%s/%d", g.ID, g.Updated.Unix()), "下一步 "+clipRunes(step.Title, 100)
					break
				}
			}
		}
		if kind != "" {
			result = append(result, pendingFollowup{eventID("goal", key),
				agentEvent{Title: kind, Detail: g.Title + "\n" + detail, Options: []followupOption{
					{"安排一个下一步", "基于该目标和进展，给出一个可以开始做的步骤。"},
					{"看看是否需要调整", "给出调整目标或时间的建议，供用户决定。"},
				}}, false})
		}
	}
	if len(result) > 1 {
		var details []string
		for _, e := range result[:min(len(result), 5)] {
			details = append(details, strings.ReplaceAll(e.message.Detail, "\n", " · "))
		}
		if len(result) > 5 {
			details = append(details, fmt.Sprintf("另有 %d 个目标", len(result)-5))
		}
		return []pendingFollowup{{eventID("goal-roundup", today), agentEvent{
			Title: "几个目标可以一起回顾", Detail: strings.Join(details, "\n"),
			Options: []followupOption{{"安排下一步", "为列出的目标各安排一个可做的步骤。"}, {"看看先做哪一项", "按时间与影响比较优先级。"}},
		}, false}}
	}
	return result
}

func personalDueFollowups(ctx context.Context, st *store, owner int64, now time.Time) []pendingFollowup {
	today := now.In(beijing).Format(time.DateOnly)
	tomorrow := now.In(beijing).AddDate(0, 0, 1).Format(time.DateOnly)
	var result []pendingFollowup
	_ = st.scoped(ctx, owner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id,payload FROM webchat.workflows WHERE owner_id=$1 AND kind='personal_task'
			AND status IN ('active','completed') AND created_at BETWEEN $2::timestamptz-interval '95 days' AND $2::timestamptz-interval '10 minutes'
			ORDER BY created_at DESC LIMIT 40`, owner, now)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var sealed []byte
			if err := rows.Scan(&id, &sealed); err != nil {
				return err
			}
			v, err := st.workflowOpen(workflowRef{owner, id}, sealed)
			if err != nil {
				return err
			}
			task := v.Input.Task
			if task == nil || (task.Due != today && task.Due != tomorrow) {
				continue
			}
			result = append(result, pendingFollowup{eventID("task-due", id+"/"+task.Due), agentEvent{
				Title: "任务日期临近", Detail: task.Title + " · " + task.Due, Target: id, TargetKind: "workflow",
				Options: []followupOption{{"做最后一轮准备", "根据任务整理一份最后检查清单。"}, {"调整剩余安排", "给出缩短或调整准备时间的方案。"}},
			}, len(result) == 0})
		}
		return rows.Err()
	})
	return result
}

func (s *server) mailFollowups(ctx context.Context, owner int64, p followupSettings, now time.Time) []pendingFollowup {
	sub, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	start := now.Add(-90 * time.Minute)
	if p.Changed.After(start) {
		start = p.Changed
	}
	out, err := s.googleRead(sub, owner, "gmail", p.Gmail, "list", connectorRequest{Query: fmt.Sprintf("in:inbox is:unread is:important after:%d", start.Unix())})
	if err != nil {
		return connectorFollowup("gmail", p.Gmail, err, now)
	}
	page := out.(mailPage)
	var result []pendingFollowup
	for _, m := range page.Items {
		if !m.Unread || !m.Inbox || !m.important || m.promotional || m.Received < start.UnixMilli() || m.Category == "推广" {
			continue
		}
		data := agentEvent{Title: "收到一封重要邮件", Detail: fmt.Sprintf("%s · %s\n%s", clipRunes(m.From, 90), clipRunes(m.Subject, 110), clipRunes(m.Preview, 220)), Options: []followupOption{
			{"帮我拟回复", "根据邮件节选拟一份回复草稿。缺少信息时标明，保留给用户确认。"},
			{"提取邮件待办", "从邮件节选整理需要用户处理的事项和时间。"},
		}}
		result = append(result, pendingFollowup{eventID("gmail", p.Gmail+"/"+m.ID), data, len(result) == 0})
		if len(result) == 3 {
			break
		}
	}
	return result
}

func (s *server) calendarFollowups(ctx context.Context, st *store, owner int64, p followupSettings, now time.Time) []pendingFollowup {
	sub, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := s.googleRead(sub, owner, "calendar", p.Calendar, "events", connectorRequest{Start: now.Format(time.RFC3339), End: now.Add(48 * time.Hour).Format(time.RFC3339)})
	if err != nil {
		return connectorFollowup("calendar", p.Calendar, err, now)
	}
	items := out.(agendaPage).Items
	for _, event := range items {
		start, err := time.Parse(time.RFC3339, event.Start)
		if err != nil || event.AllDay || !start.After(now) ||
			!containsAny(strings.ToLower(event.Title), "面试", "答辩", "interview") {
			continue
		}
		key := p.Calendar + "/" + event.ID + "/" + event.Start
		task := &personalTaskInput{
			Title: "面试准备 · " + clipRunes(event.Title, 58), Intent: "upcoming", Proof: clipRunes(event.Title, 120) + " · " + start.In(beijing).Format(time.RFC3339),
			Due: start.In(beijing).Format(time.DateOnly), Track: eventID("calendar-task", key), Source: timelineConversation(owner),
			WatchAccount: p.Calendar, WatchChanged: p.Changed,
			Steps: []string{"整理面试准备清单", "设计复习与模拟练习"},
		}
		input := workflowInput{Kind: "personal_task", ID: task.Track, Task: task}
		value, err := s.newWorkflow(sub, st, owner, input)
		if err == nil {
			_, _ = st.workflowCreate(sub, workflowRef{owner, input.ID}, value)
		}
		break
	}
	return buildCalendarFollowups(p.Calendar, items, now)
}

func buildCalendarFollowups(account string, rows []agendaRow, now time.Time) []pendingFollowup {
	var result []pendingFollowup
	for i, e := range rows {
		start, a := time.Parse(time.RFC3339, e.Start)
		end, b := time.Parse(time.RFC3339, e.End)
		if e.AllDay || a != nil || b != nil || !end.After(start) {
			continue
		}
		key := account + "/" + e.ID + "/" + e.Start
		if start.After(now) && containsAny(strings.ToLower(e.Title), "面试", "答辩", "interview") {
			result = append(result, pendingFollowup{eventID("calendar-prep", key), agentEvent{
				Title: "有一项日程可以提前准备", Detail: clipRunes(e.Title, 160) + " · " + start.In(beijing).Format("01-02 15:04"),
				Options: []followupOption{{"帮我准备", "根据日程整理准备清单和常见问题。"}, {"安排复习", "拟一份从现在到日程开始前的复习安排。"}},
			}, len(result) == 0})
		}
		for _, other := range rows[i+1:] {
			next, err := time.Parse(time.RFC3339, other.Start)
			until, endErr := time.Parse(time.RFC3339, other.End)
			if err != nil || endErr != nil || other.AllDay || !next.Before(end) || !start.Before(until) || !until.After(next) || !until.After(now) {
				continue
			}
			result = append(result, pendingFollowup{eventID("calendar-overlap", key+"/"+other.ID+"/"+other.Start), agentEvent{
				Title: "两项日程有时间冲突", Detail: fmt.Sprintf("%s %s–%s\n%s %s–%s", clipRunes(e.Title, 110), start.In(beijing).Format("01-02 15:04"), end.In(beijing).Format("15:04"),
					clipRunes(other.Title, 110), next.In(beijing).Format("01-02 15:04"), until.In(beijing).Format("15:04")),
				Options: []followupOption{{"看看怎么调整", "列出两个处理冲突的方案和取舍。"}, {"拟一份改期说明", "草拟改期说明供用户阅读。"}},
			}, false})
			break
		}
		if len(result) >= 4 {
			return result[:4]
		}
	}
	return result
}

func connectorFollowup(kind, account string, err error, now time.Time) []pendingFollowup {
	var link *connectionRequired
	if !errors.As(err, &link) {
		return nil
	}
	return []pendingFollowup{{eventID("connection", kind+"/"+account+"/"+now.In(beijing).Format(time.DateOnly)),
		agentEvent{Title: "跟进暂时需要重新授权", Detail: "在设置中重新连接对应账号后可继续。"}, false}}
}
