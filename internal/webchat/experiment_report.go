package webchat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Descriptive request-level metrics. Do not attribute a fallback to the
// control arm, or infer helpfulness from delivery, speed or absence of a vote.
type armReport struct {
	exposure
	Active        bool     `json:"active"`
	Requests      int      `json:"requests"`
	Success       int      `json:"success"`
	Helpful       int      `json:"helpful"`
	Unhelpful     int      `json:"unhelpful"`
	Fallbacks     int      `json:"fallbacks"`
	Blocked       int      `json:"blocked"`
	P50           int64    `json:"p50_us"`
	P95           int64    `json:"p95_us"`
	FirstToken    int64    `json:"first_token_p50_us"`
	StreamSamples int      `json:"stream_samples"`
	Calls         int      `json:"calls"`
	Input         int64    `json:"input_tokens"`
	Output        int64    `json:"output_tokens"`
	Estimated     int      `json:"estimated_calls"`
	Priced        int      `json:"priced_calls"`
	Cost          *float64 `json:"cost_cny"`
	latencies     []int64
	first         []int64
}

func (a *armReport) add(t *trace, rating int) {
	a.Requests++
	if t.Status == 200 {
		a.Success++
		a.latencies = append(a.latencies, t.Duration)
		switch rating {
		case 1:
			a.Helpful++
		case -1:
			a.Unhelpful++
		}
	}
	var first int64
	for _, c := range t.Calls {
		if c.Failure == "budget" {
			a.Blocked++
			continue
		}
		if c.Fallback {
			a.Fallbacks++
		}
		a.Calls++
		a.Input += int64(c.Input)
		a.Output += int64(c.Output)
		if c.Estimated {
			a.Estimated++
		}
		if c.Cost != nil {
			if a.Cost == nil {
				a.Cost = new(float64)
			}
			*a.Cost += *c.Cost
			a.Priced++
		}
		if t.Status == 200 && first == 0 && c.TTFT > 0 {
			// Include work done before the successful model attempt.
			first = c.Offset + c.TTFT
		}
	}
	if first > 0 {
		a.first = append(a.first, first)
	}
}

func (a *armReport) finish() {
	if n := len(a.latencies); n > 0 {
		sort.Slice(a.latencies, func(i, j int) bool { return a.latencies[i] < a.latencies[j] })
		a.P50 = a.latencies[(n-1)/2]
		a.P95 = a.latencies[(95*n-1)/100]
	}
	if n := len(a.first); n > 0 {
		sort.Slice(a.first, func(i, j int) bool { return a.first[i] < a.first[j] })
		a.FirstToken = a.first[(n-1)/2]
		a.StreamSamples = n
	}
	a.latencies = nil
	a.first = nil
}

// Scan each day once. The recent-traces endpoint intentionally has a 100-row
// cap, which would bias experiments toward the busiest or most recent arm.
func (j *journal) scanExposures(ctx context.Context, day time.Time, add func(*trace, int)) error {
	f, err := os.Open(filepath.Join(j.dir, day.Format(traceFile)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	votes, err := j.ratings(day.Format(time.DateOnly))
	if err != nil {
		return err
	}
	scan := bufio.NewScanner(f)
	seen := make(map[string]bool)
	for scan.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var t trace
		if json.Unmarshal(scan.Bytes(), &t) != nil || t.Experiment == nil || t.Status == 0 ||
			!validID.MatchString(t.ID) || seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		add(&t, votes[t.ID])
	}
	return scan.Err()
}

func (s *server) experimentReport(ctx context.Context, now time.Time) ([]*armReport, error) {
	groups := make(map[exposure]*armReport)
	rows := []*armReport{}
	group := func(x exposure) *armReport {
		if groups[x] == nil {
			groups[x] = &armReport{exposure: x}
			rows = append(rows, groups[x])
		}
		return groups[x]
	}
	if e := s.experiment; e != nil {
		group(exposure{e.ID, e.version, "A", e.A}).Active = true
		group(exposure{e.ID, e.version, "B", e.B}).Active = true
	}
	for i := 0; i < retentionDays; i++ {
		err := s.journal.scanExposures(ctx, now.UTC().AddDate(0, 0, -i), func(t *trace, rating int) {
			group(*t.Experiment).add(t, rating)
		})
		if err != nil {
			return nil, err
		}
	}
	for _, a := range rows {
		a.finish()
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Active != b.Active {
			return a.Active
		}
		if a.ID != b.ID {
			return a.ID > b.ID
		}
		if a.Version != b.Version {
			return a.Version < b.Version
		}
		return a.Arm < b.Arm
	})
	return rows, nil
}

func (s *server) experiments(w http.ResponseWriter, r *http.Request) {
	if !s.allowOperator(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	rows, err := s.experimentReport(ctx, time.Now())
	reply(w, status(err), rows)
}
