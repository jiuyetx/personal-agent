package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"personal-agent/internal/workflow"
)

type workflowInput struct {
	ID       string             `json:"id"`
	Kind     string             `json:"kind"`
	Page     string             `json:"page,omitempty"`
	Query    string             `json:"query,omitempty"`
	Goal     string             `json:"goal_id,omitempty"`
	Gmail    string             `json:"gmail_account,omitempty"`
	Calendar string             `json:"calendar_account,omitempty"`
	Summary  bool               `json:"summary,omitempty"`
	Task     *personalTaskInput `json:"task,omitempty"`
}

type workflowArtifact struct {
	Title  string `json:"title"`
	Source string `json:"source,omitempty"`
	Text   string `json:"text"`
}

type workflowUsage struct {
	Tokens    int      `json:"tokens"`
	Calls     int      `json:"calls"`
	Cost      *float64 `json:"cost_cny,omitempty"`
	Estimated bool     `json:"estimated"`
}

func (u *workflowUsage) add(v workflowUsage) {
	if v.Calls == 0 {
		return
	}
	if u.Calls == 0 {
		u.Cost = v.Cost
	} else if u.Cost != nil && v.Cost != nil {
		total := *u.Cost + *v.Cost
		u.Cost = &total
	} else {
		u.Cost = nil
	}
	u.Tokens += v.Tokens
	u.Calls += v.Calls
	u.Estimated = u.Estimated || v.Estimated
}

type workflowState struct {
	Run        workflow.Run
	Input      workflowInput
	Artifacts  map[string][]workflowArtifact
	Usage      workflowUsage
	Useful     *bool
	Connection *connectionRequired `json:",omitempty"`
}

type workflowRef struct {
	Owner int64
	ID    string
}

func workflowBinding(ref workflowRef) []byte {
	return []byte(fmt.Sprintf("webchat/workflow/v1/%d/%s", ref.Owner, ref.ID))
}

func (s *store) workflowSeal(ref workflowRef, v workflowState) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return s.aead.Seal(nil, nil, data, workflowBinding(ref)), nil
}

func (s *store) workflowLoad(ctx context.Context, tx pgx.Tx, ref workflowRef, lock bool) (workflowState, error) {
	query := "SELECT payload FROM webchat.workflows WHERE owner_id=$1 AND id=$2"
	if lock {
		query += " FOR UPDATE"
	}
	var data []byte
	var v workflowState
	err := tx.QueryRow(ctx, query, ref.Owner, ref.ID).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, errMissing
	}
	if err != nil {
		return v, err
	}
	return s.workflowOpen(ref, data)
}

func (s *store) workflowOpen(ref workflowRef, data []byte) (workflowState, error) {
	var v workflowState
	plain, err := s.aead.Open(nil, nil, data, workflowBinding(ref))
	if err != nil {
		return v, err
	}
	err = json.Unmarshal(plain, &v)
	return v, err
}

func workflowDue(v workflow.Run) *time.Time {
	switch v.Status {
	case workflow.Paused, workflow.Failed:
		return &v.Deadline
	case workflow.Active:
		next := v.Deadline
		for _, step := range v.Steps {
			if step.Token != "" {
				next = v.Deadline
				if step.LeaseUntil.Before(next) {
					next = step.LeaseUntil
				}
				break
			}
			if step.Finished.IsZero() && !step.Next.IsZero() && step.Next.Before(next) {
				next = step.Next
			}
		}
		return &next
	default:
		return nil
	}
}

func (s *store) workflowCreate(ctx context.Context, ref workflowRef, v workflowState) (workflowState, error) {
	sealed, err := s.workflowSeal(ref, v)
	if err != nil {
		return v, err
	}
	err = s.scoped(ctx, ref.Owner, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", fmt.Sprintf("webchat/workflows/%d", ref.Owner)); err != nil {
			return err
		}
		if v.Input.Task != nil {
			if v.Input.Task.WatchAccount != "" {
				var ready bool
				err := tx.QueryRow(ctx, `SELECT calendar=$2 AND changed_at=$3 FROM webchat.followup_settings WHERE owner_id=$1 FOR SHARE`,
					ref.Owner, v.Input.Task.WatchAccount, v.Input.Task.WatchChanged).Scan(&ready)
				if err != nil {
					return err
				}
				if !ready {
					return errConflict
				}
			}
			match, err := s.findPersonalTask(ctx, tx, ref.Owner, v.Input.Task)
			if err != nil {
				return err
			}
			if match != nil {
				v = *match
				return nil
			}
			if err := ensureFollowups(ctx, tx, ref.Owner); err != nil {
				return err
			}
		}
		existing, err := s.workflowLoad(ctx, tx, ref, false)
		if err == nil {
			if existing.Input != v.Input {
				return errConflict
			}
			v = existing
			return nil
		}
		if !errors.Is(err, errMissing) {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO webchat.workflows(owner_id,id,kind,status,due_at,created_at,payload)
			SELECT $1,$2,$3,$4,$5,$6,$7
			WHERE (SELECT count(*) FROM webchat.workflows WHERE owner_id=$1 AND status IN ('active','paused','failed')) < 10
			  AND (SELECT count(*) FROM webchat.workflows WHERE owner_id=$1 AND created_at >= now()-interval '1 day') < 50`,
			ref.Owner, ref.ID, v.Run.Kind, v.Run.Status, workflowDue(v.Run), v.Run.Created, sealed)
		if err == nil && tag.RowsAffected() == 0 {
			return errBusy
		}
		return err
	})
	return v, err
}

func (s *store) workflowChange(ctx context.Context, ref workflowRef, change func(*workflowState) bool) (workflowState, error) {
	var v workflowState
	err := s.scoped(ctx, ref.Owner, func(tx pgx.Tx) error {
		var err error
		v, err = s.workflowLoad(ctx, tx, ref, change != nil)
		if err != nil || change == nil {
			return err
		}
		previous := v.Run.Status
		if !change(&v) {
			return nil
		}
		data, err := s.workflowSeal(ref, v)
		if err != nil {
			return err
		}
		var finish *time.Time
		if v.Run.Status == workflow.Failed || !v.Run.Live() {
			finish = &v.Run.Updated
		}
		attempts, retries := 0, 0
		for _, step := range v.Run.Steps {
			attempts += step.Attempts
			retries += max(0, step.Attempts-1)
		}
		_, err = tx.Exec(ctx, `UPDATE webchat.workflows SET status=$3,due_at=$4,finished_at=$5,
			attempts=$6,retries=$7,model_tokens=$8,model_calls=$9,model_cost=$10,model_estimated=$11,useful=$12,payload=$13
			WHERE owner_id=$1 AND id=$2`, ref.Owner, ref.ID, v.Run.Status, workflowDue(v.Run), finish, attempts,
			retries, v.Usage.Tokens, v.Usage.Calls, v.Usage.Cost, v.Usage.Estimated, v.Useful, data)
		if err != nil || previous == v.Run.Status || (v.Run.Status != workflow.Completed && v.Run.Status != workflow.Failed) {
			return err
		}
		key := fmt.Sprintf("%s/%s/%d", ref.ID, v.Run.Status, v.Run.Updated.UnixMicro())
		return s.recordAgentEvent(ctx, tx, ref.Owner, eventID("workflow", key), false, true,
			agentEvent{Target: ref.ID, TargetKind: "workflow"})
	})
	return v, err
}

type workflowListRow struct {
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	Title   string          `json:"title,omitempty"`
	Status  workflow.Status `json:"status"`
	Created time.Time       `json:"created_at"`
}

func (s *store) workflowList(ctx context.Context, owner int64) ([]workflowListRow, error) {
	out := []workflowListRow{}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id,kind,status,created_at,CASE WHEN kind='personal_task' THEN payload END FROM webchat.workflows
			WHERE owner_id=$1 ORDER BY created_at DESC,id LIMIT 50`, owner)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var row workflowListRow
			var sealed []byte
			if err := rows.Scan(&row.ID, &row.Kind, &row.Status, &row.Created, &sealed); err != nil {
				return err
			}
			if sealed != nil {
				task, err := s.workflowOpen(workflowRef{owner, row.ID}, sealed)
				if err != nil {
					return err
				}
				row.Title = task.title()
			}
			out = append(out, row)
		}
		return rows.Err()
	})
	return out, err
}

// Search the bounded list's owner-encrypted outputs, returning only run metadata.
func (s *store) workflowSearch(ctx context.Context, owner int64, rows []workflowListRow, query string) ([]workflowListRow, error) {
	out := []workflowListRow{}
	query = strings.ToLower(query)
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		for _, row := range rows {
			if strings.Contains(strings.ToLower(workflowLabel(row.Kind)+" "+row.Title), query) {
				out = append(out, row)
				continue
			}
			if row.Status != workflow.Completed {
				continue
			}
			v, err := s.workflowLoad(ctx, tx, workflowRef{owner, row.ID}, false)
			if errors.Is(err, errMissing) {
				continue
			}
			if err != nil {
				return err
			}
			found := false
			for _, key := range []string{"report", "summary"} {
				for _, a := range v.Artifacts[key] {
					if strings.Contains(strings.ToLower(a.Title+"\n"+a.Text), query) {
						found = true
						break
					}
				}
			}
			if found {
				out = append(out, row)
			}
		}
		return nil
	})
	return out, err
}

type workflowMetrics struct {
	Kind        string   `json:"kind"`
	Total       int      `json:"total"`
	Completed   int      `json:"completed"`
	Failed      int      `json:"failed"`
	Expired     int      `json:"expired"`
	Cancelled   int      `json:"cancelled"`
	Attempts    int      `json:"attempts"`
	Retries     int      `json:"retries"`
	Useful      int      `json:"useful"`
	Rated       int      `json:"rated"`
	ModelTokens int      `json:"model_tokens"`
	ModelCalls  int      `json:"model_calls"`
	Cost        *float64 `json:"cost_cny,omitempty"`
	Estimated   int      `json:"estimated_runs"`
	MeanSeconds *float64 `json:"mean_completed_seconds,omitempty"`
}

func (s *store) workflowMetrics(ctx context.Context, owner int64) ([]workflowMetrics, error) {
	out := []workflowMetrics{}
	err := s.scoped(ctx, owner, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT kind,count(*),count(*) FILTER (WHERE status='completed'),
			count(*) FILTER (WHERE status='failed'),count(*) FILTER (WHERE status='expired'),
			count(*) FILTER (WHERE status='cancelled'),sum(attempts),sum(retries),
			count(*) FILTER (WHERE useful), count(useful), sum(model_tokens),sum(model_calls),
			CASE WHEN count(*) FILTER (WHERE model_calls>0 AND model_cost IS NULL)=0
			     THEN coalesce(sum(model_cost),0) END,
			count(*) FILTER (WHERE model_estimated),
			avg(extract(epoch FROM finished_at-created_at)) FILTER (WHERE status='completed')::double precision
			FROM webchat.workflows WHERE owner_id=$1 AND created_at >= now()-interval '30 days'
			GROUP BY kind ORDER BY kind`, owner)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m workflowMetrics
			if err := rows.Scan(&m.Kind, &m.Total, &m.Completed, &m.Failed, &m.Expired, &m.Cancelled, &m.Attempts, &m.Retries,
				&m.Useful, &m.Rated, &m.ModelTokens, &m.ModelCalls, &m.Cost, &m.Estimated, &m.MeanSeconds); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}
