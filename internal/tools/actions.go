package tools

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"time"

	"personal-agent/internal/policy"
)

// A Catalog runs only local transitions on a host-owned, disposable snapshot.
// The host serializes callers and atomically commits the snapshot, ledger,
// receipt and reply. Never do external I/O here: a transaction may be retried.
type Risk = policy.Risk

const (
	Query    = policy.Read
	Personal = policy.Write   // explicit, authenticated user commands may skip preview
	Confirm  = policy.Confirm // every invocation needs an independent approval
)

type Scope struct {
	Owner, Project string
}

type Definition struct {
	Name, Hint string
	Version    int
	Risk       Risk
	Fields     map[string]Field
	// Read and Prepare are mutually exclusive. Prepare must have no effects.
	// The two times are the original request time and current validation time.
	Read    func(Arguments) string
	Prepare func(Arguments, time.Time, time.Time) (Change, string)
}

type Change struct {
	ValidUntil time.Time // optional earlier deadline for time-sensitive changes
	Preview    string
	Revision   string // include target state not visible in the human-readable preview
	Apply      func() string
}

type Catalog struct {
	engine policy.Engine
	defs   map[string]Definition
}

var validName = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)
var validField = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func NewCatalog(defs ...Definition) (*Catalog, error) {
	c := &Catalog{defs: make(map[string]Definition)}
	risks := make(map[string]Risk, len(defs))
	for _, d := range defs {
		_, duplicate := c.defs[d.Name]
		reader := d.Risk == Query && d.Read != nil && d.Prepare == nil
		writer := (d.Risk == Personal || d.Risk == Confirm) && d.Prepare != nil && d.Read == nil
		if !validName.MatchString(d.Name) || duplicate || d.Version < 1 || d.Hint == "" || (!reader && !writer) {
			return nil, errors.New("工具注册信息无效或重复")
		}
		for k, f := range d.Fields {
			if !validField.MatchString(k) || f.MaxRunes < 1 || f.MaxRunes > 1024 {
				return nil, errors.New("工具参数定义无效")
			}
		}
		d.Fields = maps.Clone(d.Fields)
		c.defs[d.Name] = d
		risks[d.Name] = d.Risk
	}
	c.engine = policy.NewPersonalCatalog(risks)
	return c, nil
}

type Mode = policy.Mode

const (
	Default = policy.On
	Ask     = policy.Ask
	Off     = policy.Off
)

const approvalTTL = 15 * time.Minute

type Ticket struct {
	ID, Name string
	Scope    Scope
	Created  time.Time
	Deadline time.Time
	// Bytes preserve the exact encoding across JSONB reserialization.
	Arguments []byte
	Seal      string
}

func (t Ticket) Expires() time.Time {
	limit := t.Created.Add(approvalTTL)
	if !t.Deadline.IsZero() && t.Deadline.Before(limit) {
		return t.Deadline
	}
	return limit
}

// Event deliberately excludes arguments, previews, results and raw error text.
type Event struct {
	At     time.Time
	Tool   string
	Status string
	Ticket string `json:",omitempty"`
}

type Ledger struct {
	Owner   string          `json:",omitempty"`
	Modes   map[string]Mode `json:",omitempty"`
	Pending []Ticket        `json:",omitempty"`
	Audit   []Event         `json:",omitempty"`
}

func (l *Ledger) record(now time.Time, name, status, id string) {
	l.Audit = append(l.Audit, Event{now.UTC(), name, status, id})
	if len(l.Audit) > 100 {
		l.Audit = slices.Delete(l.Audit, 0, len(l.Audit)-100)
	}
}

func (l *Ledger) Expire(now time.Time) bool {
	before := len(l.Pending)
	l.Pending = slices.DeleteFunc(l.Pending, func(t Ticket) bool {
		if now.Before(t.Expires()) {
			return false
		}
		l.record(now, t.Name, "expired", t.ID)
		return true
	})
	return before != len(l.Pending)
}

func (l *Ledger) Mode(name string) Mode {
	mode, ok := l.Modes[name]
	if !ok {
		return Default
	}
	if mode == Ask {
		return Ask
	}
	return Off
}

// A session is bound by the authenticated host, never by the model or arguments.
type Session struct {
	ctx     context.Context
	catalog *Catalog
	ledger  *Ledger
	scope   Scope
	now     time.Time
}

func (c *Catalog) Bind(l *Ledger, scope Scope, now time.Time) (*Session, error) {
	return c.BindContext(context.Background(), l, scope, now)
}

func (c *Catalog) BindContext(ctx context.Context, l *Ledger, scope Scope, now time.Time) (*Session, error) {
	if l == nil || scope.Owner == "" || now.IsZero() || (l.Owner != "" && l.Owner != scope.Owner) {
		return nil, errors.New("缺少已验证的工具会话")
	}
	l.Owner = scope.Owner
	l.Expire(now)
	return &Session{ctx, c, l, scope, now.UTC()}, nil
}

func (s *Session) evaluate(d Definition, explicit, approved bool) policy.Decision {
	return s.catalog.engine.Evaluate(s.ctx, policy.Request{
		Channel: policy.Personal, Subject: s.scope.Owner, Owner: s.ledger.Owner,
		Tool: d.Name, Risk: d.Risk, Mode: s.ledger.Mode(d.Name), Explicit: explicit, Approved: approved,
	})
}

// A queued reply is an independent disclosure. Recheck its owner, grant and
// registration at delivery time, even after a catalog change or restart.
func (s *Session) CanRead(name string) bool {
	d := s.catalog.defs[name]
	return s.evaluate(d, false, false).Effect == policy.Allow && d.Risk == Query
}

type Description struct {
	Name, Hint string
	Risk       Risk
	Mode       Mode
}

func (s *Session) List() []Description {
	var result []Description
	for _, name := range slices.Sorted(maps.Keys(s.catalog.defs)) {
		d := s.catalog.defs[name]
		result = append(result, Description{name, d.Hint, d.Risk, s.ledger.Mode(name)})
	}
	return result
}

// Configure and Decide are control-plane methods. Only a freshly authenticated
// owner message may invoke them. They are never registered as tools.
func (s *Session) Configure(name string, mode Mode) bool {
	d, ok := s.catalog.defs[name]
	if !ok {
		s.ledger.record(s.now, "unknown", "denied", "")
		return false
	}
	if mode != Default && mode != Off && !(mode == Ask && d.Risk == Personal) {
		s.ledger.record(s.now, name, "invalid", "")
		return false
	}
	l := s.ledger
	if mode != l.Mode(name) {
		l.Revoke(name, s.now)
		if l.Modes == nil {
			l.Modes = make(map[string]Mode)
		}
		if mode == Default {
			delete(l.Modes, name)
		} else {
			l.Modes[name] = mode
		}
	}
	l.record(s.now, name, string(mode), "")
	return true
}

// Revoke invalidates outstanding previews even if the owner later re-enables the tool.
func (l *Ledger) Revoke(name string, at time.Time) {
	l.Pending = slices.DeleteFunc(l.Pending, func(t Ticket) bool {
		if t.Name != name {
			return false
		}
		l.record(at, name, "revoked", t.ID)
		return true
	})
}

type Reply struct {
	Tool    string
	Status  string
	Text    string
	ID      string
	Expires time.Time
}

func (s *Session) finish(tool, status, text, id string) Reply {
	s.ledger.record(s.now, tool, status, id)
	return Reply{Tool: tool, Status: status, Text: text, ID: id}
}

// Propose never grants automatic writes. Explicit is for the host's narrow,
// deterministic parser of the owner's original command, never generated text.
func (s *Session) Propose(name string, raw []byte) Reply  { return s.invoke(name, raw, false) }
func (s *Session) Explicit(name string, raw []byte) Reply { return s.invoke(name, raw, true) }

func (s *Session) invoke(name string, raw []byte, explicit bool) Reply {
	d, ok := s.catalog.defs[name]
	verdict := s.evaluate(d, explicit, false)
	if !ok {
		return s.finish("unknown", "denied", "工具未注册，请查看 /tools。", "")
	}
	if verdict.Effect == policy.Deny || (d.Risk == Query && verdict.Effect != policy.Allow) {
		return s.finish(name, "denied", "工具已停用。", "")
	}
	args, ok := parseArguments(raw, d.Fields)
	if !ok {
		return s.finish(name, "invalid", "参数无效。"+d.Hint, "")
	}
	if d.Risk == Query {
		return s.finish(name, "read", d.Read(args), "")
	}
	change, issue := d.Prepare(args, s.now, s.now)
	if change.Apply == nil || change.Preview == "" || issue != "" || (!change.ValidUntil.IsZero() && !s.now.Before(change.ValidUntil)) {
		if issue == "" {
			issue = "无法生成操作预览。"
		}
		return s.finish(name, "invalid", issue, "")
	}
	if verdict.Effect == policy.Allow {
		return s.finish(name, "direct", change.Apply(), "")
	}
	if len(s.ledger.Pending) >= 20 {
		return s.finish(name, "limit", "待审批已满，请先处理 /tools pending。", "")
	}
	var nonce [8]byte
	rand.Read(nonce[:])
	t := Ticket{ID: hex.EncodeToString(nonce[:]), Name: name, Scope: s.scope, Created: s.now, Deadline: change.ValidUntil.UTC(), Arguments: slices.Clone(raw)}
	t.Seal = seal(t, d, change)
	s.ledger.Pending = append(s.ledger.Pending, t)
	r := s.finish(name, "pending", change.Preview, t.ID)
	r.Expires = t.Expires()
	return r
}

// Rebuild the transition on the latest locked snapshot. Reject changed inputs,
// implementations, targets or previews instead of applying a stale decision.
func seal(t Ticket, d Definition, change Change) string {
	t.Seal = ""
	raw, _ := json.Marshal([]any{t, d.Version, d.Risk, change.Preview, change.Revision})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type Decision string

const (
	Inspect Decision = "info"
	Approve Decision = "approve"
	Reject  Decision = "reject"
)

func (s *Session) Decide(id string, decision Decision) Reply {
	l := s.ledger
	index := slices.IndexFunc(l.Pending, func(t Ticket) bool { return t.ID == id && t.Scope == s.scope })
	if index < 0 || (decision != Inspect && decision != Approve && decision != Reject) {
		return s.finish("unknown", "denied", "当前项目没有这项待审批操作，可能已处理或过期。", "")
	}
	t := l.Pending[index]
	if decision != Inspect {
		l.Pending = slices.Delete(l.Pending, index, index+1)
	}
	if decision == Reject {
		return s.finish(t.Name, "rejected", "已拒绝，未执行。", id)
	}
	d, known := s.catalog.defs[t.Name]
	args, valid := parseArguments(t.Arguments, d.Fields)
	if s.evaluate(d, false, false).Effect == policy.RequireApproval &&
		known && valid && d.Prepare != nil && !s.now.Before(t.Created) && s.now.Before(t.Expires()) {
		change, issue := d.Prepare(args, t.Created, s.now)
		if issue == "" && change.Apply != nil && change.Preview != "" && change.ValidUntil.Equal(t.Deadline) && t.Seal == seal(t, d, change) {
			if decision == Inspect {
				return Reply{Tool: t.Name, Status: "pending", Text: change.Preview, ID: id, Expires: t.Expires()}
			}
			if s.evaluate(d, false, true).Effect == policy.Allow {
				return s.finish(t.Name, "approved", change.Apply(), id)
			}
		}
	}
	if decision == Inspect {
		l.Pending = slices.Delete(l.Pending, index, index+1)
	}
	return s.finish(t.Name, "stale", "权限、时间或目标已变化，未执行。请重新发起。", id)
}
