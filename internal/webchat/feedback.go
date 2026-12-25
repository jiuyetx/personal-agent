package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// The link is stored only inside the owner's encrypted turn. Clients cannot
// submit a trace ID, an experiment label or an arbitrary feedback string.
type feedbackRef struct {
	ID     string `json:"trace_id"`
	Day    string `json:"day"`
	Rating int    `json:"rating"`
}

const ratingFile = "ratings-2006-01-02.json"

func ratingDay(day string) bool {
	now := time.Now().UTC()
	return day >= now.AddDate(0, 0, 1-retentionDays).Format(time.DateOnly) && day <= now.Format(time.DateOnly)
}

func (j *journal) ratings(day string) (map[string]int, error) {
	date, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return nil, errInvalid
	}
	raw, err := os.ReadFile(filepath.Join(j.dir, date.Format(ratingFile)))
	entries := make(map[string]int)
	if errors.Is(err, os.ErrNotExist) {
		return entries, nil
	}
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(raw, &entries) != nil || entries == nil {
		return nil, errors.New("invalid ratings")
	}
	return entries, nil
}

// Keep one current vote per response, even when clients retry. Atomic rename
// allows concurrent readers to see either complete version of a day's votes.
func (j *journal) rate(ref feedbackRef, rating int) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !ratingDay(ref.Day) || !validID.MatchString(ref.ID) {
		return errMissing
	}
	entries, err := j.ratings(ref.Day)
	if err != nil {
		return err
	}
	if entries[ref.ID] == rating {
		return nil
	}
	if rating == 0 {
		delete(entries, ref.ID)
	} else {
		entries[ref.ID] = rating
	}
	f, err := os.CreateTemp(j.dir, ".rating-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(entries)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	date, _ := time.Parse(time.DateOnly, ref.Day)
	return os.Rename(f.Name(), filepath.Join(j.dir, date.Format(ratingFile)))
}

// History is still usable when ratings have expired or are unavailable.
func (j *journal) hydrateRatings(rows []turn) {
	cache := make(map[string]map[string]int)
	for i := range rows {
		ref := rows[i].Feedback
		if ref == nil {
			continue
		}
		if !ratingDay(ref.Day) {
			rows[i].Feedback = nil
			continue
		}
		if _, ok := cache[ref.Day]; !ok {
			cache[ref.Day], _ = j.ratings(ref.Day)
		}
		if cache[ref.Day] == nil {
			rows[i].Feedback = nil
			continue
		}
		ref.Rating = cache[ref.Day][ref.ID]
	}
}

func (s *server) feedback(w http.ResponseWriter, r *http.Request) {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	if r.Header.Get("X-Webchat-Session") == "" {
		reply(w, 401, nil)
		return
	}
	var q struct {
		ID       string `json:"conversation_id"`
		Revision int64  `json:"revision"`
		Rating   *int   `json:"rating"`
	}
	if readSmallJSON(w, r, &q) != nil || !validID.MatchString(q.ID) || q.Revision < 1 || q.Revision == math.MaxInt64 ||
		q.Rating == nil || *q.Rating < -1 || *q.Rating > 1 {
		reply(w, 400, nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	rows, err := s.store.history(ctx, owner, q.ID, q.Revision+1)
	if err == nil {
		if len(rows) == 0 || rows[len(rows)-1].Revision != q.Revision || rows[len(rows)-1].Feedback == nil {
			err = errMissing
		} else {
			err = s.journal.rate(*rows[len(rows)-1].Feedback, *q.Rating)
		}
	}
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	w.WriteHeader(204)
}
