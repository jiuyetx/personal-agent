package webchat

import (
	"bufio"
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
	Decisions  []observe.Decision `json:"policy_decisions,omitempty"`
	Events     []workflow.Event   `json:"task_events,omitempty"`
	Action     string             `json:"task_action,omitempty"`
	TaskStatus string             `json:"task_status,omitempty"`
	Calls      []observe.Call     `json:"model_calls,omitempty"`
	Owner      int64              `json:"owner,omitempty"`
	ID         string             `json:"trace_id"`
	Start      time.Time          `json:"start"`
	Status     int                `json:"status"` // 0 is a durable admission record without a result yet.
	Duration   int64              `json:"duration_us"`
	Spans      []span             `json:"spans"`
}

func (t *trace) step(stage string, run func() error) (err error) {
	start := time.Now()
	ok := false
	defer func() {
		t.Spans = append(t.Spans, span{stage, start.Sub(t.Start).Microseconds(), time.Since(start).Microseconds(), ok})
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

// Read newest days first, keeping only a bounded recent window per file.
func recent(dir, id string) ([]trace, error) {
	var result []trace
	now := time.Now().UTC()
	for day := 0; day < retentionDays; day++ {
		name := filepath.Join(dir, now.AddDate(0, 0, -day).Format(traceFile))
		f, err := os.Open(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		rows := make(map[string]trace)
		var order []string
		scan := bufio.NewScanner(f)
		for scan.Scan() {
			var t trace
			if json.Unmarshal(scan.Bytes(), &t) != nil || !validID.MatchString(t.ID) || (id != "" && id != t.ID) {
				continue
			}
			if _, exists := rows[t.ID]; !exists {
				order = append(order, t.ID)
				if len(order) > 100 {
					delete(rows, order[0])
					order = order[1:]
				}
			}
			rows[t.ID] = t
		}
		f.Close()
		if err := scan.Err(); err != nil {
			return nil, err
		}
		for _, t := range rows {
			result = append(result, t)
		}
		if len(result) >= 100 || id != "" && len(result) > 0 {
			break
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Start.After(result[j].Start) })
	return result[:min(100, len(result))], nil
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
