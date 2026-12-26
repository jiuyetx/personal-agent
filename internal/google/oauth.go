package google

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
	cal "google.golang.org/api/calendar/v3"
	mail "google.golang.org/api/gmail/v1"
)

const emailScope = "https://www.googleapis.com/auth/userinfo.email"

func (r *run) has(scope string) bool { return slices.Contains(r.Scopes, scope) }
func (r *run) connect(mode string) (string, error) {
	scopes := []string{emailScope, cal.CalendarFreebusyScope, cal.CalendarEventsOwnedReadonlyScope}
	switch mode {
	case "calendar":
	case "", "read":
		scopes = append(scopes, mail.GmailReadonlyScope)
	case "write":
		scopes = append(scopes, cal.CalendarAppCreatedScope)
	case "send":
		scopes = append(scopes, mail.GmailReadonlyScope, mail.GmailSendScope)
	default:
		return "", invalid
	}
	for _, scope := range r.Scopes {
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	r.Login = &login{rand.Text(), oauth2.GenerateVerifier(), scopes, r.now.Add(10 * time.Minute)}
	if err := r.save(); err != nil {
		return "", err
	}
	cfg := r.oauth
	cfg.Scopes = scopes
	link := cfg.AuthCodeURL(r.Login.State, oauth2.AccessTypeOffline, oauth2.S256ChallengeOption(r.Login.Verifier), oauth2.SetAuthURLParam("prompt", "consent"))
	return "请在 10 分钟内使用已指定的 Google 账号授权，请勿转发。\n" + link, nil
}

func (r *run) exchange(code string) error {
	pending := r.Login
	r.Login = nil
	if e := r.save(); e != nil {
		return e
	}
	ctx := context.WithValue(r.ctx, oauth2.HTTPClient, r.client)
	tok, e := r.oauth.Exchange(ctx, code, oauth2.VerifierOption(pending.Verifier))
	if e != nil || tok.RefreshToken == "" {
		return denied
	}
	if granted, ok := tok.Extra("scope").(string); ok {
		for _, scope := range pending.Scopes {
			if !slices.Contains(strings.Fields(granted), scope) {
				return denied
			}
		}
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://www.googleapis.com/oauth2/v2/userinfo", nil)
	tok.SetAuthHeader(req)
	resp, e := r.client.Do(req)
	if e != nil {
		return unavailable
	}
	defer resp.Body.Close()
	var identity struct {
		Email    string
		Verified bool `json:"verified_email"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&identity) != nil || !identity.Verified || !strings.EqualFold(identity.Email, r.config.Email) {
		return denied
	}
	r.Grant = tok
	r.Epoch = rand.Text()
	r.Scopes = pending.Scopes
	clear(r.Pending)
	clear(r.Results)
	clear(r.Drafts)
	return r.save()
}
func (r *run) disconnect() (string, error) {
	grant := r.Grant
	*r.state = state{revision: r.revision, Epoch: rand.Text(), Pending: map[string]ticket{}, Results: map[string]receipt{}}
	if e := r.save(); e != nil {
		return "", e
	}
	if grant != nil {
		data := url.Values{"token": {grant.RefreshToken}}
		req, _ := http.NewRequestWithContext(r.ctx, "POST", "https://oauth2.googleapis.com/revoke", strings.NewReader(data.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, e := r.client.Do(req)
		if e == nil {
			resp.Body.Close()
		}
		if e != nil || resp.StatusCode != 200 {
			return "本地已解绑并停止同步。Google 撤权未确认，请到 Google 账号的第三方连接页撤销。", nil
		}
	}
	return "Google 已解绑，已停止同步并清除本地授权与待办。", nil
}
func (r *run) status() string {
	if r.Grant == nil {
		return "尚未绑定。发送 /google connect calendar 或 /google connect read。"
	}
	return fmt.Sprintf("Google 已连接 · 日历只读\n专属日历写入 %t · Gmail 读取 %t · 发信 %t · 同步 %t\n待审批 %d 项", r.has(cal.CalendarAppCreatedScope), r.has(mail.GmailReadonlyScope), r.has(mail.GmailSendScope), r.Sync.Enabled, len(r.Pending))
}
