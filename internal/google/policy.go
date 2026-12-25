package google

import "personal-agent/internal/policy"

// Both owner references come from the trusted CLI or bound private chat.
// Neither an email header nor a user-supplied command can set this identity.
func (r *run) permitted(tool string, risk policy.Risk, approved bool) bool {
	d := policy.Evaluate(r.ctx, policy.Request{
		Channel: policy.Personal, Subject: r.owner, Owner: r.owner,
		Tool: tool, Risk: risk, Mode: policy.On, Explicit: true, Approved: approved,
	})
	if risk == policy.Confirm && !approved {
		return d.Effect == policy.RequireApproval
	}
	return d.Effect == policy.Allow
}

func (r *run) writeAllowed(kind string, approved bool) bool {
	switch kind {
	case "send":
		return r.permitted("google.gmail.send", policy.Confirm, approved)
	case "init", "create", "move", "delete":
		return r.permitted("google.calendar."+kind, policy.Confirm, approved)
	}
	return false
}

func (r *run) commandAllowed(f []string) bool {
	op := ""
	if len(f) > 1 {
		op = f[1]
	}
	switch f[0] {
	case "poll":
		return len(f) == 1 && r.permitted("google.poll", policy.Read, false)
	case "/calendar":
		switch op {
		case "", "list":
			return r.permitted("google.calendar.list", policy.Read, false)
		case "free":
			return r.permitted("google.calendar.free", policy.Read, false)
		case "init", "create", "move", "delete":
			return r.writeAllowed(op, false)
		}
	case "/gmail":
		switch op {
		case "", "search":
			return r.permitted("google.gmail.search", policy.Read, false)
		case "get", "summary", "draft", "reply", "interview":
			return r.permitted("google.gmail."+op, policy.Read, false)
		}
	case "/google":
		switch op {
		case "approve", "send":
			// decide() checks the exact bound ticket and tool before I/O.
			return len(f) == 3
		case "", "help":
			return r.permitted("google.help", policy.Read, false)
		case "trace", "health", "status", "info", "brief":
			return r.permitted("google."+op, policy.Read, false)
		case "reject", "resolve", "connect", "disconnect", "sync":
			return r.permitted("google."+op, policy.Write, false)
		}
	}
	return false
}
