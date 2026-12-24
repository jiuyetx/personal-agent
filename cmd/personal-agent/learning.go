package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"personal-agent/internal/learning"
)

func runLearningWeek(out io.Writer, args []string, path, owner, project string, now time.Time) error {
	if path == "" || len(args) < 1 || len(args) > 2 || args[0] != "week" {
		return fmt.Errorf("用法 personal-agent -learning-events 文件 [-learning-owner 所有者] [-project 项目] learn week [YYYY-MM-DD]")
	}
	week := now
	if len(args) == 2 {
		var err error
		week, err = time.Parse(time.DateOnly, args[1])
		if err != nil {
			return fmt.Errorf("周内日期需为 YYYY-MM-DD：%w", err)
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("打开学习事件文件：%w", err)
	}
	defer file.Close()

	events, err := readLearningEvents(file)
	if err != nil {
		return err
	}
	report, err := learning.WeeklyReport(events, learning.Scope{Owner: owner, Project: project}, week, now)
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, report.String())
	return err
}

func readLearningEvents(in io.Reader) ([]learning.Event, error) {
	var events []learning.Event
	scanner := bufio.NewScanner(in)
	for line := 1; scanner.Scan(); line++ {
		record := strings.TrimSpace(scanner.Text())
		if record == "" {
			continue
		}
		var e *learning.Event
		decoder := json.NewDecoder(strings.NewReader(record))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&e); err != nil {
			return nil, fmt.Errorf("学习事件第 %d 行：%w", line, err)
		}
		if e == nil {
			return nil, fmt.Errorf("学习事件第 %d 行应为 JSON 对象", line)
		}
		if _, err := decoder.Token(); err != io.EOF {
			return nil, fmt.Errorf("学习事件第 %d 行应只有一个 JSON 对象", line)
		}
		events = append(events, *e)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("读取学习事件：%w", err)
	}
	return events, nil
}
