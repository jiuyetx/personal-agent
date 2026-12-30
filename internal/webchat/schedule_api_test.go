package webchat

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// checkScheduleAPI exercises the REST surface behind the iOS task center:
// create, list with decrypted text, pause/resume/cancel, and the today
// aggregate. It runs inside the isolated Postgres suite.
func checkScheduleAPI(t *testing.T, db *store) {
	s := testServer(t, db, "")
	h := s.routes()
	owner := int64(991)
	token := signIn(s, owner)
	other := signIn(s, owner+1)

	call := func(method, path, body, tok string) *httptest.ResponseRecorder {
		return request(h, method, path, body, tok)
	}
	if call("GET", "/v1/scheduled", "", "").Code != 401 {
		t.Fatal("unauthenticated list")
	}
	created := call("POST", "/v1/scheduled", `{"kind":"reminder","when":"in 30m","text":"喝水"}`, token)
	if created.Code != 200 {
		t.Fatal("create", created.Code, created.Body)
	}
	var task apiSchedule
	if err := json.Unmarshal(created.Body.Bytes(), &task); err != nil || task.ID == "" || task.Text != "喝水" || task.Kind != "reminder" || task.Status != "active" || task.NextRunAt == 0 {
		t.Fatal("created task", created.Body)
	}
	if call("POST", "/v1/scheduled", `{"kind":"bogus","when":"in 1h","text":"x"}`, token).Code != 400 {
		t.Fatal("bad kind accepted")
	}
	if call("POST", "/v1/scheduled", `{"kind":"reminder","when":"not a time","text":"x"}`, token).Code != 400 {
		t.Fatal("bad schedule accepted")
	}
	list := call("GET", "/v1/scheduled", "", token)
	if list.Code != 200 || !strings.Contains(list.Body.String(), "喝水") {
		t.Fatal("list", list.Code, list.Body)
	}
	var tasks []apiSchedule
	if err := json.Unmarshal(list.Body.Bytes(), &tasks); err != nil || len(tasks) != 1 {
		t.Fatal("list decode", err)
	}
	listed := runTool(t, s.scheduleTools(owner, task.Conv), "schedule_list", "{}")
	if !strings.Contains(listed, task.ID) || !strings.Contains(listed, task.Text) {
		t.Fatal("schedule_list missing task or text", listed)
	}
	if got := runTool(t, s.scheduleTools(owner+1, task.Conv), "schedule_list", "{}"); got != "No scheduled tasks." {
		t.Fatal("cross-owner schedule_list", got)
	}
	// Another owner sees and controls nothing.
	if got := call("GET", "/v1/scheduled", "", other); got.Code != 200 || strings.Contains(got.Body.String(), "喝水") {
		t.Fatal("cross-owner list", got.Body)
	}
	if call("POST", "/v1/scheduled/"+task.ID, `{"action":"pause"}`, other).Code != 404 {
		t.Fatal("cross-owner update")
	}
	paused := call("POST", "/v1/scheduled/"+task.ID, `{"action":"pause"}`, token)
	if paused.Code != 200 || !strings.Contains(paused.Body.String(), `"status":"paused"`) {
		t.Fatal("pause", paused.Code, paused.Body)
	}
	resumed := call("POST", "/v1/scheduled/"+task.ID, `{"action":"resume"}`, token)
	if resumed.Code != 200 || !strings.Contains(resumed.Body.String(), `"status":"active"`) || !strings.Contains(resumed.Body.String(), "喝水") {
		t.Fatal("resume", resumed.Code, resumed.Body)
	}
	if call("POST", "/v1/scheduled/"+task.ID, `{"action":"explode"}`, token).Code != 400 {
		t.Fatal("bad action accepted")
	}
	cancelled := call("POST", "/v1/scheduled/"+task.ID, `{"action":"cancel"}`, token)
	if cancelled.Code != 200 || !strings.Contains(cancelled.Body.String(), `"status":"cancelled"`) {
		t.Fatal("cancel", cancelled.Code, cancelled.Body)
	}

	today := call("GET", "/v1/today", "", token)
	if today.Code != 200 {
		t.Fatal("today", today.Code, today.Body)
	}
	var agg struct {
		Digests   []todayDigest `json:"digests"`
		Scheduled []apiSchedule `json:"scheduled"`
		Tasks     int           `json:"tasks"`
	}
	if err := json.Unmarshal(today.Body.Bytes(), &agg); err != nil || agg.Tasks != 1 {
		t.Fatal("today decode", err, today.Body)
	}
}
