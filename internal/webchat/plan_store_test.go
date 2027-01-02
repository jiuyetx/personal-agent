package webchat

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestPlanStoreValidationAndBinding(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	conv := strings.Repeat("a", 32)

	aad := planBinding(42, conv)
	want := "webchat/plan/v1/42/" + conv
	if string(aad) != want {
		t.Fatalf("planBinding = %q, want %q", aad, want)
	}

	plan := chatPlan{
		OwnerID:         42,
		ConversationID:  conv,
		Status:          planStatusAwaitingClarification,
		SourceRevision:  5,
		TaintedUntilRev: taintWatermarkForRev(5),
		Payload: chatPlanPayload{
			Goal: "安排周末行程",
			Steps: []chatPlanStep{
				{Title: "检查日历空闲", ToolFamily: "calendar"},
				{Title: "查询天气与建议", ToolFamily: "openworld"},
			},
			ClarifyOptions: []planClarifyOption{
				{ChoiceID: "opt-1", Label: "偏安静室内", Params: map[string]string{"style": "indoor"}},
			},
		},
	}
	if err := plan.normalize(now); err != nil {
		t.Fatalf("normalize valid plan: %v", err)
	}
	if plan.Payload.CurrentStep != 1 {
		t.Fatalf("CurrentStep = %d, want 1", plan.Payload.CurrentStep)
	}
	if plan.ExpiresAt != now.Add(planTTL) {
		t.Fatalf("ExpiresAt = %v, want %v", plan.ExpiresAt, now.Add(planTTL))
	}
	if !plan.canResumeClarification(5, now.Add(29*time.Minute)) {
		t.Fatal("expected clarification to be resumable before expiry")
	}
	if plan.canResumeClarification(6, now.Add(time.Minute)) {
		t.Fatal("expected source_revision mismatch to reject resume")
	}
	if plan.canResumeClarification(5, now.Add(30*time.Minute)) {
		t.Fatal("expected expired plan to reject resume")
	}
	opt, ok := plan.clarifyOption("opt-1")
	if !ok || opt.Params["style"] != "indoor" {
		t.Fatalf("clarifyOption mismatch: %+v, ok=%v", opt, ok)
	}
	if !plan.isTainted(5) || !plan.isTainted(8) || plan.isTainted(9) {
		t.Fatalf("taint decay window broken: until=%d", plan.TaintedUntilRev)
	}

	// Active plan with <2 or >6 steps must fail validation.
	tooFew := plan
	tooFew.Payload.Steps = []chatPlanStep{{Title: "only one"}}
	if err := tooFew.normalize(now); err == nil {
		t.Fatal("expected error for active plan with <2 steps")
	}
	tooMany := plan
	tooMany.Payload.Steps = make([]chatPlanStep, 7)
	if err := tooMany.normalize(now); err == nil {
		t.Fatal("expected error for active plan with >6 steps")
	}
	badStatus := plan
	badStatus.Status = "unknown"
	if err := badStatus.normalize(now); err == nil {
		t.Fatal("expected error for invalid status")
	}
}

func TestPlanStoreAEADDomainSeparation(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	s := &store{aead: aead}
	conv := strings.Repeat("b", 32)
	payload := chatPlanPayload{Goal: "secret weekend plan"}
	sealed, err := s.sealJSON(planBinding(7, conv), payload)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("secret weekend plan")) {
		t.Fatal("plan payload stored in plaintext")
	}
	var got chatPlanPayload
	if err := s.openJSON(planBinding(7, conv), sealed, &got); err != nil {
		t.Fatalf("openJSON with matching binding: %v", err)
	}
	if got.Goal != payload.Goal {
		t.Fatalf("got %q, want %q", got.Goal, payload.Goal)
	}
	if err := s.openJSON(planBinding(8, conv), sealed, &got); err == nil {
		t.Fatal("cross-owner AAD must fail decryption")
	}
	if err := s.openJSON(contextBinding(7, conv), sealed, &got); err == nil {
		t.Fatal("cross-domain AAD must fail decryption")
	}
}

func TestPlanStoreMigrationSQLGuard(t *testing.T) {
	raw, err := migrationFiles.ReadFile("migrations/021_chat_plans.sql")
	if err != nil {
		t.Fatal(err)
	}
	sql := string(raw)
	if migrationTransactionControl.MatchString(sql) {
		t.Fatal("021_chat_plans.sql contains forbidden explicit transaction control")
	}
	for _, needle := range []string{
		"pa_webchat",
		"ENABLE ROW LEVEL SECURITY",
		"FORCE ROW LEVEL SECURITY",
		"CREATE POLICY tenant ON webchat.chat_plans",
		"tainted_until_rev bigint NOT NULL DEFAULT 0",
		"source_revision",
		"expires_at",
	} {
		if !strings.Contains(sql, needle) {
			t.Fatalf("021_chat_plans.sql missing required clause %q", needle)
		}
	}
}

func TestPlanStorePostgresRoundTripAndRLS(t *testing.T) {
	dir := os.Getenv("WEBCHAT_TEST_SOCKET")
	if dir == "" {
		t.Skip("set WEBCHAT_TEST_SOCKET (via deploy/check-webchat.sh) to run isolated Postgres plan store test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	dsn := "host=" + dir + " port=55179 sslmode=disable "
	admin, err := pgx.Connect(ctx, dsn+"user=postgres dbname=postgres")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	var roleExists bool
	_ = admin.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname='pa_webchat')").Scan(&roleExists)
	if !roleExists {
		if _, err := admin.Exec(ctx, "CREATE ROLE pa_webchat LOGIN"); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS pa_webchat_plan")
	if _, err := admin.Exec(ctx, "CREATE DATABASE pa_webchat_plan"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS pa_webchat_plan")
		if !roleExists {
			_, _ = admin.Exec(context.Background(), "DROP ROLE IF EXISTS pa_webchat")
		}
	}()

	adminDB, err := pgx.Connect(ctx, dsn+"user=postgres dbname=pa_webchat_plan")
	if err != nil {
		t.Fatal(err)
	}
	defer adminDB.Close(ctx)
	if err := ApplyMigrations(ctx, adminDB); err != nil {
		t.Fatalf("ApplyMigrations: %v", err)
	}
	if err := ApplyMigrations(ctx, adminDB); err != nil {
		t.Fatalf("ApplyMigrations idempotency: %v", err)
	}

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	db, err := openStore(ctx, dsn+"user=pa_webchat dbname=pa_webchat_plan pool_max_conns=2", key)
	if err != nil {
		t.Fatalf("openStore: %v", err)
	}
	defer db.db.Close()

	conv := strings.Repeat("c", 32)
	if err := db.appendTurn(ctx, 101, conv, turn{Revision: 1, Question: "帮我安排周末", Answer: "先确认下你的偏好"}); err != nil {
		t.Fatalf("appendTurn: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	plan := chatPlan{
		OwnerID:         101,
		ConversationID:  conv,
		Status:          planStatusAwaitingClarification,
		SourceRevision:  1,
		TaintedUntilRev: taintWatermarkForRev(1),
		ExpiresAt:       now.Add(planTTL),
		Payload: chatPlanPayload{
			Goal:        "安排周末",
			CurrentStep: 1,
			Steps: []chatPlanStep{
				{Index: 1, Title: "查空闲", Status: planStepDone},
				{Index: 2, Title: "确认偏好", Status: planStepRunning},
			},
			ClarifyOptions: []planClarifyOption{
				{ChoiceID: "c1", Label: "户外", Params: map[string]string{"mode": "outdoor"}},
			},
		},
	}
	if err := db.planSave(ctx, plan); err != nil {
		t.Fatalf("planSave: %v", err)
	}

	loaded, err := db.planLoad(ctx, 101, conv)
	if err != nil {
		t.Fatalf("planLoad: %v", err)
	}
	if loaded.Status != planStatusAwaitingClarification || loaded.SourceRevision != 1 || loaded.TaintedUntilRev != 4 {
		t.Fatalf("unexpected loaded metadata: %+v", loaded)
	}
	if loaded.Payload.Goal != "安排周末" || len(loaded.Payload.Steps) != 2 {
		t.Fatalf("unexpected loaded payload: %+v", loaded.Payload)
	}

	// RLS isolation: another owner cannot read or overwrite owner 101's plan.
	if _, err := db.planLoad(ctx, 202, conv); !errors.Is(err, errMissing) {
		t.Fatalf("cross-owner planLoad = %v, want errMissing", err)
	}

	// Monotonic taint watermark: saving a lower tainted_until_rev must not lower it.
	plan.Status = planStatusActive
	plan.TaintedUntilRev = 0
	if err := db.planSave(ctx, plan); err != nil {
		t.Fatalf("planSave update: %v", err)
	}
	reloaded, err := db.planLoad(ctx, 101, conv)
	if err != nil {
		t.Fatalf("planLoad after update: %v", err)
	}
	if reloaded.TaintedUntilRev != 4 {
		t.Fatalf("tainted_until_rev regressed to %d, want 4", reloaded.TaintedUntilRev)
	}

	// planMarkTaintedTx advances taint on existing row without clobbering payload.
	if err := db.scoped(ctx, 101, func(tx pgx.Tx) error {
		return db.planMarkTaintedTx(ctx, tx, 101, conv, 5, now)
	}); err != nil {
		t.Fatalf("planMarkTaintedTx: %v", err)
	}
	tainted, err := db.planLoad(ctx, 101, conv)
	if err != nil {
		t.Fatalf("planLoad after taint: %v", err)
	}
	if tainted.TaintedUntilRev != 8 || tainted.Payload.Goal != "安排周末" {
		t.Fatalf("planMarkTaintedTx clobbered state: %+v", tainted)
	}

	if err := db.planDelete(ctx, 101, conv); err != nil {
		t.Fatalf("planDelete: %v", err)
	}
	if _, err := db.planLoad(ctx, 101, conv); !errors.Is(err, errMissing) {
		t.Fatalf("planLoad after delete = %v, want errMissing", err)
	}
}
