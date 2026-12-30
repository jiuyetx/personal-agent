package webchat

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"personal-agent/internal/workflow"
)

func workflowTestResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{Request: r, StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func checkV2Workflows(t *testing.T, st *store) {
	ctx := t.Context()
	s := testServer(t, st, "")
	owner := int64(4512)
	token, other := signIn(s, owner), signIn(s, owner+1)
	h := s.routes()
	call := func(method, path, body string, code int) *httptest.ResponseRecorder {
		t.Helper()
		res := request(h, method, path, body, token)
		if res.Code != code {
			t.Fatalf("%s %s: %d %s", method, path, res.Code, res.Body)
		}
		return res
	}
	upload := call("POST", "/v1/knowledge", `{"title":"Release notes.md","text":"Project Helix checkpoint with source evidence"}`, 200)
	var file knowledgeFile
	if json.Unmarshal(upload.Body.Bytes(), &file) != nil || !validID.MatchString(file.ID) {
		t.Fatal("file not created")
	}
	if res := request(h, "GET", "/v1/knowledge/"+file.ID, "", other); res.Code != 404 {
		t.Fatal("cross-owner file", res.Code)
	}
	if err := st.scoped(ctx, owner, func(tx pgx.Tx) error {
		var data []byte
		err := tx.QueryRow(ctx, "SELECT payload FROM webchat.knowledge_files WHERE id=$1", file.ID).Scan(&data)
		if strings.Contains(string(data), "Helix") {
			t.Fatal("plaintext file")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	id := randomID()
	body := fmt.Sprintf(`{"id":%q,"kind":"web_brief","page":"go-releases","query":"Helix","summary":true}`, id)
	call("POST", "/v1/workflows", body, 200)
	call("POST", "/v1/workflows", body, 200)
	call("POST", "/v1/workflows", strings.Replace(body, "Helix", "different", 1), 409)
	if res := request(h, "GET", "/v1/workflows/"+id, "", other); res.Code != 404 {
		t.Fatal("cross-owner run", res.Code)
	}
	if res := request(h, "GET", "/v1/workflow-metrics", "", ""); res.Code != 401 {
		t.Fatal("anonymous metrics", res.Code)
	}

	// Simulate a crashed worker that died after persisting a lease.
	ref := workflowRef{owner, id}
	var old workflow.Claim
	_, err := st.workflowChange(ctx, ref, func(v *workflowState) bool {
		claim, ok := v.Run.Claim(time.Now())
		old = claim
		v.Run.Steps[0].LeaseUntil = time.Now().Add(-time.Second)
		return ok
	})
	if err != nil || old.Token == "" {
		t.Fatal("lease", err)
	}
	s.workflowTick(ctx, st)
	_, err = st.workflowChange(ctx, ref, func(v *workflowState) bool {
		if v.Run.Finish(old, workflow.Result{Code: workflow.Success}, time.Now()) {
			t.Fatal("stale completion accepted")
		}
		v.Run.Steps[0].Next = time.Now().Add(-time.Second)
		return true
	})
	if err != nil {
		t.Fatal(err)
	}

	original := workflowBrowser
	t.Cleanup(func() { workflowBrowser = original })
	workflowBrowser = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != workflowPages["go-releases"] || r.Method != "GET" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected pilot request", r.Method, r.URL)
		}
		res := workflowTestResponse(r, 200, `<title>Go fixture</title><main><script>ignored script</script><p>Release sample</p></main>`)
		res.Header.Set("Content-Type", "text/html; charset=utf-8")
		return res, nil
	})}
	s.fast = "synthetic-fast"
	t.Setenv("PA_PRIMARY_INPUT_CNY_PER_M", "2")
	t.Setenv("PA_PRIMARY_OUTPUT_CNY_PER_M", "4")
	var models []string
	s.model.endpoint = "http://fixture"
	s.model.client = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		var req struct {
			Model    string
			Messages []message
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) != 2 || !strings.Contains(req.Messages[1].Content, "Release sample") ||
			!strings.Contains(req.Messages[1].Content, "Helix") || strings.Contains(req.Messages[1].Content, "ignored script") {
			t.Error("missing or unfiltered model input")
		}
		models = append(models, req.Model)
		if req.Model == s.fast {
			return workflowTestResponse(r, 404, `{}`), nil
		}
		return workflowTestResponse(r, 200, `{"done":true,"prompt_eval_count":30,"eval_count":7,"message":{"role":"assistant","content":"Pilot outcome [1] [2]"}}`), nil
	})}
	for range 4 {
		s.workflowTick(ctx, st)
	}
	out := call("GET", "/v1/workflows/"+id, "", 200)
	var detail workflowView
	if json.Unmarshal(out.Body.Bytes(), &detail) != nil || detail.Status != workflow.Completed || len(detail.Artifacts) != 2 ||
		detail.Summary == nil || detail.Steps[0].Attempts != 2 || detail.Usage.Calls != 2 || len(models) != 2 {
		t.Fatal("web workflow did not recover and finish", out.Body)
	}
	call("POST", "/v1/workflows/"+id, `{"action":"rate","useful":true}`, 200)
	const search = "/v1/workflows?q=PiLoT%20OuTcOmE"
	if got := call("GET", search, "", 200).Body.String(); !strings.Contains(got, id) || strings.Contains(got, "Pilot outcome") {
		t.Fatal("summary must be searchable without exposing the artifact in the list", got)
	}
	if got := request(h, "GET", search, "", other); got.Code != 200 || strings.TrimSpace(got.Body.String()) != "[]" {
		t.Fatal("cross-owner search", got.Code, got.Body)
	}
	if got := call("GET", "/v1/workflows?q=unrelated", "", 200); strings.Contains(got.Body.String(), id) {
		t.Fatal("unrelated workflow matched", got.Body)
	}

	goalID := randomID()
	sealed, err := st.goalSeal(owner, goalID, goalPayload{Steps: []goalStep{{ID: randomID(), Title: "Send portfolio draft", Status: "pending"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.goalCreate(ctx, owner, goalID, "Helix goal", nil, sealed); err != nil {
		t.Fatal(err)
	}
	id = randomID()
	call("POST", "/v1/workflows", fmt.Sprintf(`{"id":%q,"kind":"goal_review","goal_id":%q,"query":"Helix"}`, id, goalID), 200)
	call("POST", "/v1/workflows/"+id, `{"action":"pause"}`, 200)
	s.workflowTick(ctx, st)
	call("POST", "/v1/workflows/"+id, `{"action":"resume"}`, 200)
	for range 3 {
		s.workflowTick(ctx, st)
	}
	out = call("GET", "/v1/workflows/"+id, "", 200)
	if !strings.Contains(out.Body.String(), "Send portfolio draft") || !strings.Contains(out.Body.String(), "Helix checkpoint") ||
		!strings.Contains(out.Body.String(), `"status":"completed"`) {
		t.Fatal("goal review", out.Body)
	}

	s.googleApps = newGooglePlugin(Config{GoogleClientID: "v2-fixture"}, st)
	for _, kind := range []string{"gmail", "calendar"} {
		g := grantRecord{Account: linkedAccount{kind, randomID(), kind + "@example.test", "read"},
			Token: &oauth2.Token{AccessToken: "synthetic-access"}, Epoch: opaque(), ClientID: "v2-fixture"}
		if err := st.saveConnection(ctx, owner, g); err != nil {
			t.Fatal(err)
		}
	}
	s.googleApps.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Error("workflow attempted external write", r.Method)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			return workflowTestResponse(r, 200, `{"messages":[{"id":"aabb"}]}`), nil
		case strings.HasSuffix(r.URL.Path, "/messages/aabb"):
			return workflowTestResponse(r, 200, `{"id":"aabb","snippet":"Interview details","labelIds":["UNREAD","INBOX"],"payload":{"headers":[{"name":"Subject","value":"Interview invitation"}]}}`), nil
		case strings.HasSuffix(r.URL.Path, "/events"):
			return workflowTestResponse(r, 200, `{"items":[{"id":"fixture-event","summary":"Team meeting","start":{"dateTime":"2027-01-01T10:00:00Z"},"end":{"dateTime":"2027-01-01T11:00:00Z"}}]}`), nil
		default:
			t.Error("unexpected connector request", r.URL)
			return workflowTestResponse(r, 404, `{}`), nil
		}
	})
	id = randomID()
	call("POST", "/v1/workflows", fmt.Sprintf(`{"id":%q,"kind":"inbox_agenda"}`, id), 200)
	for range 3 {
		s.workflowTick(ctx, st)
	}
	out = call("GET", "/v1/workflows/"+id, "", 200)
	if !strings.Contains(out.Body.String(), "Interview invitation") || !strings.Contains(out.Body.String(), "Team meeting") ||
		!strings.Contains(out.Body.String(), `"status":"completed"`) {
		t.Fatal("inbox agenda", out.Body)
	}
	metrics := call("GET", "/v1/workflow-metrics", "", 200)
	var rows []workflowMetrics
	if json.Unmarshal(metrics.Body.Bytes(), &rows) != nil || len(rows) != 3 || rows[2].Useful != 1 || rows[2].Retries != 1 || rows[2].ModelCalls != 2 ||
		rows[0].ModelCalls != 0 || rows[1].ModelCalls != 0 {
		t.Fatal("metrics", metrics.Body)
	}
	call("DELETE", "/v1/knowledge/"+file.ID, "", 200)
	call("GET", "/v1/knowledge/"+file.ID, "", 404)
}

func TestWorkflowBrowserTextIsolation(t *testing.T) {
	title, text, err := extractWorkflowPage(strings.NewReader(`<title>Demo</title><main><script>script text</script><nav>Nav</nav><form>Form</form><p>Hello HTML &amp; world</p></main>`))
	if err != nil || title != "Demo" || text != "Hello HTML & world" {
		t.Fatalf("extract %q %q %v", title, text, err)
	}
	if _, err := readWorkflowPage(t.Context(), "https://localhost/"); err != errInvalid {
		t.Fatal("accepted external URL", err)
	}
}
