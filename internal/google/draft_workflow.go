package google

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"personal-agent/internal/chat"
	"personal-agent/internal/observe"
)

const draftAttempts = 3

var draftInvalid = errors.New("invalid draft")

func draftFailure(id string) error {
	return errors.New("暂未生成有效草稿。工作流记录可用 /google trace " + id + " 查看。")
}

type draftRun struct {
	Created, LeaseUntil   time.Time
	Attempts              int
	Phase                 phase
	Project, Body, Ticket string
}

func (r *run) draftID() string {
	if r.jobID == "" {
		return r.id
	}
	sum := sha256.Sum256([]byte("google-draft\x00" + r.Epoch + "\x00" + r.project + "\x00" + r.jobID))
	return hex.EncodeToString(sum[:16])
}

func (r *run) generateDraft(question string) (string, string, error) {
	id := r.draftID()
	d := r.Drafts[id]
	if d.Phase != "" && d.Project != r.project {
		return "", "", changed
	}
	if d.Phase == validated || d.Phase == pending {
		return d.Body, id, nil
	}
	if time.Now().Before(d.LeaseUntil) {
		r.retryAt = d.LeaseUntil
		return "", "", draftFailure(id)
	}
	if d.Phase == failed {
		return "", "", draftFailure(id)
	}
	if d.Attempts >= draftAttempts {
		d.Phase = failed
		r.Drafts[id] = d
		if err := r.transition(id, "llm", "uncertain", failed, time.Now()); err != nil {
			return "", "", err
		}
		slog.Warn("Google workflow exhausted model attempts", "stage", "llm", "attempts", draftAttempts)
		return "", "", draftFailure(id)
	}
	if d.Created.IsZero() {
		if len(r.Drafts) >= 100 {
			return "", "", errors.New("草稿请求过多，请稍后重试。")
		}
		d.Created, d.Project = time.Now(), r.project
	}
	for d.Attempts < draftAttempts {
		start := time.Now()
		d.Attempts++
		d.Phase, d.LeaseUntil = generating, start.Add(commandTimeout)
		r.Drafts[id] = d
		if err := r.transition(id, "llm", "started", generating, start); err != nil {
			if errors.Is(err, ErrStaleRevision) && r.jobID != "" {
				r.retryAt = start.Add(time.Second)
			}
			return "", "", err
		}
		ctx, cancel := context.WithTimeout(r.ctx, 18*time.Second)
		prompt := "只输出一个 JSON 对象，唯一字段为 body，值为非空纯文本回信，不超过 600 字。不要输出 Markdown 围栏、邮件头、收件人、工具调用或其他字段。\n"
		if d.Attempts > 1 {
			prompt += "前一次未得到有效草稿，请严格遵循 JSON 格式重新生成。\n"
		}
		raw, err := r.model.Complete(ctx, chat.Request{Question: prompt + question})
		if err == nil {
			err = ctx.Err()
		}
		cancel()
		outcome := "error"
		if err == nil {
			d.Body, err = decodeDraft(raw)
			outcome = "invalid"
		}
		observe.Step(r.ctx, "model", start, err, 0)
		d.LeaseUntil = time.Time{}
		switch {
		case err == nil:
			d.Phase, outcome = validated, "ok"
		case d.Attempts == draftAttempts:
			d.Phase = failed
		}
		r.Drafts[id] = d
		if err := r.transition(id, "llm", outcome, d.Phase, start); err != nil {
			return "", "", err
		}
		if d.Phase == validated {
			return d.Body, id, nil
		}
	}
	slog.Warn("Google workflow exhausted model attempts", "stage", "llm", "attempts", draftAttempts)
	return "", "", draftFailure(id)
}

// Accept exactly one body. The model has no way to set delivery metadata.
func decodeDraft(raw string) (string, error) {
	if len(raw) > 8192 || !utf8.ValidString(raw) {
		return "", draftInvalid
	}
	d := json.NewDecoder(strings.NewReader(raw))
	open, err := d.Token()
	if err != nil || open != json.Delim('{') {
		return "", draftInvalid
	}
	key, err := d.Token()
	if err != nil || key != "body" {
		return "", draftInvalid
	}
	var body string
	if d.Decode(&body) != nil || !safeLine(body, 600) {
		return "", draftInvalid
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return "", draftInvalid
	}
	if _, err := d.Token(); err != io.EOF {
		return "", draftInvalid
	}
	return strings.TrimSpace(body), nil
}
