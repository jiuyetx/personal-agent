package webchat

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// The existing export omits Miniflux feed IDs. Use the exact category/feed
// pair as a stable source identity. A rename requires an explicit new grant.
type interestSource struct {
	Category string   `json:"category"`
	Feed     string   `json:"feed"`
	Hosts    []string `json:"hosts"`
}

func interestKey(parts ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}
func (s interestSource) key() string { return interestKey(s.Category, s.Feed) }

type interestGrant struct {
	Owner   int64            `json:"owner"`
	Sources []interestSource `json:"sources"`
	Jobs    bool             `json:"jobs"`
	Model   bool             `json:"model"`
}

type interestReader struct {
	grants map[int64]interestGrant
	read   func(bool, string, int64) ([]byte, error)
	check  func(context.Context, bool) (time.Time, error)
	linkOK func(context.Context, string) bool
}

var (
	interestHost = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*\.[a-z]{2,}$`)
	interestID   = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	errInterest  = errors.New("interest export unavailable")
)

func newInterestReader(raw string) (*interestReader, error) {
	if raw == "" {
		return nil, nil
	}
	var grants []interestGrant
	if decodeOne(strings.NewReader(raw), &grants) != nil {
		return nil, errInterest
	}
	r := &interestReader{grants: map[int64]interestGrant{}, read: readInterestFile, check: interestExportStatus, linkOK: interestPublicLink}
	for _, g := range grants {
		if g.Owner <= 0 || g.Owner >= 1<<53 || r.grants[g.Owner].Owner != 0 || len(g.Sources) > 64 || len(g.Sources) == 0 && !g.Jobs {
			return nil, errInterest
		}
		seen := map[string]bool{}
		for _, src := range g.Sources {
			if src.Category == "" || src.Feed == "" || strings.ContainsRune(src.Category+src.Feed, 0) || len(src.Hosts) == 0 || seen[src.key()] {
				return nil, errInterest
			}
			seen[src.key()] = true
			for _, h := range src.Hosts {
				if !interestHost.MatchString(h) {
					return nil, errInterest
				}
			}
		}
		r.grants[g.Owner] = g
	}
	return r, nil
}

// There is no path argument on the HTTP or model surface. ID is a positive
// decimal string, never a relative path. Reject symlinks, devices and growth.
func readInterestFile(jobs bool, id string, limit int64) ([]byte, error) {
	dir, name := "/var/lib/rss-reader", "list.json"
	if jobs {
		if id != "" {
			return nil, errInterest
		}
		dir, name = "/var/lib/rss-jobs", "jobs.json"
	} else if id != "" {
		if !interestID.MatchString(id) {
			return nil, errInterest
		}
		name = id + ".json"
	}
	return boundedInterestFile(dir, name, limit)
}

func boundedInterestFile(dir, name string, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errInterest
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errInterest
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, errInterest
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errInterest
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errInterest
	}
	return data, nil
}

// list.json intentionally retains its old mtime when the contents do not
// change. Ask systemd about the last completed export, without invoking a
// shell, running the exporter or granting access to its database.
func interestExportStatus(ctx context.Context, jobs bool) (time.Time, error) {
	unit := "rss-reader.service"
	if jobs {
		unit = "rss-jobs.service"
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/systemctl", "show", "--no-pager", "-p", "Result", "-p", "ExecMainStatus", "-p", "ExecMainExitTimestamp", unit)
	cmd.Env = []string{"LC_ALL=C", "TZ=UTC"}
	data, err := cmd.Output()
	if err != nil {
		return time.Time{}, errInterest
	}
	return parseInterestStatus(string(data))
}

func parseInterestStatus(data string) (time.Time, error) {
	fields := map[string]string{}
	for line := range strings.SplitSeq(data, "\n") {
		k, v, _ := strings.Cut(line, "=")
		fields[k] = v
	}
	if fields["Result"] != "success" || fields["ExecMainStatus"] != "0" {
		return time.Time{}, errInterest
	}
	at, err := time.Parse("Mon 2006-01-02 15:04:05 MST", fields["ExecMainExitTimestamp"])
	if err != nil || at.Location().String() != "UTC" {
		return time.Time{}, errInterest
	}
	return at, nil
}

const jobsSource = "jobs"

type interestRecord struct {
	source, id, title, body, link string
	at                            time.Time
}

type interestSnapshot struct {
	records []interestRecord
	checked map[string]time.Time
	failed  int
	reasons map[string]int
}

func (r *interestReader) snapshot(ctx context.Context, g interestGrant, now, from time.Time) interestSnapshot {
	out := interestSnapshot{checked: map[string]time.Time{}, reasons: map[string]int{}}
	if len(g.Sources) > 0 {
		at, err := r.check(ctx, false)
		if err == nil && !at.After(now.Add(time.Minute)) && now.Sub(at) < 15*time.Minute {
			r.articles(ctx, &out, g.Sources, at, from)
		}
		out.failed = len(g.Sources) - len(out.checked)
	}
	if g.Jobs {
		at, err := r.check(ctx, true)
		if err != nil || at.After(now.Add(time.Minute)) || now.Sub(at) >= 8*time.Hour || !r.jobs(&out, at) {
			out.failed++
		}
	}
	return out
}

func (r *interestReader) articles(ctx context.Context, out *interestSnapshot, sources []interestSource, at, from time.Time) {
	data, err := r.read(false, "", 8<<20)
	var rows [][]json.RawMessage
	if err != nil || json.Unmarshal(data, &rows) != nil || rows == nil || len(rows) > 50000 {
		return
	}
	allowed := map[string]interestSource{}
	for _, s := range sources {
		allowed[s.key()] = s
	}
	bad := map[string]bool{}
	present := map[string]bool{}
	var total int
	for _, row := range rows {
		if len(row) != 5 || ctx.Err() != nil {
			for key := range allowed {
				delete(out.checked, key)
			}
			return
		}
		var c, f, d, t string
		if json.Unmarshal(row[1], &c) != nil || json.Unmarshal(row[2], &f) != nil || strings.ContainsRune(c+f, 0) {
			for key := range allowed {
				delete(out.checked, key)
			}
			return
		}
		k := interestKey(c, f)
		src, ok := allowed[k]
		if !ok || bad[k] {
			continue
		}
		present[k] = true
		id := string(row[0])
		if !interestID.MatchString(id) || json.Unmarshal(row[3], &d) != nil || json.Unmarshal(row[4], &t) != nil {
			bad[k] = true
			continue
		}
		pub, err := time.ParseInLocation("2006-01-02 15:04", d, beijing)
		if err != nil {
			bad[k] = true
			continue
		}
		if pub.Before(from) || pub.After(at) {
			continue
		}
		if unsafeInterest(t) {
			out.reasons["标题过滤"]++
			continue
		}
		body, err := r.read(false, id, 512<<10)
		total += len(body)
		var pair []string
		if err != nil || json.Unmarshal(body, &pair) != nil || len(pair) != 2 || total > 32<<20 {
			bad[k] = true
			continue
		}
		link := interestLink(pair[0], src.Hosts)
		if link == "" || strings.TrimSpace(pair[1]) == "" || strings.TrimSpace(t) == "" {
			out.reasons["缺少正文或有效链接"]++
			continue
		}
		out.records = append(out.records, interestRecord{k, id, t, pair[1], link, pub})
	}
	for key := range allowed {
		if !bad[key] && present[key] {
			out.checked[key] = at
		}
	}
	for k := range bad {
		delete(out.checked, k)
	}
}

// The exporter already checks IsValid. A job must still be present in the
// latest successful snapshot with the same official post ID and detail URL.
func (r *interestReader) jobs(out *interestSnapshot, at time.Time) bool {
	data, err := r.read(true, "", 1<<20)
	var rows [][]string
	if err != nil || json.Unmarshal(data, &rows) != nil || rows == nil || len(rows) > 2000 {
		return false
	}
	var jobs []interestRecord
	for _, row := range rows {
		if len(row) != 6 || !interestID.MatchString(row[0]) {
			return false
		}
		switch row[2] {
		case "腾讯 · 深圳 · AI 应用", "腾讯 · 深圳 · 后端开发", "腾讯 · 深圳 · 技术管理与架构":
		default:
			continue
		}
		date, e := time.ParseInLocation(time.DateOnly, row[3], beijing)
		if e != nil {
			return false
		}
		if row[1] != "热招岗位" || row[4] == "" || row[5] != "https://careers.tencent.com/jobdesc.html?postId="+row[0] || at.Before(date) || at.Sub(date) >= 30*24*time.Hour || unsafeInterest(row[4]) {
			out.reasons["岗位无效或过期"]++
			continue
		}
		jobs = append(jobs, interestRecord{jobsSource, row[0], row[4], row[2], row[5], date})
	}
	out.records = append(out.records, jobs...)
	out.checked[jobsSource] = at
	return true
}

func (s *server) interestAccess(owner int64) (interestGrant, error) {
	if s.interest != nil {
		if g, ok := s.interest.grants[owner]; ok && owner > 0 {
			return g, nil
		}
	}
	return interestGrant{}, errDenied
}
