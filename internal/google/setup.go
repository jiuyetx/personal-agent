package google

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
)

// Setup imports a downloaded OAuth web client without putting the secret on
// the command line. Refuse to rotate an existing encryption key implicitly.
func Setup(dir, download, email, callback string) error {
	var client struct {
		Web struct {
			ClientID  string   `json:"client_id"`
			Secret    string   `json:"client_secret"`
			Redirects []string `json:"redirect_uris"`
		} `json:"web"`
	}
	data, e := os.ReadFile(download)
	if e != nil || json.Unmarshal(data, &client) != nil || len(client.Web.Redirects) == 0 {
		return errors.New("请选择带回调地址的 Google Web OAuth 客户端 JSON 文件")
	}
	if callback == "" && len(client.Web.Redirects) == 1 {
		callback = client.Web.Redirects[0]
	}
	if !slices.Contains(client.Web.Redirects, callback) {
		return errors.New("请指定已登记的完整 Google 回调地址")
	}
	listen := "127.0.0.1:18763"
	u, e := url.Parse(callback)
	if e != nil {
		return invalid
	}
	if u.Scheme == "http" {
		listen = u.Host
	}
	var key [32]byte
	rand.Read(key[:])
	c := config{ClientID: client.Web.ClientID, Secret: client.Web.Secret, Email: email, Key: base64.StdEncoding.EncodeToString(key[:]), Listen: listen, Callback: callback}
	if _, e = newService(c, "setup", nil, nil); e != nil {
		return e
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return errors.New("无法创建个人配置目录")
	}
	path := filepath.Join(dir, "google.json")
	f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return errors.New("无法创建 google.json，已有文件不会覆盖")
	}
	e = json.NewEncoder(f).Encode(c)
	closeErr := f.Close()
	if e != nil || closeErr != nil {
		os.Remove(path)
		return errors.New("写入个人 Google 配置失败")
	}
	return nil
}
