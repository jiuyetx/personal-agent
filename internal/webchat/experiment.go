package webchat

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"personal-agent/internal/webprompt"
)

type variant struct {
	Prompt string `json:"prompt"`
	Model  string `json:"model"`
}

type exposure struct {
	ID      int    `json:"id"`
	Version string `json:"version"`
	Arm     string `json:"arm"`
	variant
}

type experiment struct {
	ID       int     `json:"id"`
	Audience string  `json:"audience"`
	Users    []int64 `json:"users"`
	Rollout  int     `json:"rollout_percent"`
	BPercent int     `json:"b_percent"`
	A        variant `json:"a"`
	B        variant `json:"b"`
	selected map[int64]bool
	version  string
}

var errExperiment = errors.New("invalid Web Chat experiment configuration")

// Experiments are optional. An invalid experiment must never accidentally
// expand a restricted audience to all accounts.
func loadExperiment(path, primary, fast string) (*experiment, error) {
	if path == "" {
		return nil, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errExperiment
	}
	defer file.Close()
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(raw) > limit {
		return nil, errExperiment
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var e experiment
	if d.Decode(&e) != nil || d.Decode(new(any)) != io.EOF ||
		e.ID <= 0 || e.ID > 999999999 || e.Rollout < 1 || e.Rollout > 100 ||
		e.BPercent < 1 || e.BPercent > 100 || e.A == e.B {
		return nil, errExperiment
	}
	switch e.Audience {
	case "all":
		if e.Users != nil {
			return nil, errExperiment
		}
	case "selected":
		if len(e.Users) == 0 {
			return nil, errExperiment
		}
		e.selected = make(map[int64]bool, len(e.Users))
		for _, id := range e.Users {
			if id <= 0 || e.selected[id] {
				return nil, errExperiment
			}
			e.selected[id] = true
		}
		e.Users = nil
	default:
		return nil, errExperiment
	}
	for _, v := range []variant{e.A, e.B} {
		if webprompt.Text(v.Prompt) == "" {
			return nil, errExperiment
		}
		switch v.Model {
		case "auto", "primary":
		case "fast":
			if fast == "" || fast == primary {
				return nil, errExperiment
			}
		default:
			return nil, errExperiment
		}
	}
	// Separate results when templates or models change, without writing their
	// contents, model names, or the private account list to the journal.
	raw, _ = json.Marshal([]any{e.ID, e.Audience, e.Rollout, e.BPercent, e.A, e.B,
		webprompt.Text(e.A.Prompt), webprompt.Text(e.B.Prompt), primary, fast})
	sum := sha256.Sum256(raw)
	e.version = fmt.Sprintf("%x", sum[:6])
	return &e, nil
}

// Independent draws keep the A/B split stable when rollout is expanded.
func (e *experiment) assign(owner int64) *exposure {
	if e == nil || owner <= 0 || (e.Audience == "selected" && !e.selected[owner]) {
		return nil
	}
	draw := func(domain string) int {
		h := sha256.Sum256([]byte(fmt.Sprintf("webchat/ab/%s/%d/%d", domain, e.ID, owner)))
		return int(binary.BigEndian.Uint64(h[:8]) % 100)
	}
	if draw("rollout") >= e.Rollout {
		return nil
	}
	if draw("arm") < e.BPercent {
		return &exposure{e.ID, e.version, "B", e.B}
	}
	return &exposure{e.ID, e.version, "A", e.A}
}
