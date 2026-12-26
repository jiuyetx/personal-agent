package cli

import (
	"context"
	"errors"

	"personal-agent/internal/policy"
)

// Local temporary mode has no persistent session ID. This principal is only
// used by the personal command host. Web Chat has its own separate host.
func (a *App) personalOwner() string {
	if a.Session.ID == "" && a.Session.Store == nil {
		return "personal-cli"
	}
	return a.Session.ID
}

func (a *App) authorize(ctx context.Context, name string, risk policy.Risk) error {
	owner := a.personalOwner()
	d := policy.Evaluate(ctx, policy.Request{
		Channel: policy.Personal, Subject: owner, Owner: owner, Tool: name,
		Risk: risk, Mode: policy.On, Explicit: true,
	})
	if d.Effect != policy.Allow {
		return errors.New("当前会话无权执行该工具")
	}
	return nil
}
