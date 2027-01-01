package webchat

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// deploy/check-webchat.sh owns this throwaway PostgreSQL cluster.
func TestIsolatedPostgres(t *testing.T) {
	dir := os.Getenv("WEBCHAT_TEST_SOCKET")
	if dir == "" {
		t.Skip("run deploy/check-webchat.sh to provision a disposable cluster")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	dsn := "host=" + dir + " port=55179 sslmode=disable "
	admin, err := pgx.Connect(ctx, dsn+"user=postgres dbname=postgres")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	if _, err = admin.Exec(ctx, "CREATE ROLE pa_webchat LOGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err = admin.Exec(ctx, "CREATE DATABASE pa_webchat_test"); err != nil {
		t.Fatal(err)
	}
	adminDB, err := pgx.Connect(ctx, dsn+"user=postgres dbname=pa_webchat_test")
	if err != nil {
		t.Fatal(err)
	}
	defer adminDB.Close(ctx)
	if err = ApplyMigrations(ctx, adminDB); err != nil {
		t.Fatal(err)
	}
	if err = ApplyMigrations(ctx, adminDB); err != nil {
		t.Fatal("migrations not idempotent", err)
	}
	key := make([]byte, 32)
	rand.Read(key)
	if _, err = openStore(ctx, dsn+"user=postgres dbname=pa_webchat_test", key); err == nil {
		t.Fatal("accepted privileged role")
	}
	runtimeDSN := dsn + "user=pa_webchat dbname=pa_webchat_test pool_max_conns=1"
	cfg := Config{Origin: testOrigin, ClientID: "synthetic", ClientSecret: "synthetic", DatabaseURL: runtimeDSN, Key: key,
		Model: "test", OllamaURL: "http://127.0.0.1:11434", TraceDir: t.TempDir() + "/journal"}
	handler, closeDB, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal("startup", err)
	}
	res := request(handler, "POST", "/v1/chat", `{"message":"not authenticated"}`, "")
	closeDB()
	if res.Code != 401 || !validID.MatchString(res.Header().Get("X-Trace-Id")) {
		t.Fatal("server wiring")
	}
	t.Run("InterestInvalidConfiguration", func(t *testing.T) {
		t.Setenv("WEBCHAT_INTEREST_GRANTS", `[{"owner":123,"jobs":true,"unexpected":true}]`)
		handler, closeInvalid, err := Open(t.Context(), cfg)
		if err != nil {
			t.Fatalf("invalid interest grant stopped unrelated services: %v", err)
		}
		defer closeInvalid()
		if r := request(handler, "GET", "/v1/scheduled", "", ""); r.Code != 401 {
			t.Fatalf("unrelated API unavailable: %d", r.Code)
		}
	})
	t.Run("InterestMigrationAndPrivileges", func(t *testing.T) {
		oldQueue, _ := migrationFiles.ReadFile("migrations/008_schedule.sql")
		if err := applyMigrationSet(ctx, adminDB, []string{string(oldQueue), "SELECT 1 / 0;"}); err == nil {
			t.Fatal("injected migration failure succeeded")
		}
		if safe, err := openStore(ctx, runtimeDSN, key); err != nil {
			t.Fatalf("failed migration left mixed queues: %v", err)
		} else {
			safe.db.Close()
		}
		if _, err := adminDB.Exec(ctx, "REVOKE EXECUTE ON FUNCTION webchat.claim_scheduled(integer) FROM pa_webchat"); err != nil {
			t.Fatal(err)
		}
		if unsafe, err := openStore(ctx, runtimeDSN, key); err == nil {
			unsafe.db.Close()
			t.Fatal("accepted missing ordinary queue privilege")
		}
		if _, err := adminDB.Exec(ctx, "GRANT EXECUTE ON FUNCTION webchat.claim_scheduled(integer) TO pa_webchat"); err != nil {
			t.Fatal(err)
		}
		if _, err := adminDB.Exec(ctx, string(oldQueue)); err != nil {
			t.Fatal(err)
		}
		if unsafe, err := openStore(ctx, runtimeDSN, key); err == nil {
			unsafe.db.Close()
			t.Fatal("accepted mixed scheduler queue")
		}
		newQueue, _ := migrationFiles.ReadFile("migrations/020_interest_queue.sql")
		if _, err := adminDB.Exec(ctx, string(newQueue)); err != nil {
			t.Fatal(err)
		}
		if _, err := adminDB.Exec(ctx, "REVOKE UPDATE(interest_progress) ON webchat.scheduled FROM pa_webchat"); err != nil {
			t.Fatal(err)
		}
		if unsafe, err := openStore(ctx, runtimeDSN, key); err == nil {
			unsafe.db.Close()
			t.Fatal("accepted missing interest column privilege")
		}
		if _, err := adminDB.Exec(ctx, "GRANT UPDATE(interest_progress) ON webchat.scheduled TO pa_webchat"); err != nil {
			t.Fatal(err)
		}
		if _, err := adminDB.Exec(ctx, "ALTER TABLE webchat.scheduled RENAME COLUMN interest_checked_at TO interest_checked_at_missing"); err != nil {
			t.Fatal(err)
		}
		if unsafe, err := openStore(ctx, runtimeDSN, key); err == nil {
			unsafe.db.Close()
			t.Fatal("accepted missing interest migration")
		}
		if _, err := adminDB.Exec(ctx, "ALTER TABLE webchat.scheduled RENAME COLUMN interest_checked_at_missing TO interest_checked_at"); err != nil {
			t.Fatal(err)
		}
	})
	for _, table := range []string{"conversations", "turns", "grants", "tasks", "memories", "google_connections", "social_identities", "sessions", "mail_digests", "scheduled", "actions", "mail_rules", "goals", "knowledge_files", "workflows", "feed_reads", "followup_settings", "agent_events", "push_devices", "push_queue"} {
		if _, err := adminDB.Exec(ctx, "ALTER TABLE webchat."+table+" DISABLE ROW LEVEL SECURITY"); err != nil {
			t.Fatal(err)
		}
		if _, closeUnsafe, err := Open(ctx, cfg); err == nil {
			closeUnsafe()
			t.Fatal("accepted database without RLS", table)
		}
		if _, err := adminDB.Exec(ctx, "ALTER TABLE webchat."+table+" ENABLE ROW LEVEL SECURITY"); err != nil {
			t.Fatal(err)
		}
	}

	db, err := openStore(ctx, runtimeDSN, key)
	if err != nil {
		t.Fatal(err)
	}
	defer db.db.Close()
	t.Run("SessionRestart", func(t *testing.T) { checkSessionRestart(t, cfg, db, adminDB) })
	t.Run("SocialIdentityIsolation", func(t *testing.T) {
		parallel, err := openStore(t.Context(), strings.Replace(runtimeDSN, "pool_max_conns=1", "pool_max_conns=4", 1), key)
		if err != nil {
			t.Fatal(err)
		}
		defer parallel.db.Close()
		checkSocialIdentityIsolation(t, parallel, db, adminDB)
	})
	t.Run("MailDigest", func(t *testing.T) { checkMailDigest(t, db) })
	t.Run("V2Workflows", func(t *testing.T) { checkV2Workflows(t, db) })
	t.Run("P1WorkflowChainingAndWakeup", func(t *testing.T) {
		parallel, err := openStore(t.Context(), strings.Replace(runtimeDSN, "pool_max_conns=1", "pool_max_conns=4", 1), key)
		if err != nil {
			t.Fatal(err)
		}
		defer parallel.db.Close()
		checkP1WorkflowChainingAndWakeup(t, parallel)
	})
	t.Run("DelegatedChat", func(t *testing.T) { checkDelegatedChat(t, db) })
	t.Run("Personalization", func(t *testing.T) { checkPersonalization(t, db) })
	t.Run("AgentFeed", func(t *testing.T) { checkAgentFeed(t, db) })
	t.Run("WorkDelivery", func(t *testing.T) { checkWorkDelivery(t, db) })
	t.Run("AutonomousFollowup", func(t *testing.T) { checkAutonomousFollowup(t, db) })
	t.Run("PushQueue", func(t *testing.T) { checkPushQueue(t, db) })
	t.Run("LiveAutonomy", func(t *testing.T) { checkLiveAutonomy(t, db) })
	t.Run("Timeline", func(t *testing.T) { checkTimeline(t, db, adminDB) })
	t.Run("TimelineChoices", func(t *testing.T) { checkTimelineChoices(t, db) })
	t.Run("InlineChoices", func(t *testing.T) { checkInlineChoices(t, db) })
	t.Run("P0PostgresCASAndGreeting", func(t *testing.T) {
		parallel, err := openStore(t.Context(), strings.Replace(runtimeDSN, "pool_max_conns=1", "pool_max_conns=4", 1), key)
		if err != nil {
			t.Fatal(err)
		}
		defer parallel.db.Close()
		checkP0PostgresCASAndGreeting(t, parallel)
	})
	t.Run("TimelineLive", func(t *testing.T) { checkTimelineLive(t, db) })
	t.Run("ScheduledBrief", func(t *testing.T) { checkScheduledBrief(t, db) })
	t.Run("InterestReauditDelivery", func(t *testing.T) { checkInterestReauditDelivery(t, db) })
	t.Run("InterestDirectedDelivery", func(t *testing.T) { checkInterestDirectedDelivery(t, db) })
	t.Run("ScheduledInterest", func(t *testing.T) {
		parallel, err := openStore(t.Context(), strings.Replace(runtimeDSN, "pool_max_conns=1", "pool_max_conns=4", 1), key)
		if err != nil {
			t.Fatal(err)
		}
		defer parallel.db.Close()
		checkScheduledInterest(t, parallel, runtimeDSN, key)
		checkInterestPartialFailure(t, parallel)
		checkInterestStaleBarkClaim(t, parallel)
		checkInterestRevokedNoRecall(t, parallel)
		checkInterestPreviewDeliveryQuota(t, parallel)
	})
	t.Run("ScheduledReceipt", func(t *testing.T) { checkScheduledReceipt(t, db) })
	t.Run("ScheduleAPI", func(t *testing.T) { checkScheduleAPI(t, db) })
	t.Run("ConnectorIsolation", func(t *testing.T) { checkConnectorIsolation(t, db) })
	t.Run("WebTaskIsolation", func(t *testing.T) {
		// Exercise row locking on separate connections during double approval.
		parallel, err := openStore(t.Context(), strings.Replace(runtimeDSN, "pool_max_conns=1", "pool_max_conns=4", 1), key)
		if err != nil {
			t.Fatal(err)
		}
		defer parallel.db.Close()
		testTaskIsolation(t, parallel, adminDB)
	})
	id := randomID()
	for _, owner := range []int64{1001, 1002} {
		if err := db.appendTurn(ctx, owner, id, turn{Revision: 1, Question: fmt.Sprint(owner), Answer: "private-answer"}); err != nil {
			t.Fatal(err)
		}
		if err := db.scoped(ctx, owner, func(tx pgx.Tx) error {
			// Intentionally no application filter: the policy itself must isolate.
			var count int
			var payload []byte
			if err := tx.QueryRow(ctx, "SELECT count(*) OVER (), payload FROM webchat.turns").Scan(&count, &payload); err != nil {
				return err
			}
			if count != 1 || bytes.Contains(payload, []byte("private-answer")) {
				return errors.New("unexpected rows or unencrypted content")
			}
			if _, err := db.aead.Open(nil, nil, payload, binding(owner+1, id, 1)); err == nil {
				return errors.New("cross-owner ciphertext accepted")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.scoped(ctx, 1001, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO webchat.turns VALUES(1002,$1,2,'abc')", id)
		return err
	}); err == nil || !strings.Contains(err.Error(), "42501") {
		t.Fatalf("expected RLS denial, got %v", err)
	}
	var visible int
	if err := db.db.QueryRow(ctx, "SELECT count(*) FROM webchat.conversations").Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("scope leaked from pool: %d %v", visible, err)
	}
	if err := db.appendTurn(ctx, 1001, id, turn{Revision: 2, Question: "new", Answer: "reply"}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(db.appendTurn(ctx, 1001, id, turn{Revision: 2, Question: "stale", Answer: "answer"}), errConflict) {
		t.Fatal("stale write")
	}
	for _, owner := range []int64{1001, 1002} {
		list, err := db.list(ctx, owner)
		if err != nil || len(list) != 1 || list[0].Title != fmt.Sprint(owner) {
			t.Fatal("title changed or crossed users", err)
		}
	}
	if err := db.remove(ctx, 1001, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.history(ctx, 1001, id, 0); !errors.Is(err, errMissing) {
		t.Fatal("deleted data visible")
	}
	if history, err := db.history(ctx, 1002, id, 0); err != nil || len(history) != 1 || history[0].Question != "1002" {
		t.Fatal("tenant B not preserved", err)
	}

	// Memory and search stay inside the same owner boundary.
	mem, err := db.addMemory(ctx, 1002, "drinks-green-tea", id)
	if err != nil || !validID.MatchString(mem.ID) || mem.Content != "drinks-green-tea" {
		t.Fatal("memory write", err)
	}
	if _, err := db.addMemory(ctx, 1002, "bad-source", randomID()); !errors.Is(err, errInvalid) {
		t.Fatal("memory accepted unknown conversation", err)
	}
	if mems, err := db.memories(ctx, 1001); err != nil || len(mems) != 0 {
		t.Fatal("memory leaked across owners", err)
	}
	mems, err := db.memories(ctx, 1002)
	if err != nil || len(mems) != 1 || mems[0].ID != mem.ID {
		t.Fatal("memory list", err, mems)
	}
	hits, err := db.search(ctx, 1002, "private")
	if err != nil || len(hits) != 1 || hits[0].Conversation != id || hits[0].Field != "answer" || hits[0].Title != "1002" {
		t.Fatal("search miss", err, hits)
	}
	if hits, err := db.search(ctx, 1001, "private"); err != nil || len(hits) != 0 {
		t.Fatal("search leaked across owners", err, hits)
	}
	if hits, err := db.search(ctx, 1002, "1001"); err != nil || len(hits) != 0 {
		t.Fatal("search matched another tenant", err, hits)
	}
	if err := db.removeMemory(ctx, 1001, mem.ID); !errors.Is(err, errMissing) {
		t.Fatal("cross-owner memory delete", err)
	}
	if err := db.removeMemory(ctx, 1002, mem.ID); err != nil {
		t.Fatal("memory delete", err)
	}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"synthetic"},"done":true}`)
	}))
	defer model.Close()
	s := testServer(t, db, model.URL)
	s.auth.sessions = db
	api := s.routes()
	a, b := signIn(s, 2001), signIn(s, 2002)
	first := request(api, "POST", "/v1/chat", `{"message":"A-private"}`, a)
	var response struct {
		ID string `json:"conversation_id"`
	}
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &response) != nil || !validID.MatchString(response.ID) {
		t.Fatal(first.Code, first.Body)
	}
	path := "/v1/conversations/" + response.ID
	more := `{"message":"second","conversation_id":"` + response.ID + `"}`
	for _, op := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", path, "", 404}, {"DELETE", path, "", 404}, {"POST", "/v1/chat", more, 404}, {"GET", "/v1/conversations", "", 200},
	} {
		res := request(api, op.method, op.path, op.body, b)
		if res.Code != op.want || strings.Contains(res.Body.String(), response.ID) || strings.Contains(res.Body.String(), "A-private") {
			t.Fatal("cross-user access", op, res.Body)
		}
	}
	if res := request(api, "POST", "/v1/chat", more, a); res.Code != 200 {
		t.Fatal(res.Body)
	}
	resList := request(api, "GET", "/v1/conversations", "", a)
	if resList.Code != 200 || !strings.Contains(resList.Body.String(), `"title":"A-private"`) || strings.Contains(resList.Body.String(), "synthetic") || strings.Contains(resList.Body.String(), "second") {
		t.Fatal("unexpected list preview")
	}
	if res := request(api, "GET", path+"?before=2", "", a); res.Code != 200 || !strings.Contains(res.Body.String(), "A-private") || strings.Contains(res.Body.String(), "second") {
		t.Fatal("bad pagination", res.Body)
	}
	if res := request(api, "DELETE", path, "", a); res.Code != 204 {
		t.Fatal(res.Code)
	}
	if os.Getenv("WEBCHAT_TEST_QWEN") == "1" {
		s.model = ollama{client(90 * time.Second), "qwen3.6:35b", "http://127.0.0.1:11434"}
		res := request(api, "POST", "/v1/chat", `{"message":"Reply only with the number 7."}`, b)
		if res.Code != 200 || !strings.Contains(res.Body.String(), `"answer":"7`) {
			t.Fatal("synthetic local inference failed", res.Code)
		}
		traces, err := recent(s.journal.dir, res.Header().Get("X-Trace-Id"))
		if err != nil || len(traces) != 1 || len(traces[0].Spans) != 6 {
			t.Fatal("missing local inference trace", err)
		}
		t.Logf("local Qwen + PostgreSQL: %d stages, %d ms total", len(traces[0].Spans), traces[0].Duration/1000)
	}
}
