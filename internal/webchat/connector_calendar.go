package webchat

import (
	"context"
	"sort"
	"strings"
	"time"

	calendar "google.golang.org/api/calendar/v3"

	"personal-agent/internal/mailtext"
)

type agendaRow struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Start    string `json:"start"`
	End      string `json:"end"`
	Location string `json:"location"`
	AllDay   bool   `json:"all_day"`
}
type agendaPage struct {
	Items []agendaRow `json:"items"`
	Next  string      `json:"next"`
}

type freeSlot struct {
	Start       string `json:"start"`
	End         string `json:"end"`
	DurationMin int    `json:"duration_minutes"`
}

// validCalendarEventID checks Google Calendar event IDs (base32hex/alnum plus _ and -).
func validCalendarEventID(id string) bool {
	if len(id) < 5 || len(id) > 1024 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// calendarFreeSlots computes exact minute-level free intervals inside
// [windowStart, windowEnd] by subtracting overlapping timed busy events.
func calendarFreeSlots(windowStart, windowEnd time.Time, busy []agendaRow, minDuration time.Duration) []freeSlot {
	if !windowEnd.After(windowStart) {
		return nil
	}
	if minDuration <= 0 {
		minDuration = 15 * time.Minute
	}
	type span struct {
		start time.Time
		end   time.Time
	}
	var blocked []span
	for _, ev := range busy {
		if ev.AllDay {
			continue
		}
		s, e1 := time.Parse(time.RFC3339, ev.Start)
		e, e2 := time.Parse(time.RFC3339, ev.End)
		if e1 != nil || e2 != nil || !e.After(s) {
			continue
		}
		if !e.After(windowStart) || !s.Before(windowEnd) {
			continue
		}
		if s.Before(windowStart) {
			s = windowStart
		}
		if e.After(windowEnd) {
			e = windowEnd
		}
		blocked = append(blocked, span{start: s, end: e})
	}
	sort.Slice(blocked, func(i, j int) bool {
		if blocked[i].start.Equal(blocked[j].start) {
			return blocked[i].end.Before(blocked[j].end)
		}
		return blocked[i].start.Before(blocked[j].start)
	})

	var merged []span
	for _, b := range blocked {
		if len(merged) == 0 || b.start.After(merged[len(merged)-1].end) {
			merged = append(merged, b)
		} else if b.end.After(merged[len(merged)-1].end) {
			merged[len(merged)-1].end = b.end
		}
	}

	var slots []freeSlot
	cursor := windowStart
	appendIfLongEnough := func(s, e time.Time) {
		dur := e.Sub(s)
		if dur >= minDuration {
			slots = append(slots, freeSlot{
				Start:       s.Format(time.RFC3339),
				End:         e.Format(time.RFC3339),
				DurationMin: int(dur / time.Minute),
			})
		}
	}
	for _, b := range merged {
		if b.start.After(cursor) {
			appendIfLongEnough(cursor, b.start)
		}
		if b.end.After(cursor) {
			cursor = b.end
		}
	}
	if windowEnd.After(cursor) {
		appendIfLongEnough(cursor, windowEnd)
	}
	return slots
}

func calendarOperation(ctx context.Context, api *calendar.Service, op string, in connectorRequest) (any, error) {
	if op == "cancelEvent" {
		if !validCalendarEventID(in.ID) {
			return nil, errInvalid
		}
		if err := api.Events.Delete("primary", in.ID).SendUpdates("none").Context(ctx).Do(); err != nil {
			return nil, err
		}
		return map[string]string{"id": in.ID, "status": "cancelled"}, nil
	}

	start, e1 := time.Parse(time.RFC3339, in.Start)
	end, e2 := time.Parse(time.RFC3339, in.End)
	if e1 != nil || e2 != nil || !end.After(start) || end.Sub(start) > 32*24*time.Hour || len(in.Page) > 2048 {
		return nil, errInvalid
	}
	if op == "createEvent" {
		if !validConnectorLine(in.Subject, 480) || !validID.MatchString(in.ID) {
			return nil, errInvalid
		}
		// Client-supplied stable event IDs make duplicate submissions conflict.
		event := &calendar.Event{Id: in.ID, Summary: in.Subject, Start: &calendar.EventDateTime{DateTime: in.Start}, End: &calendar.EventDateTime{DateTime: in.End}}
		saved, e := api.Events.Insert("primary", event).SendUpdates("none").Context(ctx).Do()
		if e != nil {
			return nil, e
		}
		if saved.Id != in.ID {
			return nil, errConflict
		}
		return map[string]string{"id": saved.Id}, nil
	}
	if op == "updateEvent" {
		if !validCalendarEventID(in.ID) {
			return nil, errInvalid
		}
		patch := &calendar.Event{
			Start: &calendar.EventDateTime{DateTime: in.Start},
			End:   &calendar.EventDateTime{DateTime: in.End},
		}
		if strings.TrimSpace(in.Subject) != "" {
			if !validConnectorLine(in.Subject, 480) {
				return nil, errInvalid
			}
			patch.Summary = in.Subject
		}
		saved, e := api.Events.Patch("primary", in.ID, patch).SendUpdates("none").Context(ctx).Do()
		if e != nil {
			return nil, e
		}
		return map[string]string{"id": saved.Id}, nil
	}

	q := api.Events.List("primary").TimeMin(in.Start).TimeMax(in.End).SingleEvents(true).OrderBy("startTime").MaxResults(100)
	if in.Page != "" {
		q.PageToken(in.Page)
	}
	list, e := q.Fields("items(id,summary,start,end,location,status),nextPageToken").Context(ctx).Do()
	if e != nil {
		return nil, e
	}
	out := agendaPage{Items: []agendaRow{}, Next: list.NextPageToken}
	for _, ev := range list.Items {
		if ev.Start == nil || ev.End == nil || ev.Status == "cancelled" {
			continue
		}
		row := agendaRow{ID: ev.Id, Title: mailtext.Clean(ev.Summary, 300), Location: mailtext.Clean(ev.Location, 300), Start: ev.Start.DateTime, End: ev.End.DateTime}
		if ev.Start.Date != "" {
			row.AllDay = true
			row.Start = ev.Start.Date
			row.End = ev.End.Date
		}
		out.Items = append(out.Items, row)
	}
	return out, nil
}
