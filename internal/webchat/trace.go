package webchat

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"

	"personal-agent/internal/observe"
	"personal-agent/internal/workflow"
)

func randomID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

var validID = regexp.MustCompile("^[a-f0-9]{32}$")

// Only fixed stage names and computed metadata cross this boundary. Never
// accept an error string, request, header or conversation as an attribute.
// Owner is recorded once at admission so the operator trace view can attribute
// cost and latency per account; it never appears in span attributes.
type span struct {
	Stage    string `json:"stage"`
	Offset   int64  `json:"offset_us"`
	Duration int64  `json:"duration_us"`
	OK       bool   `json:"ok"`
}

type trace struct {
	Decisions   []observe.Decision `json:"policy_decisions,omitempty"`
	Events      []workflow.Event   `json:"task_events,omitempty"`
	Action      string             `json:"task_action,omitempty"`
	TaskStatus  string             `json:"task_status,omitempty"`
	Calls       []observe.Call     `json:"model_calls,omitempty"`
	Owner       int64              `json:"owner,omitempty"`
	ID          string             `json:"trace_id"`
	Start       time.Time          `json:"start"`
	Status      int                `json:"status"` // 0 is a durable admission record without a result yet.
	Duration    int64              `json:"duration_us"`
	Entry       string             `json:"entry,omitempty"`
	Stream      string             `json:"stream,omitempty"`
	FirstAnswer int64              `json:"first_answer_us,omitempty"`
	StreamError string             `json:"stream_error,omitempty"`
	ErrorKind   string             `json:"error_kind,omitempty"`
	Spans       []span             `json:"spans"`
}

// traceSpanMu serializes concurrent span appends from parallel read-only tools
// without embedding a non-copyable sync.Mutex in the value-copied trace struct.
var traceSpanMu sync.Mutex

func (t *trace) step(stage string, run func() error) (err error) {
	start := time.Now()
	ok := false
	defer func() {
		s := span{stage, start.Sub(t.Start).Microseconds(), time.Since(start).Microseconds(), ok}
		traceSpanMu.Lock()
		t.Spans = append(t.Spans, s)
		traceSpanMu.Unlock()
	}()
	err = run()
	ok = err == nil
	return err
}

const retentionDays = 7
const traceFile = "webchat-2006-01-02.jsonl"

type journal struct {
	dir     string
	mu      sync.Mutex
	cleaned string
	mode    os.FileMode
}

func openJournal(dir string) (*journal, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("trace directory must be absolute")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0027 != 0 {
		return nil, errors.New("private trace directory required")
	}
	j := &journal{dir: dir, mode: 0600}
	// A pre-provisioned read-only operator group can run the viewer under a separate UID.
	if info.Mode().Perm()&0050 == 0050 {
		j.mode = 0640
	}
	if err := j.prune(time.Now().UTC()); err != nil {
		return nil, err
	}
	return j, nil
}

func (j *journal) prune(now time.Time) error {
	day := now.Format(time.DateOnly)
	if day == j.cleaned {
		return nil
	}
	files, err := os.ReadDir(j.dir)
	if err != nil {
		return err
	}
	for _, file := range files {
		if !file.Type().IsRegular() {
			continue
		}
		date, err := time.Parse(traceFile, file.Name())
		if err == nil && !date.After(now.AddDate(0, 0, -retentionDays)) {
			if err := os.Remove(filepath.Join(j.dir, file.Name())); err != nil {
				return err
			}
		}
	}
	j.cleaned = day
	return nil
}

func (j *journal) record(t *trace) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.prune(time.Now().UTC()); err != nil {
		return err
	}
	path := filepath.Join(j.dir, t.Start.UTC().Format(traceFile))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, j.mode)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := json.NewEncoder(f).Encode(t); err != nil {
		return err
	}
	return f.Sync()
}

// Read merged records across the 7-day retention window, using the read-only
// per-day cache and returning either one exact trace ID or the 100 most recent.
func recent(dir, id string) ([]trace, error) {
	now := time.Now().UTC()
	rows, _, err := loadTraces(dir, now.AddDate(0, 0, -(retentionDays-1)), now, true)
	if err != nil {
		return nil, err
	}
	if id != "" {
		for _, row := range rows {
			if row.ID == id {
				return []trace{row}, nil
			}
		}
		return nil, nil
	}
	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].Start.Equal(rows[j].Start) {
			return rows[i].Start.After(rows[j].Start)
		}
		return rows[i].ID < rows[j].ID
	})
	return rows[:min(100, len(rows))], nil
}

//go:embed traces.html
var traceHTML string

var tracePage = template.Must(template.New("traces").Funcs(template.FuncMap{
	"ms":  func(us int64) float64 { return float64(us) / 1000 },
	"pct": func(us, total int64) float64 { return 100 * float64(us) / float64(max(total, 1)) },
}).Parse(traceHTML))

// Viewer is started separately, with no chat credentials or database access.
func Viewer(dir, password string) (http.Handler, error) {
	if !filepath.IsAbs(dir) || len(password) < 32 {
		return nil, errors.New("trace directory or password invalid")
	}
	expected := sha256.Sum256([]byte(password))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		privateHeaders(w)
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
		user, pass, ok := r.BasicAuth()
		got := sha256.Sum256([]byte(pass))
		if !ok || user != "operator" || subtle.ConstantTimeCompare(got[:], expected[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="webchat trace"`)
			w.WriteHeader(401)
			return
		}
		if r.Method != "GET" || r.URL.Path != "/" {
			w.WriteHeader(404)
			return
		}
		id := r.URL.Query().Get("id")
		if id != "" && !validID.MatchString(id) {
			w.WriteHeader(400)
			return
		}
		traces, err := recent(dir, id)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = tracePage.Execute(w, traces)
	}), nil
}
