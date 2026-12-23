package planner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"personal-agent/internal/chat"
)

var ErrConflict = errors.New("同名笔记内容已改变，保留原文件")

const Folder = "40-笔记/Personal-Agent/计划"

func (d Document) Filename() string { return d.Date + "-" + d.ID + ".md" }
func plain(text string) string {
	return strings.NewReplacer("\\", "＼", "[", "［", "]", "］", "<", "＜", ">", "＞", "`", "｀", "!", "！", "#", "＃", "*", "＊", "_", "＿").Replace(text)
}
func (d Document) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n%s · %s\n\n", plain(d.Title), d.Date, d.ID)
	for _, s := range d.Steps {
		fmt.Fprintf(&b, "- [ ] %s · %d 分钟\n", plain(s.Task), s.Minutes)
	}
	if len(d.Sources) > 0 {
		fmt.Fprintf(&b, "\n参考笔记编号 %s\n", plain(strings.Join(d.Sources, "、")))
	}
	return b.String()
}

// Publish a fully written file without replacing an existing note. Retrying
// after a lost HTTP acknowledgement only succeeds for identical content.
func Save(vault string, d Document) error {
	if !d.Valid() || vault == "" {
		return errors.New("计划或目录无效")
	}
	root, e := os.OpenRoot(vault)
	if e != nil {
		return e
	}
	defer root.Close()
	if e = root.MkdirAll(Folder, 0700); e != nil {
		return e
	}
	dir, e := root.OpenRoot(Folder)
	if e != nil {
		return e
	}
	defer dir.Close()
	tmp := ".stage-" + rand.Text()
	f, e := dir.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if e != nil {
		return e
	}
	defer dir.Remove(tmp)
	content := d.Markdown()
	_, e = f.WriteString(content)
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	name := d.Filename()
	if e = dir.Link(tmp, name); !errors.Is(e, os.ErrExist) {
		return e
	}
	info, e := dir.Lstat(name)
	if e != nil || !info.Mode().IsRegular() || info.Size() != int64(len(content)) {
		return ErrConflict
	}
	old, e := dir.ReadFile(name)
	if e != nil {
		return e
	}
	if string(old) != content {
		return ErrConflict
	}
	return nil
}

func Deliver(ctx context.Context, b chat.Bridge, d Document) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, _ := json.Marshal(d)
	req, e := http.NewRequestWithContext(ctx, "POST", b.URL+"/archive", bytes.NewReader(raw))
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+b.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, e := chat.PrivateClient().Do(req)
	if e != nil {
		return chat.Offline
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 204:
		return nil
	case 409:
		return ErrConflict
	default:
		return chat.Offline
	}
}
