package webchat

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"personal-agent/internal/schedule"
)

// REST surface for the iOS task center and today view. The chat tools in
// schedule.go remain the natural-language path; these endpoints let the app
// list, create and control the same webchat.scheduled rows.

type apiSchedule struct {
	ID          string         `json:"id"`
	Kind        string         `json:"kind"`
	Spec        string         `json:"spec"`
	Text        string         `json:"text"`
	Status      string         `json:"status"`
	NextRunAt   int64          `json:"next_run_at,omitempty"`
	LastRunAt   int64          `json:"last_run_at,omitempty"`
	Runs        int            `json:"runs"`
	Conv        string         `json:"conversation_id"`
	CheckedAt   int64          `json:"checked_at,omitempty"`
	Problem     bool           `json:"problem,omitempty"`
	SkipReasons map[string]int `json:"skip_reasons,omitempty"`
}

func apiSched(x schedRow, text string) apiSchedule {
	out := apiSchedule{ID: x.ID, Kind: x.Kind, Spec: x.Spec, Text: text, Status: x.Status,
		Runs: x.Runs, Conv: x.Conv}
	if x.Status == "active" || x.Status == "paused" {
		out.NextRunAt = x.NextRunAt.Unix()
	}
	if x.InterestChecked != nil {
		out.CheckedAt = x.InterestChecked.Unix()
	}
	out.Problem = x.InterestProblem
	if x.LastRunAt != nil {
		out.LastRunAt = x.LastRunAt.Unix()
	}
	return out
}

func (s *store) scheduledPayloads(ctx context.Context, owner int64) ([]apiSchedule, error) {
	rows, err := s.scheduledList(ctx, owner, 100)
	if err != nil {
		return nil, err
	}
	out := make([]apiSchedule, len(rows))
	for i, x := range rows {
		out[i] = apiSched(x.schedRow, x.Text)
		out[i].SkipReasons = x.Reasons
	}
	return out, nil
}

type scheduleCreateBody struct {
	Accounts       []string `json:"accounts"`
	Kind           string   `json:"kind"`
	When           string   `json:"when"`
	Text           string   `json:"text"`
	ConversationID string   `json:"conversation_id"`
	IncludeJobs    bool     `json:"include_jobs"`
}

func (s *server) scheduled(ctx context.Context, st *store, owner int64, r *http.Request) (any, error) {
	id := r.PathValue("id")
	switch {
	case r.Method == "GET" && id == "":
		return st.scheduledPayloads(ctx, owner)
	case r.Method == "POST" && id == "":
		var body scheduleCreateBody
		if !decodeBody(r, &body) {
			return nil, errInvalid
		}
		return s.createSchedule(ctx, st, owner, body)
	case r.Method == "POST" && id != "":
		var body struct {
			Action string `json:"action"`
			When   string `json:"when"`
		}
		if !decodeBody(r, &body) {
			return nil, errInvalid
		}
		if !validID.MatchString(id) {
			return nil, errMissing
		}
		if body.Action == "reschedule" {
			row, _, err := st.scheduledGet(ctx, owner, id)
			if err != nil {
				return nil, err
			}
			if row.Kind != interestBriefKind {
				return nil, errInvalid
			}
			spec, next, err := interestDailySchedule(body.When, time.Now())
			if err != nil {
				return nil, err
			}
			if _, err = st.scheduledReschedule(ctx, owner, id, spec, next); err != nil {
				return nil, err
			}
		} else {
			if body.When != "" {
				return nil, errInvalid
			}
			if _, err := st.scheduledUpdate(ctx, owner, id, body.Action); err != nil {
				return nil, err
			}
		}
		row, plain, err := st.scheduledGet(ctx, owner, id)
		if err != nil {
			return nil, err
		}
		var p schedPayload
		text := ""
		if json.Unmarshal(plain, &p) == nil {
			text = p.Text
		}
		return apiSched(row, text), nil
	default:
		return nil, errMethod
	}
}

func (s *server) createSchedule(ctx context.Context, st *store, owner int64, body scheduleCreateBody) (apiSchedule, error) {
	if body.Kind == interestBriefKind {
		if len(body.Accounts) > 0 || body.Text != "" || body.ConversationID != "" {
			return apiSchedule{}, errInvalid
		}
		grant, err := s.interestAccess(owner)
		if err != nil {
			return apiSchedule{}, err
		}
		if body.IncludeJobs && !grant.Jobs {
			return apiSchedule{}, errDenied
		}
		grant.Jobs = body.IncludeJobs
		if len(grant.Sources) == 0 && !grant.Jobs {
			return apiSchedule{}, errInvalid
		}
		spec, next, err := interestDailySchedule(body.When, time.Now())
		if err != nil {
			return apiSchedule{}, err
		}
		row, err := st.createScheduledPayload(ctx, owner, interestBriefKind, spec, randomID(), schedPayload{Text: "个人兴趣简报", Interest: &grant}, next)
		return apiSched(row, "个人兴趣简报"), err
	}
	if body.IncludeJobs {
		return apiSchedule{}, errInvalid
	}
	if body.Kind == gmailBriefKind {
		if s.googleApps == nil || body.Text != "" || body.ConversationID != "" || body.When != briefSpec {
			return apiSchedule{}, errInvalid
		}
		return st.createGmailBrief(ctx, owner, body.Accounts)
	}
	if len(body.Accounts) != 0 {
		return apiSchedule{}, errInvalid
	}
	conv := strings.TrimSpace(body.ConversationID)
	if conv == "" {
		conv = randomID()
	} else if !validID.MatchString(conv) {
		return apiSchedule{}, errInvalid
	}
	args := scheduleCreateArgs{Kind: body.Kind, When: body.When, Text: body.Text}
	row, err := args.create(ctx, st, owner, conv)
	return apiSched(row, strings.TrimSpace(args.Text)), err
}

// todayDigest describes one connected Gmail account's digest subscription for
// the iOS today view.
type todayDigest struct {
	Account string `json:"account"`
	Email   string `json:"email"`
	Enabled bool   `json:"enabled"`
	Cutoff  int64  `json:"cutoff,omitempty"`
	Latest  string `json:"latest,omitempty"`
	Problem string `json:"problem,omitempty"`
}

// today aggregates what the app can show without a model call: upcoming
// scheduled tasks and per-account digest state.
func (s *server) today(ctx context.Context, st *store, owner int64, r *http.Request) (any, error) {
	digests := []todayDigest{}
	if s.googleApps != nil {
		grants, err := st.connectionList(ctx, owner, "")
		if err != nil {
			return nil, err
		}
		for _, g := range grants {
			if g.Account.Kind != "gmail" {
				continue
			}
			setting, err := st.digestSetting(ctx, owner, g, "status")
			if err != nil {
				return nil, err
			}
			digests = append(digests, todayDigest{Account: g.Account.ID, Email: g.Account.Email,
				Enabled: setting.Enabled, Cutoff: setting.Cutoff, Latest: setting.Latest, Problem: setting.Problem})
		}
	}
	tasks, err := st.scheduledPayloads(ctx, owner)
	if err != nil {
		return nil, err
	}
	soon := time.Now().Add(24 * time.Hour)
	upcoming := []apiSchedule{}
	for _, t := range tasks {
		if t.Status == "active" && t.NextRunAt > 0 && time.Unix(t.NextRunAt, 0).Before(soon) {
			upcoming = append(upcoming, t)
		}
	}
	sort.Slice(upcoming, func(i, j int) bool { return upcoming[i].NextRunAt < upcoming[j].NextRunAt })
	if len(upcoming) > 8 {
		upcoming = upcoming[:8]
	}
	return map[string]any{
		"digests":   digests,
		"scheduled": upcoming,
		"tasks":     len(tasks),
	}, nil
}

// A daily briefing has one Beijing wall-clock time, never an interval or a
// multi-fire cron. The user can choose the time without changing the source grant.
func interestDailySchedule(when string, now time.Time) (string, time.Time, error) {
	if when == "" {
		when = "@daily 08:00"
	}
	if !interestDailyPattern.MatchString(when) {
		return "", time.Time{}, errInvalid
	}
	sch, err := schedule.Parse(when, now)
	if err != nil {
		return "", time.Time{}, errInvalid
	}
	next, ok := sch.First(now)
	if !ok {
		return "", time.Time{}, errInvalid
	}
	return sch.String(), next, nil
}
