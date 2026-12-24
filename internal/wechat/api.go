// Package wechat implements the personal, text-only iLink channel.
package wechat

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	qr "github.com/skip2/go-qrcode"
)

const endpoint = "https://ilinkai.weixin.qq.com"

var expired = errors.New("微信登录已过期，请重新执行 wechat login")

type account struct{ Base, Token, Owner, Bot string }
type message struct {
	CreatedMS int64           `json:"create_time_ms"`
	ID        json.RawMessage `json:"message_id"`
	Client    string          `json:"client_id"`
	From      string          `json:"from_user_id"`
	To        string          `json:"to_user_id"`
	Group     string          `json:"group_id"`
	Kind      int             `json:"message_type"`
	State     int             `json:"message_state"`
	Token     string          `json:"context_token"`
	Items     []struct {
		Type int `json:"type"`
		Text struct {
			Text string `json:"text"`
		} `json:"text_item"`
	} `json:"item_list"`
}
type result struct {
	Ret      int
	Err      int    `json:"errcode"`
	QR       string `json:"qrcode"`
	Content  string `json:"qrcode_img_content"`
	Status   string
	Host     string    `json:"redirect_host"`
	Token    string    `json:"bot_token"`
	Owner    string    `json:"ilink_user_id"`
	Bot      string    `json:"ilink_bot_id"`
	Base     string    `json:"baseurl"`
	Cursor   string    `json:"get_updates_buf"`
	Messages []message `json:"msgs"`
}

func trusted(base string) bool {
	u, e := url.Parse(base)
	return e == nil && u.Scheme == "https" && u.User == nil && strings.HasSuffix(u.Host, ".weixin.qq.com") && (u.Path == "" || u.Path == "/") && u.RawQuery == "" && u.Fragment == ""
}

var client = &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type object = map[string]any

func (a account) call(ctx context.Context, path string, body object) (r result, err error) {
	method := "GET"
	var data []byte
	if body != nil {
		method = "POST"
		body["base_info"] = object{"channel_version": "2.4.10", "bot_agent": "personal-agent"}
		data, err = json.Marshal(body)
		if err != nil {
			return
		}
	}
	req, e := http.NewRequestWithContext(ctx, method, strings.TrimRight(a.Base, "/")+"/ilink/bot/"+path, bytes.NewReader(data))
	if e != nil {
		return r, errors.New("微信地址无效")
	}
	req.Header.Set("iLink-App-Id", "bot")
	req.Header.Set("iLink-App-ClientVersion", "132106")
	if body != nil {
		var b [4]byte
		rand.Read(b[:])
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("AuthorizationType", "ilink_bot_token")
		req.Header.Set("Authorization", "Bearer "+a.Token)
		req.Header.Set("X-WECHAT-UIN", base64.StdEncoding.EncodeToString([]byte(fmt.Sprint(binary.BigEndian.Uint32(b[:])))))
	}
	res, e := client.Do(req)
	if e != nil {
		return r, errors.New("微信网络请求失败")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return r, fmt.Errorf("微信 HTTP %d", res.StatusCode)
	}
	if json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&r) != nil {
		return r, errors.New("微信响应格式异常")
	}
	if r.Err == -14 || r.Ret == -14 {
		return r, expired
	}
	if r.Err != 0 || r.Ret != 0 {
		return r, fmt.Errorf("微信返回错误 %d/%d", r.Ret, r.Err)
	}
	return r, nil
}
func login(ctx context.Context, dir string) (account, error) {
	a := account{Base: endpoint}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	q, e := a.call(ctx, "get_bot_qrcode?bot_type=3", nil)
	if e != nil {
		return a, e
	}
	if q.QR == "" || q.Content == "" {
		return a, errors.New("微信未返回登录码")
	}
	png, e := qr.Encode(q.Content, qr.Medium, 480)
	if e != nil {
		return a, e
	}
	f, e := os.CreateTemp(dir, "login-*.png")
	if e != nil {
		return a, e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(png)
	f.Close()
	if e != nil {
		return a, e
	}
	fmt.Println("请用本人微信扫描本机登录码，勿转发。登录结束后自动删除", f.Name())
	displayQR(f.Name())
	code := ""
	for {
		select {
		case <-ctx.Done():
			return a, ctx.Err()
		case <-time.After(time.Second):
		}
		path := "get_qrcode_status?qrcode=" + url.QueryEscape(q.QR)
		if code != "" {
			path += "&verify_code=" + url.QueryEscape(code)
		}
		r, e := a.call(ctx, path, nil)
		if e != nil {
			return a, e
		}
		switch r.Status {
		case "wait":
		case "scaned":
			code = ""
		case "need_verifycode":
			fmt.Print("请在本机终端输入微信显示的配对数字：")
			if _, e = fmt.Scanln(&code); e != nil {
				return a, e
			}
		case "scaned_but_redirect":
			if !trusted("https://" + r.Host) {
				return a, errors.New("微信重定向地址异常")
			}
			a.Base = "https://" + r.Host
		case "confirmed":
			if r.Base != "" {
				a.Base = r.Base
			}
			if !trusted(a.Base) || r.Owner == "" || r.Bot == "" || r.Token == "" {
				return a, errors.New("微信未返回可信的绑定身份")
			}
			a.Owner, a.Bot, a.Token = r.Owner, r.Bot, r.Token
			return a, nil
		case "binded_redirect":
			return a, errors.New("微信已绑定其他实例，请先在手机确认绑定状态")
		default:
			return a, errors.New("登录码失效或状态异常，请重新登录")
		}
	}
}
