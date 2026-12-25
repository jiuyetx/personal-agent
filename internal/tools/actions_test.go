package tools

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestCatalogRegistrationAndSchema(t *testing.T) {
	read := Definition{Name: "test.read", Risk: Query, Version: 1, Hint: "read", Read: func(Arguments) string { return "ok" }}
	if _, err := NewCatalog(read, read); err == nil {
		t.Fatal("duplicate definition")
	}
	for _, change := range []func(*Definition){
		func(d *Definition) { d.Name = "approve" },
		func(d *Definition) { d.Risk = Personal },
		func(d *Definition) { d.Risk = "unknown" },
		func(d *Definition) { d.Fields = map[string]Field{"id": {}} },
		func(d *Definition) { d.Version = 0 },
		func(d *Definition) { d.Read = nil },
	} {
		d := read
		change(&d)
		if _, err := NewCatalog(d); err == nil {
			t.Fatal("accepted invalid definition")
		}
	}
	read.Fields = map[string]Field{"id": {MaxRunes: 4}}
	c, err := NewCatalog(read)
	if err != nil {
		t.Fatal(err)
	}
	delete(read.Fields, "id")
	now := time.Now()
	var l Ledger
	if _, err = c.Bind(&l, Scope{}, now); err == nil {
		t.Fatal("empty scope")
	}
	s, err := c.Bind(&l, Scope{Owner: "owner"}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{}`, `[]`, `{"id":"12345"}`, `{"id":null}`, `{"id":1}`, `{"id":{}}`, `{"id":"1","id":"2"}`,
		`{"id":"a","owner":"b"}`, `{"id":"a","approved":"1"}`, `{"id":"a"}{}`, `{"id":"\u202ex"}`, `{"id":"x\n"}`, strings.Repeat(" ", 4097)} {
		if r := s.Propose(read.Name, []byte(raw)); r.Status != "invalid" {
			t.Fatalf("accepted %q", raw)
		}
	}
	if r := s.Propose(read.Name, []byte(`{"id":"1"}`)); r.Text != "ok" || r.Status != "read" {
		t.Fatal(r)
	}
	if s.Configure(read.Name, Ask) || s.Configure("unknown", Default) || !s.Configure(read.Name, Off) {
		t.Fatal("policy")
	}
	if r := s.Propose(read.Name, []byte(`{"id":"1"}`)); r.Status != "denied" {
		t.Fatal(r)
	}
	if _, err := c.Bind(&l, Scope{Owner: "someone-else"}, now); err == nil {
		t.Fatal("reused ledger across owners")
	}
}

func TestCatalogApprovalLifecycle(t *testing.T) {
	at := time.Now()
	scope := Scope{Owner: "alice", Project: "one"}
	var writes int
	target := "v1"
	def := Definition{Name: "note.update", Hint: "update", Risk: Confirm, Version: 1, Fields: map[string]Field{"value": {MaxRunes: 50}},
		Prepare: func(a Arguments, _, _ time.Time) (Change, string) {
			return Change{Preview: "update", Revision: target, Apply: func() string { writes++; return a["value"] }}, ""
		}}
	var l Ledger
	bind := func(scope Scope, at time.Time) *Session {
		t.Helper()
		c, err := NewCatalog(def)
		if err != nil {
			t.Fatal(err)
		}
		s, err := c.Bind(&l, scope, at)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	propose := func() string {
		t.Helper()
		r := bind(scope, at).Explicit(def.Name, []byte(`{"value":"private-text"}`))
		if r.Status != "pending" || r.ID == "" {
			t.Fatal(r)
		}
		return r.ID
	}
	id := propose()
	if r := bind(Scope{scope.Owner, "two"}, at).Decide(id, Approve); r.Status != "denied" {
		t.Fatal(r)
	}
	if r := bind(scope, at).Decide(id, Inspect); r.Status != "pending" {
		t.Fatal(r)
	}
	if r := bind(scope, at).Decide(id, Reject); r.Status != "rejected" {
		t.Fatal(r)
	}
	if r := bind(scope, at).Decide(id, Approve); r.Status != "denied" {
		t.Fatal(r)
	}
	id = propose()
	l.Pending[0].Arguments = []byte(`{"value":"modified"}`)
	if r := bind(scope, at).Decide(id, Approve); r.Status != "stale" {
		t.Fatal(r)
	}
	id = propose()
	target = "v2"
	if r := bind(scope, at).Decide(id, Inspect); r.Status != "stale" || len(l.Pending) > 0 {
		t.Fatal(r)
	}
	id = propose()
	def.Version++
	if r := bind(scope, at).Decide(id, Approve); r.Status != "stale" {
		t.Fatal(r)
	}
	id = propose()
	if r := bind(scope, at.Add(approvalTTL)).Decide(id, Approve); r.Status != "denied" {
		t.Fatal(r)
	}
	id = propose()
	s := bind(scope, at)
	s.Configure(def.Name, Off)
	s.Configure(def.Name, Default)
	if r := s.Decide(id, Approve); r.Status != "denied" || writes != 0 {
		t.Fatal(r, writes)
	}
	id = propose()
	if r := bind(scope, at).Decide(id, Approve); r.Text != "private-text" || writes != 1 {
		t.Fatal(r)
	}
	if r := bind(scope, at).Decide(id, Approve); r.Status != "denied" || writes != 1 {
		t.Fatal(r)
	}
	s.Propose("private-unregistered", nil)
	raw, _ := json.Marshal(l)
	if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "modified") {
		t.Fatal("private data in audit")
	}
	for range 20 {
		propose()
	}
	for range 105 {
		if r := s.Propose(def.Name, []byte(`{"value":"test"}`)); r.Status != "limit" {
			t.Fatal(r)
		}
	}
	if len(l.Audit) != 100 || len(l.Pending) != 20 {
		t.Fatal("ledger bounds")
	}
}
