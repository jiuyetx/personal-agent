// Package knowledge reads the curated Obsidian export, never arbitrary vault paths.
package knowledge

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

type Note struct {
	ID         string `json:"id"`
	Project    string `json:"project"`
	Title      string `json:"title"`
	Summary    string `json:"summary"`
	Date       string `json:"date"`
	Path       string `json:"path"`
	Kind       string `json:"kind"`
	Text       string `json:"text"`
	Version    string `json:"version,omitempty"`
	Revoked    bool   `json:"revoked,omitempty"`
	ValidFrom  string `json:"valid_from,omitempty"`
	ValidUntil string `json:"valid_until,omitempty"`
}

type Index struct{ File string }

// Load rereads one snapshot per operation. The exporter replaces it atomically.
func (i Index) Load() ([]Note, error) {
	all, err := i.loadRows()
	if err != nil {
		return nil, err
	}
	at := time.Now()
	var notes []Note
	for _, n := range all {
		if active(n, at) {
			notes = append(notes, n)
		}
	}
	return notes, nil
}

func (i Index) loadRows() ([]Note, error) {
	path, err := filepath.Abs(i.File)
	if err != nil {
		path = i.File
	}
	if st, err := os.Stat(path); err == nil {
		if rows, ok := indexRows.get(path, st); ok {
			return rows, nil
		}
		rows, err := i.readRows()
		if err != nil {
			return nil, err
		}
		indexRows.put(path, st, rows)
		return rows, nil
	}
	return i.readRows()
}

// indexReads counts file scans; tests use it to prove cache hits.
var indexReads atomic.Int64

type rowsEntry struct {
	modTime time.Time
	size    int64
	rows    []Note
	at      time.Time
}

// indexRows caches parsed rows by absolute path, keyed on file stat so an
// atomically replaced index is re-read. Index is a value type, so the cache
// lives at package level.
var indexRows = &rowsCache{entries: make(map[string]rowsEntry)}

type rowsCache struct {
	sync.Mutex
	entries map[string]rowsEntry
}

const indexRowsMax = 8

func (c *rowsCache) get(path string, st os.FileInfo) ([]Note, bool) {
	c.Lock()
	defer c.Unlock()
	e, ok := c.entries[path]
	if !ok || !e.modTime.Equal(st.ModTime()) || e.size != st.Size() {
		return nil, false
	}
	e.at = time.Now()
	c.entries[path] = e
	return e.rows, true
}

func (c *rowsCache) put(path string, st os.FileInfo, rows []Note) {
	c.Lock()
	defer c.Unlock()
	if _, ok := c.entries[path]; !ok && len(c.entries) >= indexRowsMax {
		var oldest string
		var oldestAt time.Time
		for p, e := range c.entries {
			if oldest == "" || e.at.Before(oldestAt) {
				oldest, oldestAt = p, e.at
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[path] = rowsEntry{modTime: st.ModTime(), size: st.Size(), rows: rows, at: time.Now()}
}

func (i Index) readRows() ([]Note, error) {
	f, err := os.Open(i.File)
	if err != nil {
		return nil, fmt.Errorf("打开 Obsidian 索引失败，请检查 -index 或刷新知识库：%w", err)
	}
	defer f.Close()
	indexReads.Add(1)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4<<20)
	seen := make(map[string]bool)
	var notes []Note
	for line := 1; scanner.Scan(); line++ {
		if strings.TrimSpace(scanner.Text()) == "" {
			continue
		}
		var n Note
		if err := json.Unmarshal(scanner.Bytes(), &n); err != nil {
			return nil, fmt.Errorf("索引第 %d 行解析失败：%w", line, err)
		}
		if n.ID == "" || n.Title == "" || n.Text == "" || n.Path == "" || seen[n.ID] {
			return nil, fmt.Errorf("索引第 %d 行缺少字段或 ID 重复", line)
		}
		seen[n.ID] = true
		notes = append(notes, n)
	}
	return notes, scanner.Err()
}

func (i Index) Read(id string) (Note, error) {
	notes, err := i.Load()
	if err != nil {
		return Note{}, err
	}
	for _, n := range notes {
		if n.ID == id {
			return n, nil
		}
	}
	return Note{}, fmt.Errorf("索引中没有该 ID")
}

type Hit struct {
	ID, Title, Path, Date, Project, Snippet string
	matches, score                          int
	bestSnippet                             string
}

func normalize(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), "")
}

// Separate Han and Latin text, keeping a unit like 26GB together.
func terms(query string) []string {
	var words []string
	var b strings.Builder
	seen := make(map[string]bool)
	flush := func() {
		word := b.String()
		if word != "" && !seen[word] {
			words = append(words, word)
			seen[word] = true
		}
		b.Reset()
	}
	han := false
	for _, r := range strings.ToLower(query) {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if unicode.Is(unicode.Han, r) != han {
			flush()
			han = !han
		}
		b.WriteRune(r)
	}
	flush()
	return words
}

func snippet(body string, words []string) string {
	text := strings.Join(strings.Fields(body), " ")
	runes := []rune(text)
	lower := strings.ToLower(text)
	const width = 200
	start, best := 0, 0
	for _, word := range words {
		pos := strings.Index(lower, word)
		if pos < 0 {
			continue
		}
		offset := max(0, len([]rune(lower[:pos]))-45)
		window := normalize(string(runes[offset:min(len(runes), offset+width)]))
		score := 0
		for _, w := range words {
			if strings.Contains(window, w) {
				score++
			}
		}
		// On a tie prefer the later query term, often more specific than the title.
		if score >= best {
			start, best = offset, score
		}
	}
	end := min(len(runes), start+width)
	result := string(runes[start:end])
	if start > 0 {
		result = "…" + result
	}
	if end < len(runes) {
		result += "…"
	}
	return result
}

func (i Index) Search(query, project string, limit int) ([]Hit, error) {
	notes, err := i.Load()
	if err != nil {
		return nil, err
	}
	return searchNotes(notes, query, project, limit, project == "")
}

// SearchProject is always project-scoped, including the empty default project.
func (i Index) SearchProject(query, project string, limit int) ([]Hit, error) {
	hits, _, err := i.SearchProjectAt(query, project, limit, time.Now())
	return hits, err
}

// SearchProjectAt binds every excerpt to the exact snapshot searched, so
// a later edit cannot accidentally authorize an earlier excerpt.
func (i Index) SearchProjectAt(query, project string, limit int, at time.Time) ([]Hit, []Revision, error) {
	snap, err := i.ReviewSnapshot(project, at)
	if err != nil {
		return nil, nil, err
	}
	hits, err := searchNotes(snap.notes, query, project, limit, false)
	if err != nil {
		return nil, nil, err
	}
	var revisions []Revision
	for _, hit := range hits {
		ref, ok := snap.Revision(hit.ID)
		if !ok {
			return nil, nil, fmt.Errorf("未能核对笔记版本")
		}
		revisions = append(revisions, ref)
	}
	return hits, revisions, nil
}

func searchNotes(notes []Note, query, project string, limit int, allProjects bool) ([]Hit, error) {
	words := terms(query)
	if len(words) == 0 || len(words) > 32 || len(query) > 2048 {
		return nil, fmt.Errorf("请输入 1 到 32 个关键词，多个词用空格隔开")
	}
	if limit < 1 || limit > 20 {
		return nil, fmt.Errorf("返回数量应为 1 到 20")
	}
	var hits []Hit
	for _, n := range notes {
		if !allProjects && project != n.Project {
			continue
		}
		h := Hit{ID: n.ID, Title: n.Title, Path: n.Path, Date: n.Date, Project: n.Project}
		title, summary, body := normalize(n.Title), normalize(n.Summary), normalize(n.Text)
		for _, w := range words {
			before := h.score
			if strings.Contains(title, w) {
				h.score += 8
			}
			if strings.Contains(summary, w) {
				h.score += 4
			}
			if strings.Contains(body, w) {
				h.score++
			}
			if h.score > before {
				h.matches++
			}
		}
		if h.matches > 0 {
			h.Snippet = snippet(n.Text, words)
			hits = append(hits, h)
		}
	}
	sort.SliceStable(hits, func(a, b int) bool {
		x, y := hits[a], hits[b]
		if x.matches != y.matches {
			return x.matches > y.matches
		}
		if x.score != y.score {
			return x.score > y.score
		}
		return x.Date > y.Date
	})
	return hits[:min(len(hits), limit)], nil
}
