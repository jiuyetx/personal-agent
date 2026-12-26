package webchat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"personal-agent/internal/budget"
)

type Config struct {
	OperatorID                     int64
	Origin, ClientID, ClientSecret string
	DatabaseURL                    string
	Key                            []byte
	Model, OllamaURL, TraceDir     string
}

type server struct {
	operatorID int64
	auth       *auth
	store      storage
	model      ollama
	limiter    *budget.Limiter
	journal    *journal
	mu         sync.Mutex
	active     map[int64]bool
}

// No environment proxy, cookie jar or cross-origin redirect for either client.
func client(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &http.Transport{MaxIdleConnsPerHost: 4, IdleConnTimeout: time.Minute},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func Open(ctx context.Context, c Config) (http.Handler, func(), error) {
	origin, err := url.Parse(c.Origin)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || c.Origin != "https://"+origin.Host || c.ClientID == "" || c.ClientSecret == "" {
		return nil, nil, errors.New("invalid origin or GitHub credentials")
	}
	u, err := url.Parse(c.OllamaURL)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || c.OllamaURL != "http://"+u.Host || strings.TrimSpace(c.Model) == "" {
		return nil, nil, errors.New("expected loopback Ollama origin and model")
	}
	j, err := openJournal(c.TraceDir)
	if err != nil {
		return nil, nil, err
	}
	db, err := openStore(ctx, c.DatabaseURL, c.Key)
	if err != nil {
		return nil, nil, err
	}
	s := &server{
		operatorID: c.OperatorID,
		auth:       &auth{origin: c.Origin, clientID: c.ClientID, secret: c.ClientSecret, client: client(10 * time.Second), sessions: make(map[[32]byte]session)},
		store:      db, model: ollama{client(90 * time.Second), c.Model, c.OllamaURL}, limiter: budget.FromEnv(),
		journal: j, active: make(map[int64]bool),
	}
	return s.routes(), db.db.Close, nil
}

func privateHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/session", s.sessionInfo)
	mux.HandleFunc("GET /v1/traces", s.traces)
	mux.HandleFunc("GET /auth/github", s.auth.login)
	mux.HandleFunc("GET "+callback, s.auth.finish)
	mux.HandleFunc("POST /v1/chat", s.chat)
	mux.HandleFunc("POST /auth/logout", s.manage)
	mux.HandleFunc("GET /v1/conversations", s.manage)
	mux.HandleFunc("GET /v1/conversations/{id}", s.manage)
	mux.HandleFunc("DELETE /v1/conversations/{id}", s.manage)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		privateHeaders(w)
		mux.ServeHTTP(w, r)
	})
}

var (
	errUnauthenticated = errors.New("unauthenticated")
	errOrigin          = errors.New("invalid origin")
	errInvalid         = errors.New("invalid input")
	errBusy            = errors.New("busy")
)

func (s *server) authorize(r *http.Request) (int64, error) {
	if r.Method != "GET" && r.Method != "HEAD" && r.Header.Get("Origin") != s.auth.origin {
		return 0, errOrigin
	}
	owner := s.auth.owner(r)
	if bound := r.Header.Get("X-Webchat-Session"); owner == 0 || (bound != "" && bound != sessionTag(r)) {
		return 0, errUnauthenticated
	}
	return owner, nil
}

func status(err error) int {
	switch {
	case err == nil:
		return 200
	case errors.Is(err, errInvalid):
		return 400
	case errors.Is(err, errUnauthenticated):
		return 401
	case errors.Is(err, errOrigin):
		return 403
	case errors.Is(err, errMissing):
		return 404
	case errors.Is(err, errConflict):
		return 409
	case errors.Is(err, errBusy), errors.Is(err, budget.ErrBudget):
		return 429
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return 504
	case errors.Is(err, errModel):
		return 502
	default:
		return 503
	}
}

func reply(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	if code >= 400 {
		data = map[string]string{"error": http.StatusText(code)}
	}
	_ = json.NewEncoder(w).Encode(data)
}

func (s *server) manage(w http.ResponseWriter, r *http.Request) {
	owner, err := s.authorize(r)
	if err != nil {
		reply(w, status(err), nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	id := r.PathValue("id")
	var data any
	switch {
	case r.Method == "POST":
		s.auth.revoke(r)
		cookie(w, sessionCookie, "", -time.Second)
		w.WriteHeader(204)
		return
	case id == "":
		data, err = s.store.list(ctx, owner)
	case !validID.MatchString(id):
		err = errMissing
	case r.Method == "DELETE":
		err = s.store.remove(ctx, owner, id)
		if err == nil {
			w.WriteHeader(204)
			return
		}
	default:
		var before int64
		if val := r.URL.Query().Get("before"); val != "" {
			before, err = strconv.ParseInt(val, 10, 64)
			if err != nil || before <= 0 {
				reply(w, 400, nil)
				return
			}
		}
		data, err = s.store.history(ctx, owner, id, before)
	}
	reply(w, status(err), data)
}

type question struct {
	ID      string `json:"conversation_id"`
	Message string `json:"message"`
}

func (s *server) admit(owner int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active[owner] || len(s.active) >= 4 {
		return errBusy
	}
	s.active[owner] = true
	return nil
}

func (s *server) chat(w http.ResponseWriter, r *http.Request) {
	t := &trace{ID: randomID(), Start: time.Now()}
	w.Header().Set("X-Trace-Id", t.ID)
	var result *chatResult
	stream := &eventStream{w: w}
	defer func() {
		if recover() != nil {
			t.Status = 500
		}
		t.Duration = time.Since(t.Start).Microseconds()
		if err := s.journal.record(t); err != nil {
			// Preserve the same allow-listed terminal record on disk failure.
			_ = json.NewEncoder(os.Stderr).Encode(t)
		}
		if stream.started {
			stream.finish(t, result)
		} else {
			reply(w, t.Status, result)
		}
	}()
	if err := s.journal.record(t); err != nil {
		t.Status = 503
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	var err error
	result, err = s.run(ctx, t, w, r, stream)
	t.Status = status(err)
}

func readQuestion(w http.ResponseWriter, r *http.Request, q *question) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return errInvalid
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(q) != nil || dec.Decode(new(any)) != io.EOF {
		return errInvalid
	}
	if strings.TrimSpace(q.Message) == "" || len(q.Message) > 8192 || q.ID != "" && !validID.MatchString(q.ID) {
		return errInvalid
	}
	return nil
}

type chatResult struct {
	ID       string `json:"conversation_id"`
	Revision int64  `json:"revision"`
	Answer   string `json:"answer,omitempty"`
	TraceID  string `json:"trace_id"`
}

func (s *server) run(ctx context.Context, t *trace, w http.ResponseWriter, r *http.Request, stream *eventStream) (*chatResult, error) {
	var owner int64
	if err := t.step("session", func() error {
		var err error
		owner, err = s.authorize(r)
		return err
	}); err != nil {
		return nil, err
	}
	var q question
	if err := t.step("validate", func() error { return readQuestion(w, r, &q) }); err != nil {
		return nil, err
	}
	if err := t.step("admission", func() error { return s.admit(owner) }); err != nil {
		return nil, err
	}
	defer func() {
		s.mu.Lock()
		delete(s.active, owner)
		s.mu.Unlock()
	}()

	var history []turn
	revision := int64(1)
	if err := t.step("history", func() error {
		if q.ID == "" {
			q.ID = randomID()
			return nil
		}
		var err error
		history, err = s.store.history(ctx, owner, q.ID, 0)
		if err == nil {
			revision = history[len(history)-1].Revision + 1
		}
		return err
	}); err != nil {
		return nil, err
	}

	var emit func(string) error
	streamed := 0
	if wantsStream(r.Header.Get("Accept")) {
		if err := stream.start(t.ID, q.ID); err != nil {
			return nil, err
		}
		var stop func()
		ctx, stop = stream.heartbeat(ctx, 10*time.Second)
		defer stop()
		emit = stream.delta
	}
	if emit != nil {
		inner := emit
		emit = func(delta string) error {
			streamed += len(delta)
			return inner(delta)
		}
	}
	var answer string
	if err := t.step("ollama.chat", func() error {
		input := budget.Estimate(len(q.Message))
		for _, turn := range history {
			input += budget.Estimate(len(turn.Question) + len(turn.Answer))
		}
		settle, ok := s.limiter.Acquire(ctx, input)
		if !ok {
			return budget.ErrBudget
		}
		var used int
		var err error
		answer, used, err = s.model.complete(ctx, history, q.Message, emit)
		if used <= 0 {
			// Keep the estimate for interrupted streams: emitted tokens were
			// still consumed even though no completion counters arrived.
			used = input + budget.Estimate(max(len(answer), streamed))
		}
		settle(used)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}); err != nil {
		return nil, err
	}
	if err := t.step("commit", func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return s.store.appendTurn(ctx, owner, q.ID, turn{revision, q.Message, answer})
	}); err != nil {
		return nil, err
	}
	return &chatResult{ID: q.ID, Revision: revision, Answer: answer, TraceID: t.ID}, nil
}
