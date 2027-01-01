package webchat

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const interestBriefKind = "interest_brief"

var interestDailyPattern = regexp.MustCompile(`^@daily (?:[01][0-9]|2[0-3]):[0-5][0-9]$`)
var interestDailyCanonical = regexp.MustCompile(`^(?:[0-9]|[1-5][0-9]) (?:[0-9]|1[0-9]|2[0-3]) \* \* \*$`)

type interestProgress struct {
	Checked     map[string]time.Time `json:"checked"`
	Seen        map[string]time.Time `json:"seen"`
	Authors     map[string]time.Time `json:"authors"`
	Reasons     map[string]int       `json:"reasons,omitempty"`
	Jobs        map[string]string    `json:"jobs,omitempty"`
	PendingJobs map[string]string    `json:"pending_jobs,omitempty"`
}

func interestProgressBinding(owner int64, id string) []byte {
	return fmt.Appendf(nil, "webchat/interest-progress/v1/%d/%s", owner, id)
}
func newInterestProgress() interestProgress {
	return interestProgress{Checked: map[string]time.Time{}, Seen: map[string]time.Time{}, Authors: map[string]time.Time{}, Reasons: map[string]int{}, Jobs: map[string]string{}, PendingJobs: map[string]string{}}
}

// The subscription can only use the exact sources and permissions granted at
// creation. Revocation or a changed source host list invalidates the run.
func (s *server) checkInterestGrant(owner int64, selected *interestGrant) error {
	if selected == nil || selected.Owner != owner {
		return errDenied
	}
	current, err := s.interestAccess(owner)
	if err != nil {
		return err
	}
	if selected.Jobs && !current.Jobs || selected.Model && !current.Model {
		return errDenied
	}
	for _, want := range selected.Sources {
		found := false
		for _, got := range current.Sources {
			if reflect.DeepEqual(want, got) {
				found = true
				break
			}
		}
		if !found {
			return errDenied
		}
	}
	if len(selected.Sources) == 0 && !selected.Jobs {
		return errDenied
	}
	return nil
}

func (s *store) interestState(ctx context.Context, owner int64, row schedRow) (interestProgress, error) {
	p := newInterestProgress()
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		var sealed []byte
		if err := tx.QueryRow(ctx, `SELECT interest_progress FROM webchat.scheduled WHERE owner_id=$1 AND id=$2 AND kind='interest_brief' AND status='active' AND next_run_at=$3`, owner, row.ID, row.NextRunAt).Scan(&sealed); err != nil {
			return err
		}
		if sealed != nil {
			if s.openJSON(interestProgressBinding(owner, row.ID), sealed, &p) != nil || p.Checked == nil || p.Seen == nil || p.Authors == nil {
				return errDenied
			}
		}
		return nil
	})
	if p.Jobs == nil {
		p.Jobs = map[string]string{}
	}
	if p.PendingJobs == nil {
		p.PendingJobs = map[string]string{}
	}
	return p, err
}

// Corrupt task metadata fails closed without an empty report or push.
func (s *store) interestInvalid(ctx context.Context, owner int64, row schedRow) error {
	return s.scoped(ctx, owner, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE webchat.scheduled SET status='failed',interest_problem=true,
			last_error_at=now(),claimed_until=NULL WHERE owner_id=$1 AND id=$2 AND kind='interest_brief'
			AND status='active' AND next_run_at=$3`, owner, row.ID, row.NextRunAt)
		if err == nil && tag.RowsAffected() != 1 {
			return errConflict
		}
		return err
	})
}

// prepareInterest filters previously sent keys before ranking so duplicates
// cannot crowd out later eligible records. A 48-hour overlap recovers late
// arrivals, and each source keeps its own checkpoint after a partial failure.
func prepareInterest(snap interestSnapshot, p *interestProgress, now time.Time) []interestItem {
	firstJobs := p.Checked[jobsSource].IsZero()
	if _, ok := snap.checked[jobsSource]; ok {
		current := map[string]string{}
		for _, r := range snap.records {
			if r.source != jobsSource {
				continue
			}
			id := interestKey("job-id", r.id)
			version := interestJobVersion(r)
			current[id] = version
			if !firstJobs && p.Jobs[id] != version {
				p.PendingJobs[id] = version
			}
		}
		for id, version := range p.PendingJobs {
			if current[id] != version {
				delete(p.PendingJobs, id)
			}
		}
		p.Jobs = current
	}
	filtered := snap
	filtered.records = nil
	for _, r := range snap.records {
		checkpoint := p.Checked[r.source]
		from := now.Add(-24 * time.Hour)
		if !checkpoint.IsZero() {
			from = checkpoint.Add(-48 * time.Hour)
		}
		if r.source != jobsSource && r.at.Before(from) {
			continue
		}
		if r.source == jobsSource && !firstJobs && p.PendingJobs[interestKey("job-id", r.id)] != interestJobVersion(r) {
			continue
		}
		item, reason := classifyInterest(r, now)
		if reason != "" {
			snap.reasons[reason]++
			continue
		}
		keys := append([]string(nil), item.keys...)

		duplicate := false
		for _, key := range keys {
			if !p.Seen[key].IsZero() {
				duplicate = true
				break
			}
		}
		if !duplicate {
			filtered.records = append(filtered.records, r)
		}
	}
	articles := interestSelect(filtered, now.Add(-100*365*24*time.Hour), now.Add(time.Second), false)
	jobs := interestSelect(filtered, time.Time{}, now, true)
	if firstJobs {
		// Only a few existing jobs belong to the first issue. Keep those
		// candidates pending if a transient link check prevents delivery.
		for _, item := range jobs[:min(2, len(jobs))] {
			p.PendingJobs[interestKey("job-id", item.record.id)] = interestJobVersion(item.record)
		}
	}
	items := append(articles, jobs...)
	slices.SortStableFunc(items, interestCompare)
	return items
}

func (s *server) fireInterestBrief(parent context.Context, db *store, owner int64, row schedRow, payload schedPayload, next time.Time) {
	ctx, cancel := context.WithTimeout(parent, 80*time.Second)
	defer cancel()
	p, err := db.interestState(ctx, owner, row)
	if err != nil {
		if errors.Is(err, errDenied) {
			_ = db.interestInvalid(ctx, owner, row)
		}
		return
	}
	if s.checkInterestGrant(owner, payload.Interest) != nil {
		_ = s.commitInterest(ctx, db, owner, row, payload.Interest, p, interestSnapshot{}, nil, next, true)
		return
	}
	now := time.Now()
	from := now.Add(-24 * time.Hour)
	for _, at := range p.Checked {
		if candidate := at.Add(-48 * time.Hour); candidate.Before(from) {
			from = candidate
		}
	}
	// Bound a corrupted checkpoint and the total amount of export data read.
	if from.Before(now.AddDate(0, 0, -90)) {
		from = now.AddDate(0, 0, -90)
	}
	snap := s.interest.snapshot(ctx, *payload.Interest, now, from)
	if len(snap.checked) == 0 {
		_ = s.commitInterest(ctx, db, owner, row, payload.Interest, p, snap, nil, next, true)
		return
	}
	items := prepareInterest(snap, &p, now)
	if payload.Interest.Model && s.checkInterestGrant(owner, payload.Interest) == nil {
		var modelErr error
		items, modelErr = s.interestSummarize(ctx, owner, items)
		if modelErr != nil {
			snap.reasons["模型暂不可用，采用规则结果"]++
		}
	}
	var ready []interestItem
	jobsReady := 0
	linkCtx, stopLinks := context.WithTimeout(ctx, 35*time.Second)
	linkCtx, closeLinkClient := withInterestLinkClient(linkCtx)
	for pos := 0; pos < len(items) && len(ready) < 12; {
		if linkCtx.Err() != nil {
			snap.reasons["链接验证超时"]++
			break
		}
		var wave []interestItem
		var waveLinks []string
		for pos < len(items) && len(wave) < interestLinkConcurrency {
			x := items[pos]
			pos++
			if !interestSafeItem(x) {
				snap.reasons["缺乏可核实的中文摘要"]++
				continue
			}
			if x.record.source == jobsSource && jobsReady >= 2 {
				continue
			}
			wave = append(wave, x)
			waveLinks = append(waveLinks, x.record.link)
		}
		if len(wave) == 0 {
			break
		}
		checks := checkInterestLinksBatch(linkCtx, waveLinks, s.interest.linkOK)
		timedOut := false
		for i, x := range wave {
			if len(ready) == 12 {
				break
			}
			if x.record.source == jobsSource && jobsReady >= 2 {
				continue
			}
			if checks[i] {
				ready = append(ready, x)
				if x.record.source == jobsSource {
					jobsReady++
				}
			} else if linkCtx.Err() != nil {
				snap.reasons["链接验证超时"]++
				timedOut = true
				break
			} else {
				snap.reasons["链接未验证"]++
			}
		}
		if timedOut {
			break
		}
	}
	closeLinkClient()
	stopLinks()
	ready = reserveInterestNovelty(ready, items, p)
	_ = s.commitInterest(ctx, db, owner, row, payload.Interest, p, snap, ready, next, false)
}

// Prefer a new author or project when a qualifying new candidate has already
// passed link checks. Selection never creates an extra unverified item.
func reserveInterestNovelty(ready, _ []interestItem, p interestProgress) []interestItem {
	chosen := interestLimit(ready, true)
	for _, x := range chosen {
		if x.topic == "AI 工程" && x.identity != "" && p.Authors[x.identity].IsZero() {
			return chosen
		}
	}
	if len(chosen) < 5 {
		return chosen
	}
	for _, candidate := range ready {
		if candidate.topic != "AI 工程" || candidate.identity == "" || !p.Authors[candidate.identity].IsZero() {
			continue
		}
		for i := len(chosen) - 1; i >= 0; i-- {
			if !chosen[i].expires.IsZero() {
				continue
			}
			trial := append([]interestItem(nil), chosen[:i]...)
			trial = append(trial, candidate)
			trial = append(trial, chosen[i+1:]...)
			if len(interestLimit(trial, true)) == 5 {
				return trial
			}
		}
	}
	// Keep one place open if no qualifying new author or project exists.
	return chosen[:4]
}

func (s *server) commitInterest(ctx context.Context, db *store, owner int64, row schedRow, grant *interestGrant, p interestProgress, snap interestSnapshot, items []interestItem, next time.Time, failed bool) error {
	items = slices.DeleteFunc(items, func(item interestItem) bool { return !interestSafeItem(item) })
	if len(items) > 0 && !snap.checked[jobsSource].IsZero() {
		for _, item := range items {
			if item.record.source == jobsSource && time.Since(snap.checked[jobsSource]) >= 8*time.Hour {
				return errConflict
			}
		}
	}
	var rev int64
	var err error
	if len(items) > 0 {
		rev, err = s.scheduledRevision(ctx, owner, row.Conv)
		if err != nil {
			return err
		}
	}
	return db.scoped(ctx, owner, func(tx pgx.Tx) error {
		var active bool
		var sealed, previous []byte
		if err := tx.QueryRow(ctx, `SELECT status='active' AND next_run_at=$3 AND conversation_id=$4 AND kind='interest_brief',payload,interest_progress FROM webchat.scheduled WHERE owner_id=$1 AND id=$2 FOR UPDATE`, owner, row.ID, row.NextRunAt, row.Conv).Scan(&active, &sealed, &previous); err != nil {
			return err
		}
		if !active {
			return errConflict
		}
		var stored schedPayload
		if db.openJSON(schedBinding(owner, row.ID), sealed, &stored) != nil || !reflect.DeepEqual(stored.Interest, grant) {
			return errConflict
		}
		// A grant may have been removed while collecting or generating the report.
		if err := s.checkInterestGrant(owner, grant); err != nil {
			failed = true
			items = nil
			snap.checked = nil
			p = newInterestProgress()
			if previous != nil && db.openJSON(interestProgressBinding(owner, row.ID), previous, &p) != nil {
				return errDenied
			}
		}
		if failed {
			p.Reasons = map[string]int{"来源或授权不可用": 1}
		} else {
			p.Reasons = snap.reasons
			for key, at := range snap.checked {
				p.Checked[key] = at
			}
			cutoff := time.Now().AddDate(0, 0, -90)
			for k, v := range p.Seen {
				if v.Before(cutoff) {
					delete(p.Seen, k)
				}
			}
			for k, v := range p.Authors {
				if v.Before(cutoff) {
					delete(p.Authors, k)
				}
			}
			for _, x := range items {
				for _, k := range x.keys {
					p.Seen[k] = time.Now()
				}
				if x.record.source == jobsSource {
					delete(p.PendingJobs, interestKey("job-id", x.record.id))
				}
				p.Authors[x.identity] = time.Now()
			}
		}
		state, err := db.sealJSON(interestProgressBinding(owner, row.ID), p)
		if err != nil {
			return err
		}
		if len(items) > 0 {
			t := turn{Revision: rev, Question: "个人兴趣简报 · " + row.NextRunAt.In(beijing).Format("01-02 15:04"), Answer: interestFormat(items), Automatic: true, InterestBrief: true}
			if err = db.appendTurnTx(ctx, tx, owner, row.Conv, t); err != nil {
				return err
			}
			if err = db.recordAgentEvent(ctx, tx, owner, eventID("interest-brief", fmt.Sprintf("%s/%d", row.ID, row.NextRunAt.UnixMicro())), false, true, agentEvent{Target: row.Conv, TargetKind: "turn", Outcome: "interest_brief", Revision: rev, ScheduleID: row.ID}); err != nil {
				return err
			}
		}
		var checked *time.Time
		for _, at := range snap.checked {
			v := at
			if checked == nil || v.After(*checked) {
				checked = &v
			}
		}
		_, err = tx.Exec(ctx, `UPDATE webchat.scheduled SET interest_progress=$3,interest_checked_at=COALESCE($4,interest_checked_at),interest_problem=$5,next_run_at=$6,last_run_at=$7,runs=runs+1,claimed_until=NULL,last_delivery_at=CASE WHEN $8 THEN now() ELSE last_delivery_at END,last_error_at=CASE WHEN $5 THEN now() ELSE NULL END WHERE owner_id=$1 AND id=$2`, owner, row.ID, state, checked, failed || snap.failed > 0, next.UTC(), row.NextRunAt.UTC(), len(items) > 0)
		return err
	})
}

func interestJobVersion(r interestRecord) string {
	return interestKey("job-version", r.id, normalizeInterest(r.title), r.body, r.at.Format(time.DateOnly))
}

// Keep the task row locked until a previously queued notice is handed to the
// provider. A successful pause or cancellation therefore cannot overtake an
// in-flight send, and a notice queued before a pause is discarded.
type interestNoticeClaim struct {
	event, device, lease string
	attempt              int
	bark                 bool
}

func (s *server) withInterestNotice(ctx context.Context, db *store, owner int64, event agentEvent, send func(context.Context), claims ...interestNoticeClaim) error {
	if event.Outcome != "interest_brief" || !validID.MatchString(event.ScheduleID) {
		return errDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return db.scoped(ctx, owner, func(tx pgx.Tx) error {
		var kind, status string
		var sealed []byte
		if err := tx.QueryRow(ctx, "SELECT kind,status,payload FROM webchat.scheduled WHERE owner_id=$1 AND id=$2 FOR SHARE", owner, event.ScheduleID).Scan(&kind, &status, &sealed); err != nil {
			return err
		}
		if kind != interestBriefKind || status != "active" {
			return errDenied
		}
		var payload schedPayload
		if db.openJSON(schedBinding(owner, event.ScheduleID), sealed, &payload) != nil || s.checkInterestGrant(owner, payload.Interest) != nil {
			return errDenied
		}
		if len(claims) > 0 {
			c := claims[0]
			var valid bool
			var err error
			if c.bark {
				err = tx.QueryRow(ctx, `SELECT true FROM webchat.agent_events WHERE owner_id=$1 AND id=$2 AND interest_schedule_id=$3 AND bark_due IS NOT NULL AND bark_attempts=$4 FOR SHARE`, owner, c.event, event.ScheduleID, c.attempt).Scan(&valid)
			} else {
				err = tx.QueryRow(ctx, `SELECT true FROM webchat.push_queue WHERE owner_id=$1 AND event_id=$2 AND device_id=$3 AND lease=$4 FOR SHARE`, owner, c.event, c.device, c.lease).Scan(&valid)
			}
			if errors.Is(err, pgx.ErrNoRows) {
				return errDenied
			}
			if err != nil {
				return err
			}
			if !valid {
				return errDenied
			}
		}
		send(ctx)
		return nil
	})
}
