package google

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	cal "google.golang.org/api/calendar/v3"
)

var eventID = regexp.MustCompile("^[0-9a-f]{32}$")

func stamp(t time.Time) string { return t.Format(time.RFC3339) }
func (r *run) day(s string) (time.Time, error) {
	switch s {
	case "", "today", "今天":
		s = r.now.Format(time.DateOnly)
	case "tomorrow", "明天":
		s = r.now.AddDate(0, 0, 1).Format(time.DateOnly)
	}
	d, e := time.ParseInLocation(time.DateOnly, s, zone)
	if e != nil {
		return d, invalid
	}
	return d, nil
}
func (r *run) slot(f []string) (time.Time, time.Time, error) {
	if len(f) < 3 {
		return time.Time{}, time.Time{}, invalid
	}
	d, e := r.day(f[0])
	t, te := time.Parse("15:04", f[1])
	n, ne := strconv.Atoi(f[2])
	if e != nil || te != nil || ne != nil || n < 1 || n > 1440 {
		return d, d, invalid
	}
	d = d.Add(time.Duration(t.Hour()*60+t.Minute()) * time.Minute)
	return d, d.Add(time.Duration(n) * time.Minute), nil
}
func (r *run) calendar(args []string) (string, error) {
	if len(args) == 0 {
		args = []string{"list"}
	}
	f := args[1:]
	switch args[0] {
	case "init":
		if len(f) == 0 {
			return r.propose(ticket{Kind: "init"})
		}
	case "list":
		if len(f) > 1 {
			return "", invalid
		}
		d, e := r.day(strings.Join(f, ""))
		if e != nil {
			return "", e
		}
		return r.agenda(d)
	case "free":
		if len(f) != 3 {
			return "", invalid
		}
		start, end, e := r.slot(f)
		if e != nil {
			return "", e
		}
		if e = r.conflicts(ticket{Start: start, End: end}); e != nil {
			return "", e
		}
		return "主日历和已绑定专属日历在这个时段没有忙碌事件。", nil
	case "create":
		if len(f) < 4 {
			return "", invalid
		}
		start, end, e := r.slot(f)
		title := strings.Join(f[3:], " ")
		if e != nil || !safeLine(title, 120) {
			return "", invalid
		}
		return r.propose(ticket{Kind: "create", Event: newEventID(), Start: start, End: end, Title: title})
	case "move", "delete":
		if (args[0] == "move" && len(f) != 4) || (args[0] == "delete" && len(f) != 1) {
			return "", invalid
		}
		ev, e := r.owned(f[0])
		if e != nil {
			return "", e
		}
		start, sa := time.Parse(time.RFC3339, ev.Start.DateTime)
		end, ea := time.Parse(time.RFC3339, ev.End.DateTime)
		if sa != nil || ea != nil {
			return "", changed
		}
		beforeStart, beforeEnd := start, end
		if args[0] == "move" {
			start, end, e = r.slot(f[1:])
			if e != nil {
				return "", e
			}
		}
		return r.propose(ticket{Kind: args[0], Event: ev.Id, ETag: ev.Etag, Title: ev.Summary, Start: start, End: end, BeforeStart: beforeStart, BeforeEnd: beforeEnd})
	}
	return "", invalid
}

func (r *run) owned(id string) (*cal.Event, error) {
	if r.Calendar == "" || !eventID.MatchString(id) || !r.has(cal.CalendarAppCreatedScope) {
		return nil, denied
	}
	ev, e := r.cal.Events.Get(r.Calendar, id).Context(r.ctx).Do()
	if e != nil || ev.Id != id || ev.Etag == "" || ev.Status == "cancelled" || ev.ExtendedProperties == nil || ev.ExtendedProperties.Private["origin"] != "personal-agent" || ev.Start == nil || ev.End == nil || len(ev.Attendees) > 0 || len(ev.Recurrence) > 0 || ev.RecurringEventId != "" || !safeLine(ev.Summary, 120) {
		return nil, changed
	}
	return ev, nil
}
func (r *run) events(id string, start, end time.Time) ([]*cal.Event, error) {
	list, e := r.cal.Events.List(id).TimeMin(stamp(start)).TimeMax(stamp(end)).SingleEvents(true).OrderBy("startTime").MaxResults(100).Context(r.ctx).Do()
	if e != nil || list.NextPageToken != "" {
		return nil, unavailable
	}
	return list.Items, nil
}
func (r *run) agenda(d time.Time) (string, error) {
	var lines []string
	for _, id := range []string{"primary", r.Calendar} {
		if id == "" {
			continue
		}
		evs, e := r.events(id, d, d.AddDate(0, 0, 1))
		if e != nil {
			return "", e
		}
		for _, ev := range evs {
			if ev.Start == nil || ev.Status == "cancelled" {
				continue
			}
			label := "全天"
			if t, e := time.Parse(time.RFC3339, ev.Start.DateTime); e == nil {
				label = t.In(zone).Format("15:04")
			}
			line := label + " " + clean(ev.Summary, 80)
			if id == r.Calendar && eventID.MatchString(ev.Id) {
				line += " [" + ev.Id + "]"
			}
			lines = append(lines, line)
		}
	}
	sort.Strings(lines)
	header := fmt.Sprintf("%s 北京时间 · %d 项日程", d.Format(time.DateOnly), len(lines))
	return header + "\n" + strings.Join(lines[:min(len(lines), 16)], "\n"), nil
}
func (r *run) conflicts(a ticket) error {
	busy, e := r.cal.Freebusy.Query(&cal.FreeBusyRequest{TimeMin: stamp(a.Start), TimeMax: stamp(a.End), Items: []*cal.FreeBusyRequestItem{{Id: "primary"}}}).Context(r.ctx).Do()
	if e != nil {
		return unavailable
	}
	primary, ok := busy.Calendars["primary"]
	if !ok || len(primary.Errors) > 0 {
		return unavailable
	}
	conflict := errors.New("这个时段已被占用，请更换时间。")
	if len(primary.Busy) > 0 {
		return conflict
	}
	if r.Calendar != "" {
		events, e := r.events(r.Calendar, a.Start, a.End)
		if e != nil {
			return e
		}
		for _, ev := range events {
			if ev.Id != a.Event && ev.Status != "cancelled" && ev.Transparency != "transparent" {
				return conflict
			}
		}
	}
	return nil
}

// dispatchCalendar returns the provider reference and the version returned
// by the write. Only that version can be automatically compensated.
func (r *run) dispatchCalendar(a ticket) (string, string, error) {
	if a.Kind == "init" {
		c, err := r.cal.Calendars.Insert(&cal.Calendar{Summary: "Personal Agent", TimeZone: "Asia/Shanghai"}).Context(r.ctx).Do()
		if err != nil || !r.validCalendar(c.Id) {
			return "", "", unavailable
		}
		return c.Id, "", nil
	}
	if a.Kind == "delete" {
		call := r.cal.Events.Delete(r.Calendar, a.Event).Context(r.ctx)
		call.Header().Set("If-Match", a.ETag)
		return a.Event, "", call.Do()
	}
	body := &cal.Event{Start: &cal.EventDateTime{DateTime: stamp(a.Start)}, End: &cal.EventDateTime{DateTime: stamp(a.End)}}
	var ev *cal.Event
	var err error
	switch a.Kind {
	case "create":
		body.Id = a.Event
		body.Summary = a.Title
		body.ExtendedProperties = &cal.EventExtendedProperties{Private: map[string]string{"origin": "personal-agent"}}
		body.Reminders = &cal.EventReminders{Overrides: []*cal.EventReminder{{Method: "popup", Minutes: 30}}, ForceSendFields: []string{"UseDefault"}}
		ev, err = r.cal.Events.Insert(r.Calendar, body).Context(r.ctx).Do()
	case "move":
		call := r.cal.Events.Patch(r.Calendar, a.Event, body).Context(r.ctx)
		call.Header().Set("If-Match", a.ETag)
		ev, err = call.Do()
	default:
		return "", "", invalid
	}
	if err != nil || ev.Id != a.Event || ev.Etag == "" {
		return "", "", unavailable
	}
	return ev.Id, ev.Etag, nil
}

func (r *run) validCalendar(id string) bool {
	return !strings.EqualFold(id, "primary") && !strings.EqualFold(id, r.config.Email) && safeLine(id, 512)
}
