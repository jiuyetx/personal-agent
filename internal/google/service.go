// Package google is a personal-only connector. Webchat does not import it.
package google

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/endpoints"
	cal "google.golang.org/api/calendar/v3"
	mail "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"
	"personal-agent/internal/chat"
	"personal-agent/internal/observe"
	"personal-agent/internal/policy"
)

type Store interface {
	GoogleLoad(context.Context, string) ([]byte, int64, error)
	GoogleSave(context.Context, string, int64, []byte) error
	GoogleAudit(context.Context, string, string, string, string, int64) error
	GoogleTransition(context.Context, string, int64, []byte, Event) error
}
type config struct {
	ClientID string `json:"client_id"`
	Secret   string `json:"client_secret"`
	Callback string `json:"redirect_uri"`
	Listen   string `json:"listen"`
	Email    string `json:"email"`
	Key      string `json:"key"`
}
type Service struct {
	nextHealthCheck time.Time
	mu              sync.Mutex
	owner           string
	config          config
	db              Store
	box             cipher.AEAD
	client          *http.Client
	model           chat.Model
	oauth           oauth2.Config
}
type login struct {
	State, Verifier string
	Scopes          []string
	Expires         time.Time
}
type state struct {
	revision        int64
	Grant           *oauth2.Token
	Login           *login
	Scopes          []string
	Epoch, Calendar string
	Pending         map[string]ticket
	Results         map[string]receipt
	Drafts          map[string]draftRun `json:",omitempty"`
	Sync            checkpoint
}
type receipt struct {
	WorkflowID    string `json:",omitempty"`
	Project, Text string
	At            time.Time
	Phase         phase         `json:",omitempty"`
	Verify        *verification `json:",omitempty"`
	Compensated   bool          `json:",omitempty"` // Legacy receipt flag, normalized on load.
}
type run struct {
	*Service
	*state
	ctx         context.Context
	id, project string
	jobID       string
	retryAt     time.Time
	prep        int
	now         time.Time
	gmail       *mail.Service
	cal         *cal.Service
}

var (
	zone        = time.FixedZone("Asia/Shanghai", 8*3600)
	invalid     = errors.New("参数无效，请发送 /google help 查看用法。")
	unavailable = errors.New("Google 服务暂不可用，请检查授权、网络和数据库。")
	changed     = errors.New("数据已变化或授权已更新，请重新查询。")
	denied      = errors.New("缺少对应的 Google 权限，请查看 /google status。")
)

func Open(dir, owner string, db Store, model chat.Model) (*Service, error) {
	path := filepath.Join(dir, "google.json")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || owner == "" {
		return nil, errors.New("请检查个人 google.json 文件权限和身份")
	}
	raw, err := os.ReadFile(path)
	var c config
	if err != nil || json.Unmarshal(raw, &c) != nil {
		return nil, invalid
	}
	service, err := newService(c, owner, db, model)
	if err == nil && service.model == nil {
		service.model = localModel(dir)
	}
	return service, err
}
func newService(c config, owner string, db Store, model chat.Model) (*Service, error) {
	u, err := url.Parse(c.Callback)
	host, port, e := net.SplitHostPort(c.Listen)
	key, kerr := base64.StdEncoding.DecodeString(c.Key)
	if err != nil || e != nil || host != "127.0.0.1" || port == "" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "/integrations/google/callback" || (u.Scheme != "https" && !(u.Scheme == "http" && u.Host == c.Listen)) || c.ClientID == "" || c.Secret == "" || !safeLine(c.Email, 254) || !strings.Contains(c.Email, "@") || strings.ContainsAny(c.Email, " ,;<>") || kerr != nil || len(key) != 32 || owner == "" {
		return nil, errors.New("google.json 配置无效，请核对回调、绑定邮箱、客户端及密钥")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, invalid
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, invalid
	}
	s := &Service{owner: owner, config: c, db: db, box: box, client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, oauth: oauth2.Config{ClientID: c.ClientID, ClientSecret: c.Secret, Endpoint: endpoints.Google, RedirectURL: c.Callback}}
	// Never send email to the generic CLI model.
	if bridge, ok := model.(chat.Bridge); ok {
		s.model = bridge
	}
	return s, nil
}
func (s *Service) Seal(kind string, raw []byte) []byte {
	return s.box.Seal(nil, nil, raw, []byte("google/v1/"+s.owner+"/"+strings.ToLower(s.config.Email)+"/"+s.config.ClientID+"/"+kind))
}
func (s *Service) Unseal(kind string, data []byte) ([]byte, error) {
	return s.box.Open(nil, nil, data, []byte("google/v1/"+s.owner+"/"+strings.ToLower(s.config.Email)+"/"+s.config.ClientID+"/"+kind))
}
func (s *Service) load(ctx context.Context, project string) (*run, error) {
	raw, rev, err := s.db.GoogleLoad(ctx, s.owner)
	if err != nil {
		return nil, unavailable
	}
	st := &state{revision: rev, Pending: map[string]ticket{}, Results: map[string]receipt{}}
	if rev > 0 {
		plain, err := s.Unseal("state", raw)
		if err != nil || json.Unmarshal(plain, st) != nil {
			return nil, unavailable
		}
	}
	r := &run{Service: s, state: st, ctx: ctx, id: rand.Text(), project: project, now: time.Now().In(zone)}
	for id, t := range st.Pending {
		if !r.now.Before(t.Expires) {
			delete(st.Pending, id)
		}
	}
	if st.Drafts == nil {
		st.Drafts = map[string]draftRun{}
	}
	for id, d := range st.Drafts {
		if r.now.Sub(d.Created) > 24*time.Hour {
			delete(st.Drafts, id)
		}
	}
	for id, v := range st.Results {
		if v.Phase == "" {
			switch {
			case v.Verify != nil:
				v.Phase = callingAPI
				v.Verify.RecoverAfter = v.At.Add(commandTimeout)
			case v.Compensated:
				v.Phase = compensated
				v.Compensated = false
			default:
				v.Phase = completed
			}
			st.Results[id] = v
		}
		if r.now.Sub(v.At) > 24*time.Hour && (v.Phase == completed || v.Phase == compensated || v.Phase == closed) {
			delete(st.Results, id)
		}
	}
	return r, nil
}
func (r *run) save() error {
	b, e := json.Marshal(r.state)
	if e != nil || r.db.GoogleSave(r.ctx, r.owner, r.revision, r.Seal("state", b)) != nil {
		return changed
	}
	r.revision++
	return nil
}
func (r *run) audit(stage, result string, start time.Time) error {
	if r.db.GoogleAudit(r.ctx, r.owner, r.id, stage, result, time.Since(start).Milliseconds()) != nil {
		return unavailable
	}
	return nil
}
func (r *run) trace(stage string, fn func() error) error {
	start := time.Now()
	if e := r.audit(stage, "started", start); e != nil {
		return e
	}
	err := fn()
	name := "google.api"
	prefix, _, _ := strings.Cut(stage, ".")
	switch prefix {
	case "execute", "verify", "reconcile", "compensate":
		name = "google." + prefix
	}
	switch stage {
	case "oauth.exchange", "google.connect", "google.disconnect":
		name = "google.oauth"
	case "model.private":
		name = "model"
	case "sync":
		name = "google.sync"
	}
	observe.Step(r.ctx, name, start, err, 0)
	status := "ok"
	if err != nil {
		status = "error"
	}
	if e := r.audit(stage, status, start); e != nil {
		return e
	}
	return err
}
func (r *run) clients() error {
	if r.Grant == nil {
		return denied
	}
	ctx := context.WithValue(r.ctx, oauth2.HTTPClient, r.client)
	tok, err := r.oauth.TokenSource(ctx, r.Grant).Token()
	if err != nil {
		return errors.New("Google 凭据刷新失败，请检查网络或重新绑定。")
	}
	if tok != r.Grant {
		r.Grant = tok
		if e := r.save(); e != nil {
			return e
		}
	}
	h := oauth2.NewClient(ctx, oauth2.StaticTokenSource(tok))
	h.CheckRedirect = r.client.CheckRedirect
	r.gmail, err = mail.NewService(ctx, option.WithHTTPClient(h))
	if err == nil {
		r.cal, err = cal.NewService(ctx, option.WithHTTPClient(h))
	}
	if err != nil {
		return unavailable
	}
	return nil
}
func (s *Service) Listen(ctx context.Context) (func(), error) {
	l, err := net.Listen("tcp", s.config.Listen)
	if err != nil {
		return nil, errors.New("无法启动 Google 回调监听")
	}
	server := &http.Server{Handler: http.HandlerFunc(s.callback), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 45 * time.Second, MaxHeaderBytes: 16384}
	go server.Serve(l)
	stop := func() { server.Close() }
	context.AfterFunc(ctx, stop)
	return stop, nil
}
func (s *Service) callback(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if req.Method != "GET" || req.URL.Path != "/integrations/google/callback" {
		http.NotFound(w, req)
		return
	}
	q := req.URL.Query()
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load(req.Context(), "")
	if err != nil || len(q["state"]) != 1 || len(q["code"]) != 1 || q.Get("code") == "" || r.Login == nil || q.Get("state") != r.Login.State || !r.now.Before(r.Login.Expires) {
		http.Error(w, "授权链接无效或已过期。", 400)
		return
	}
	if !r.permitted("google.exchange", policy.Write, false) || r.trace("oauth.exchange", func() error { return r.exchange(q.Get("code")) }) != nil {
		http.Error(w, "绑定失败，请检查授权账号和权限后重新连接。", 403)
		return
	}
	fmt.Fprint(w, "Google 已绑定。请关闭页面并发送 /google status。")
}
