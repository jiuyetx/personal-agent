package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"personal-agent/internal/semantic"
)

// ReviewSnapshot contains only the project's authorized notes at one instant.
// Unlike the legacy global search, an empty project is the default project.
type ReviewSnapshot struct {
	notes []Note
}

type Revision struct {
	ID, Fingerprint string
}

func (i Index) ReviewSnapshot(project string, at time.Time) (ReviewSnapshot, error) {
	notes, err := i.loadRows()
	if err != nil {
		return ReviewSnapshot{}, err
	}
	var snap ReviewSnapshot
	for _, n := range notes {
		if n.Project == project && active(n, at) {
			snap.notes = append(snap.notes, n)
		}
	}
	return snap, nil
}

func active(n Note, at time.Time) bool {
	if n.Revoked || at.IsZero() {
		return false
	}
	parse := func(s string) (time.Time, error) {
		if strings.Contains(s, "T") {
			return time.Parse(time.RFC3339, s)
		}
		return time.ParseInLocation(time.DateOnly, s, time.FixedZone("UTC+08", 8*60*60))
	}
	if n.ValidFrom != "" {
		t, e := parse(n.ValidFrom)
		if e != nil || at.Before(t) {
			return false
		}
	}
	if n.ValidUntil != "" {
		t, e := parse(n.ValidUntil)
		if e != nil || !at.Before(t) {
			return false
		}
	}
	return true
}

func (s ReviewSnapshot) Search(ctx context.Context, scorer semantic.Scorer, query string, limit int) ([]Hit, error) {
	if limit < 1 || limit > 12 {
		return nil, fmt.Errorf("候选数量超出范围")
	}
	return rank(ctx, scorer, query, "", s.notes, "", limit)
}

func (s ReviewSnapshot) Revision(id string) (Revision, bool) {
	for _, n := range s.notes {
		if n.ID == id {
			raw, _ := json.Marshal(n)
			return Revision{ID: id, Fingerprint: fmt.Sprintf("%x", sha256.Sum256(raw))}, true
		}
	}
	return Revision{}, false
}

// Current rereads the index. The old content must not be sent if even one
// referenced note moved projects, changed version, expired, or disappeared.
func (i Index) Current(project string, revisions []Revision, at time.Time) bool {
	if len(revisions) == 0 {
		return false
	}
	snap, err := i.ReviewSnapshot(project, at)
	if err != nil {
		return false
	}
	for _, want := range revisions {
		got, ok := snap.Revision(want.ID)
		if !ok || got != want {
			return false
		}
	}
	return true
}
