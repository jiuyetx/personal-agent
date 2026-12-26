package webchat

import (
	"context"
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

func calendarOperation(ctx context.Context, api *calendar.Service, op string, in connectorRequest) (any, error) {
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
