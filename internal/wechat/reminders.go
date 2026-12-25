package wechat

import (
	"fmt"
	"time"
)

var china = time.FixedZone("CST", 8*3600)

type task struct {
	ID    int
	At    time.Time
	Daily bool
	Text  string
}

func (t task) String() string {
	when := t.At.In(china).Format("2006-01-02 15:04:05")
	if t.Daily {
		when = "每天 " + t.At.In(china).Format("15:04")
	}
	return fmt.Sprintf("#%d %s %s", t.ID, when, t.Text)
}
func (b *bot) due(now time.Time) bool {
	changed := false
	keep := b.Tasks[:0]
	for _, t := range b.Tasks {
		if !now.Before(t.At) {
			changed = true
			b.queue("提醒："+t.Text, b.Token)
			if !t.Daily {
				continue
			}
			t.At = t.At.Add((now.Sub(t.At)/(24*time.Hour) + 1) * 24 * time.Hour)
		}
		keep = append(keep, t)
	}
	b.Tasks = keep
	return changed
}
