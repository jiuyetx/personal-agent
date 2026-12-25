// Package screenshot extracts a reviewable record from a local screenshot.
package screenshot

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode"

	"personal-agent/internal/analytics"
)

//go:embed vision.swift
var visionScript string

type Fields struct {
	Topic    string `json:"topic"`
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

var labels = regexp.MustCompile(`(?i)^(Topic|主题|考点|Question|题干|问题|My Answer|我的答案)\s*[:：]\s*(.*)$`)

func parse(lines []string) Fields {
	var p Fields
	active := &p.Question
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if parts := labels.FindStringSubmatch(line); parts != nil {
			switch strings.ToLower(parts[1]) {
			case "topic", "主题", "考点":
				active = &p.Topic
			case "my answer", "我的答案":
				active = &p.Answer
			default:
				active = &p.Question
			}
			line = strings.TrimSpace(parts[2])
		}
		if line != "" {
			if *active != "" {
				*active += "\n"
			}
			*active += line
		}
	}
	p.Topic = strings.ToLower(strings.TrimSpace(p.Topic))
	return p
}

func (f Fields) Valid(final bool) bool {
	if final || f.Topic != "" {
		if s, ok := analytics.Topic(f.Topic); !ok || s != f.Topic {
			return false
		}
	}
	question, answer := []rune(f.Question), []rune(f.Answer)
	if strings.TrimSpace(f.Question) == "" || len(question) > 900 || len(answer) > 500 {
		return false
	}
	bad := func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }
	return !strings.ContainsFunc(f.Question, bad) && !strings.ContainsFunc(f.Answer, bad)
}

func Recognize(ctx context.Context, path string) (Fields, error) {
	if runtime.GOOS != "darwin" {
		return Fields{}, errors.New("本地截图识别需要 macOS Vision")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return Fields{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return Fields{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 12<<20 {
		return Fields{}, errors.New("请使用不超过 12 MB 的 PNG 或 JPEG 文件")
	}
	cfg, _, err := image.DecodeConfig(f)
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 5000 || cfg.Height > 5000 {
		return Fields{}, errors.New("请使用边长不超过 5000 像素的 PNG 或 JPEG 文件")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/swift", "-", path)
	cmd.Stdin = strings.NewReader(visionScript)
	raw, err := cmd.Output()
	if err != nil {
		return Fields{}, fmt.Errorf("本地 Vision 识别失败：%w", err)
	}
	var lines []string
	if err = json.Unmarshal(raw, &lines); err != nil {
		return Fields{}, err
	}
	fields := parse(lines)
	if !fields.Valid(false) {
		return Fields{}, errors.New("无法提取有效题干或字段过长，请裁剪截图后重试")
	}
	return fields, nil
}
