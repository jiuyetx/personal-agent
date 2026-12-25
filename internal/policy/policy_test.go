package policy

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPolicyChannelIsolationAndGrants(t *testing.T) {
	for _, tc := range []struct {
		tool               string
		channel            Channel
		risk               Risk
		mode               Mode
		explicit, approved bool
		want               Effect
		why                string
	}{
		{"chat.reply", Web, Read, On, true, false, Allow, "read"},
		{"conversation.export", Web, Read, Off, true, true, Deny, "disabled"},
		{"conversation.export", Web, Read, "", true, false, Deny, "disabled"},
		{"conversation.export", Web, Read, On, true, true, Deny, "access"},
		{"conversation.export", Web, Read, Ask, false, true, Deny, "access"},
		{"conversation.checklist", Web, Read, Ask, true, false, RequireApproval, "approval_required"},
		{"conversation.checklist", Web, Read, Ask, true, true, Allow, "approved"},
		{"conversation.checklist", Personal, Read, Ask, true, true, Deny, "unknown_tool"},
		{"google.gmail.send", Web, Confirm, Ask, true, true, Deny, "unknown_tool"},
		{"search_notes", Web, Read, On, true, false, Deny, "unknown_tool"},
		{"search_notes", "", Read, On, true, false, Deny, "unknown_tool"},
		{"search_notes", Personal, Read, On, false, false, Allow, "read"},
		{"google.gmail.send", Personal, Read, On, true, true, Deny, "access"},
		{"google.gmail.send", Personal, Confirm, On, true, false, RequireApproval, "approval_required"},
		{"google.gmail.send", Personal, Confirm, On, true, true, Allow, "approved"},
		{"reminder.create", Personal, Write, On, true, false, Allow, "explicit"},
		{"reminder.create", Personal, Write, On, false, false, RequireApproval, "approval_required"},
		{"reminder.create", Personal, Write, Ask, true, false, RequireApproval, "approval_required"},
		{"reminder.create", Personal, Write, Off, true, true, Deny, "disabled"},
		{"private.label", Personal, Read, On, true, true, Deny, "unknown_tool"},
	} {
		var records []Decision
		ctx := WithRecorder(t.Context(), func(d Decision) { records = append(records, d) })
		r := Request{Subject: "private-user", Owner: "private-user", Tool: tc.tool, Channel: tc.channel, Risk: tc.risk, Mode: tc.mode, Explicit: tc.explicit, Approved: tc.approved}
		d := Evaluate(ctx, r)
		if d.Effect != tc.want || d.Reason != tc.why || !ValidRecord(d) || len(records) != 1 || records[0] != d {
			t.Fatalf("request %+v decision %+v", tc, d)
		}
		out, _ := json.Marshal(records)
		if strings.Contains(string(out), "private") {
			t.Fatal("untrusted label recorded")
		}
		r.Owner = "other"
		if d := Evaluate(ctx, r); d.Effect != Deny || d.Reason != "identity" {
			t.Fatal("owner mismatch allowed", d)
		}
	}
	if d := Evaluate(t.Context(), Request{Channel: Personal, Tool: "search_notes", Risk: Read, Mode: On}); d.Effect != Deny {
		t.Fatal("missing host binding")
	}
}

func TestCatalogCannotWeakenBuiltinsOrExpandWeb(t *testing.T) {
	tools := map[string]Risk{"test.update": Confirm, "google.gmail.send": Read, "conversation.export": Read}
	engine := NewPersonalCatalog(tools)
	tools["test.update"] = Read
	r := Request{Channel: Personal, Subject: "owner", Owner: "owner", Tool: "test.update", Risk: Read, Mode: On, Explicit: true}
	for _, tool := range []string{"test.update", "google.gmail.send", "conversation.export"} {
		r.Tool = tool
		if d := engine.Evaluate(t.Context(), r); d.Effect != Deny {
			t.Fatal(d)
		}
	}
	r.Tool, r.Channel, r.Risk, r.Approved = "test.update", Web, Confirm, true
	if d := engine.Evaluate(t.Context(), r); d.Effect != Deny {
		t.Fatal(d)
	}
	r.Channel = Personal
	if d := engine.Evaluate(t.Context(), r); d.Effect != Allow || ValidRecord(d) {
		t.Fatal(d)
	}
	if d := Evaluate(t.Context(), r); d.Effect != Deny {
		t.Fatal("leaked local registration", d)
	}
}
