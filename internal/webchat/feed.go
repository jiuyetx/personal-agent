package webchat

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type feedItem struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	Reason string `json:"reason,omitempty"`
	Target string `json:"target"`
	At     int64  `json:"at"`
	Read   bool   `json:"read"`
}

var feedReadID = regexp.MustCompile(`^(digest|workflow|action|schedule|suggestion|followup):[0-9a-f]{32}(:[0-9]{1,12})?$`)

func (s *server) feedAPI(w http.ResponseWriter, r *http.Request) {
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
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if r.Method == http.MethodPost {
		var q struct {
			ID          string `json:"id"`
			Disposition string `json:"disposition,omitempty"`
		}
		if !readV2Body(w, r, &q) {
			return
		}
		if !feedReadID.MatchString(q.ID) || q.Disposition != "" &&
			(!(strings.HasPrefix(q.ID, "suggestion:") || strings.HasPrefix(q.ID, "followup:")) ||
				(q.Disposition != "accepted" && q.Disposition != "dismissed")) {
			reply(w, 400, nil)
			return
		}
		err := st.scoped(ctx, owner, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO webchat.feed_reads(owner_id,id,disposition) VALUES($1,$2,nullif($3,''))
			ON CONFLICT (owner_id,id) DO UPDATE SET disposition=excluded.disposition, read_at=now()
			WHERE webchat.feed_reads.disposition IS NULL AND excluded.disposition IS NOT NULL`, owner, q.ID, q.Disposition); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `DELETE FROM webchat.feed_reads WHERE owner_id=$1 AND id IN
				(SELECT id FROM webchat.feed_reads WHERE owner_id=$1 ORDER BY read_at DESC,id OFFSET 1000)`, owner)
			return err
		})
		reply(w, status(err), struct{}{})
		return
	}
	items, err := st.feedItems(ctx, owner, time.Now())
	reply(w, status(err), items)
}

func (s *store) feedItems(ctx context.Context, owner int64, now time.Time) ([]feedItem, error) {
	items := []feedItem{}
	type delivery struct {
		id, target string
		at         time.Time
		sealed     []byte
	}
	var deliveries []delivery
	reads := map[string]bool{}
	dismissedFollowups := 0
	since := now.AddDate(0, 0, -7)
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id,kind,value,state,target,at FROM (
			SELECT 'action:'||id,'Action',summary,status,id,coalesce(decided_at,created_at)
			FROM webchat.actions WHERE owner_id=$1 AND (status IN ('pending','executing') OR status='uncertain' AND decided_at >= $2)
			UNION ALL
			SELECT 'digest:'||c.id,'Digest','','',c.id,c.updated_at
			FROM webchat.mail_digests d JOIN webchat.conversations c ON c.owner_id=d.owner_id AND c.id=d.last_conversation
			WHERE d.owner_id=$1 AND c.updated_at >= $2
			UNION ALL
			SELECT 'workflow:'||id,'Workflow',kind,status,id,finished_at
			FROM webchat.workflows WHERE owner_id=$1 AND finished_at >= $2 AND status IN ('completed','failed','expired')
			UNION ALL
			SELECT 'schedule:'||id||':'||floor(extract(epoch FROM last_error_at))::bigint::text,'ScheduleIssue','','',id,last_error_at
			FROM webchat.scheduled WHERE owner_id=$1 AND last_error_at >= $2
				AND (last_delivery_at IS NULL OR last_error_at > last_delivery_at)
				AND status IN ('failed','active')
			UNION ALL
			SELECT 'suggestion:'||g.id,'Suggestion',g.title,'',g.id,g.updated_at
			FROM webchat.goals g WHERE g.owner_id=$1 AND g.status='active' AND g.target_date BETWEEN $3::text::date AND $3::text::date+3
			) AS cards(id,kind,value,state,target,at)
			ORDER BY (kind='Action') DESC, at DESC,id LIMIT 170`, owner, since, now.In(beijing).Format("2006-01-02"))
		if err != nil {
			return err
		}
		for rows.Next() {
			var item feedItem
			var kind, value, state string
			var at time.Time
			if err := rows.Scan(&item.ID, &kind, &value, &state, &item.Target, &at); err != nil {
				rows.Close()
				return err
			}
			item.At = at.Unix()
			switch kind {
			case "Action":
				item.Kind, item.Title, item.Detail = "approval", "需要你确认", value
				if state == "uncertain" || state == "executing" && now.Sub(at) > 90*time.Second {
					item.Kind, item.Title = "attention", "请核对外部操作结果"
				} else if state == "executing" {
					item.Kind, item.Title = "action_running", "正在执行"
				}
			case "Digest":
				item.Kind, item.Title = "digest", "邮件日报"
			case "Workflow":
				item.Kind, item.Title = "workflow", workflowLabel(value)
				if state != "completed" {
					item.Kind, item.Title = "workflow_issue", item.Title+"需要处理"
				}
			case "ScheduleIssue":
				item.Kind, item.Title, item.Detail = "schedule_issue", "定时任务未能交付", "在定时任务中查看状态与下次运行时间。"
			case "Suggestion":
				item.Kind, item.Title, item.Detail, item.Reason = "suggestion", "目标即将到期", value, "目标日期在未来三天内。"
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT s.id,s.conversation_id,s.last_delivery_at,s.payload
			FROM webchat.scheduled s JOIN webchat.conversations c ON c.owner_id=s.owner_id AND c.id=s.conversation_id
			WHERE s.owner_id=$1 AND s.last_delivery_at >= $2 ORDER BY s.last_delivery_at DESC LIMIT 30`, owner, since)
		if err != nil {
			return err
		}
		for rows.Next() {
			var x delivery
			if err := rows.Scan(&x.id, &x.target, &x.at, &x.sealed); err != nil {
				rows.Close()
				return err
			}
			deliveries = append(deliveries, x)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, "SELECT id,coalesce(disposition,''),read_at FROM webchat.feed_reads WHERE owner_id=$1", owner)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, disposition string
			var at time.Time
			if err := rows.Scan(&id, &disposition, &at); err != nil {
				return err
			}
			reads[id] = true
			if strings.HasPrefix(id, "followup:") && disposition == "dismissed" && at.After(now.AddDate(0, 0, -14)) {
				dismissedFollowups++
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	if dismissedFollowups < 2 {
		rows, payloads, err := s.goalList(ctx, owner)
		if err != nil {
			return nil, err
		}
		already := map[string]bool{}
		for _, item := range items {
			if item.Kind == "suggestion" {
				already[item.Target] = true
			}
		}
		for i, goal := range rows {
			if goal.Status != "active" || already[goal.ID] || goal.Updated.After(since) {
				continue
			}
			for _, step := range payloads[i].Steps {
				if step.Status != "pending" {
					continue
				}
				id := "followup:" + goal.ID + ":" + fmt.Sprint(goal.Updated.Unix())
				if !reads[id] {
					items = append(items, feedItem{ID: id, Kind: "suggestion", Title: "可继续推进的目标", Detail: goal.Title,
						Reason: "目标至少一周未更新。下一步：" + clipRunes(step.Title, 100), Target: goal.ID, At: goal.Updated.Unix()})
				}
				break
			}
		}
	}
	seenConversation := map[string]bool{}
	for _, item := range items {
		if item.Kind == "digest" {
			seenConversation[item.Target] = true
		}
	}
	for _, x := range deliveries {
		if seenConversation[x.target] {
			continue
		}
		seenConversation[x.target] = true
		var payload schedPayload
		if plain, err := s.aead.Open(nil, nil, x.sealed, schedBinding(owner, x.id)); err == nil {
			_ = decodeStrict(plain, &payload)
		}
		items = append(items, feedItem{ID: fmt.Sprintf("schedule:%s:%d", x.id, x.at.Unix()), Kind: "delivery", Title: "定时任务结果", Detail: clipRunes(payload.Text, 120), Target: x.target, At: x.at.Unix()})
	}
	for i := range items {
		items[i].Read = reads[items[i].ID] && items[i].Kind != "approval"
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		priority := func(x feedItem) int {
			switch x.Kind {
			case "approval":
				return 0
			case "attention", "workflow_issue", "schedule_issue":
				return 1
			case "action_running":
				return 2
			case "suggestion":
				return 5
			}
			if x.Read {
				return 4
			}
			return 3
		}
		if priority(a) != priority(b) {
			return priority(a) < priority(b)
		}
		if a.At != b.At {
			return a.At > b.At
		}
		return strings.Compare(a.ID, b.ID) < 0
	})
	return items[:min(len(items), 100)], nil
}

func workflowLabel(kind string) string {
	switch kind {
	case "personal_task":
		return "个人任务"
	case "inbox_agenda":
		return "邮件与日历简报"
	case "goal_review":
		return "目标与资料复盘"
	default:
		return "网页与资料简报"
	}
}
