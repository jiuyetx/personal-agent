package webchat

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/oauth2"
)

func TestProactiveStorePostgres(t *testing.T) {
	socket := os.Getenv("WEBCHAT_TEST_SOCKET")
	if socket == "" {
		t.Skip("run deploy/check-webchat.sh to provision disposable PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	dsn := "host=" + socket + " port=55179 sslmode=disable "
	admin, err := pgx.Connect(ctx, dsn+"user=postgres dbname=postgres")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	var roleExists bool
	if err := admin.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname='pa_webchat')").Scan(&roleExists); err != nil {
		t.Fatal(err)
	}
	if !roleExists {
		if _, err := admin.Exec(ctx, "CREATE ROLE pa_webchat LOGIN"); err != nil {
			t.Fatal(err)
		}
		defer admin.Exec(context.Background(), "DROP ROLE pa_webchat")
	}
	name := "pa_webchat_proactive" + randomID()[:8]
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(context.Background(), "DROP DATABASE "+name)
	adminDB, err := pgx.Connect(ctx, dsn+"user=postgres dbname="+name)
	if err != nil {
		t.Fatal(err)
	}
	defer adminDB.Close(context.Background())
	for i := 0; i < 2; i++ {
		if err := ApplyMigrations(ctx, adminDB); err != nil {
			t.Fatalf("migrations pass %d: %v", i+1, err)
		}
	}
	t.Run("MigrationRejectsPlainOwner", func(t *testing.T) {
		if _, err := adminDB.Exec(t.Context(), "CREATE ROLE pa_proactive_migration_test NOLOGIN"); err != nil {
			t.Fatal(err)
		}
		defer adminDB.Exec(context.Background(), "DROP ROLE pa_proactive_migration_test")
		sql, err := migrationFiles.ReadFile("migrations/023_proactive_events.sql")
		if err != nil {
			t.Fatal(err)
		}
		err = pgx.BeginFunc(t.Context(), adminDB, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), "SET LOCAL ROLE pa_proactive_migration_test"); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), string(sql))
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "requires an owner with row security bypass") {
			t.Fatalf("unexpected plain owner migration result: %v", err)
		}
	})
	db, err := openStore(ctx, dsn+"user=pa_webchat pool_max_conns=8 dbname="+name, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer db.db.Close()

	newGrant := func(t *testing.T, owner int64, accountID string) grantRecord {
		t.Helper()
		grant := grantRecord{
			Account: linkedAccount{ID: accountID, Kind: "gmail"},
			Token:   &oauth2.Token{AccessToken: "fixture"},
			Epoch:   randomID(),
		}
		if err := db.saveConnection(t.Context(), owner, grant); err != nil {
			t.Fatal(err)
		}
		return grant
	}
	enqueue := func(t *testing.T, owner int64, grant grantRecord, key string, want bool) {
		t.Helper()
		created, err := db.enqueueProactive(t.Context(), owner, grant.Account.ID, grant.Epoch,
			proactivePriorityMail, key, proactivePayload{MailID: key})
		if err != nil || created != want {
			t.Fatalf("enqueue %q: created=%v err=%v, want %v", key, created, err, want)
		}
	}
	denyUpdate := func(t *testing.T, owner int64, sql string, args ...any) {
		t.Helper()
		err := db.scoped(t.Context(), owner, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), sql, args...)
			return err
		})
		var denied *pgconn.PgError
		if !errors.As(err, &denied) || denied.Code != "42501" || denied.Message != "invalid proactive event transition" {
			t.Fatalf("expected transition denial, got %v", err)
		}
	}

	t.Run("DedupeAndRevocation", func(t *testing.T) {
		const owner = 9171
		grant := newGrant(t, owner, randomID())
		enqueue(t, owner, grant, "fixture-mail-1", true)
		enqueue(t, owner, grant, "fixture-mail-1", false)
		first, err := db.claimProactive(t.Context(), 1, []int64{owner})
		if err != nil || len(first) != 1 || first[0].OwnerID != owner {
			t.Fatalf("claim: %v %v", first, err)
		}
		claim := first[0]
		event, err := db.loadProactiveClaim(t.Context(), claim)
		if err != nil || event.AccountID != grant.Account.ID || event.Kind != proactivePriorityMail ||
			event.Payload.MailID != "fixture-mail-1" || event.Payload.GrantEpoch != grant.Epoch {
			t.Fatalf("load: %+v %v", event, err)
		}
		wrongOwner := claim
		wrongOwner.OwnerID++
		if _, err := db.loadProactiveClaim(t.Context(), wrongOwner); !errors.Is(err, errConflict) {
			t.Fatalf("cross-owner claim load: %v", err)
		}
		if err := db.scoped(t.Context(), owner, func(tx pgx.Tx) error {
			return db.finishProactiveTx(t.Context(), tx, claim, true)
		}); err != nil {
			t.Fatal(err)
		}
		enqueue(t, owner, grant, "fixture-mail-1", false)
		denyUpdate(t, owner, `UPDATE webchat.proactive_events SET status='pending'
			WHERE owner_id=$1 AND id=$2`, owner, claim.ID)
		denyUpdate(t, owner, `UPDATE webchat.proactive_events
			SET status='claimed',claimed_until=statement_timestamp()+interval '2 minutes'
			WHERE owner_id=$1 AND id=$2`, owner, claim.ID)
		enqueue(t, owner, grant, "fixture-mail-2", true)
		denyUpdate(t, owner, `UPDATE webchat.proactive_events SET status='completed'
			WHERE owner_id=$1 AND status='pending'`, owner)
		second, err := db.claimProactive(t.Context(), 1, []int64{owner})
		if err != nil || len(second) != 1 {
			t.Fatalf("second claim: %v %v", second, err)
		}
		enqueue(t, owner, grant, "fixture-mail-3", true)
		action := func(source string) string {
			t.Helper()
			id := randomID()
			sealed, err := db.actionSeal(owner, id, actionPayload{Account: grant.Account.ID})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.actionCreateTainted(t.Context(), owner, id, "gmail_reply", "fixture", source, sealed, true); err != nil {
				t.Fatal(err)
			}
			return id
		}
		pending := action(proactiveActionPrefix + claim.ID)
		unrelated := action("chat")
		executing := action(proactiveActionPrefix + second[0].ID)
		if err := db.actionTransition(t.Context(), owner, executing, "pending", "executing", nil); err != nil {
			t.Fatal(err)
		}
		rollback := errors.New("fixture rollback")
		for _, shouldRollback := range []bool{true, false} {
			err := db.scoped(t.Context(), owner, func(tx pgx.Tx) error {
				if err := db.revokeProactiveTx(t.Context(), tx, owner, grant.Account.ID); err != nil {
					return err
				}
				if shouldRollback {
					return rollback
				}
				return nil
			})
			if shouldRollback {
				if !errors.Is(err, rollback) {
					t.Fatal(err)
				}
				if _, err := db.loadProactiveClaim(t.Context(), second[0]); err != nil {
					t.Fatalf("rollback removed claim: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.loadProactiveClaim(t.Context(), second[0]); !errors.Is(err, errConflict) {
			t.Fatalf("revoked claim still usable: %v", err)
		}
		for id, want := range map[string]string{pending: "cancelled", unrelated: "pending", executing: "executing"} {
			got, _, _, err := db.actionGet(t.Context(), owner, id)
			if err != nil || got.Status != want {
				t.Fatalf("action %s status=%q err=%v, want %q", id, got.Status, err, want)
			}
		}
		enqueue(t, owner, grant, "fixture-mail-3", false)
		newGrant(t, owner, grant.Account.ID)
		if _, err := db.enqueueProactive(t.Context(), owner, grant.Account.ID, grant.Epoch, proactivePriorityMail,
			"stale", proactivePayload{MailID: "stale"}); !errors.Is(err, errConflict) {
			t.Fatalf("old grant could enqueue after rebind: %v", err)
		}
	})

	t.Run("RecoveredLease", func(t *testing.T) {
		const owner = 9175
		grant := newGrant(t, owner, randomID())
		enqueue(t, owner, grant, "recoverable", true)
		first, err := db.claimProactive(t.Context(), 1, []int64{owner})
		if err != nil || len(first) != 1 || first[0].OwnerID != owner {
			t.Fatalf("first: %v %v", first, err)
		}
		if _, err := adminDB.Exec(t.Context(), `UPDATE webchat.proactive_events SET claimed_until=statement_timestamp()-interval '1 second'
			WHERE owner_id=$1 AND id=$2`, owner, first[0].ID); err != nil {
			t.Fatal(err)
		}
		second, err := db.claimProactive(t.Context(), 1, []int64{owner})
		if err != nil || len(second) != 1 || second[0].ID != first[0].ID ||
			!second[0].ClaimedUntil.After(first[0].ClaimedUntil) {
			t.Fatalf("recovered: %v %v (first %v)", second, err, first)
		}
		if err := db.scoped(t.Context(), owner, func(tx pgx.Tx) error {
			return db.finishProactiveTx(t.Context(), tx, first[0], true)
		}); !errors.Is(err, errConflict) {
			t.Fatalf("expired lease was accepted: %v", err)
		}
		var attempts int
		if err := adminDB.QueryRow(t.Context(), "SELECT attempts FROM webchat.proactive_daily_budget WHERE owner_id=$1", owner).Scan(&attempts); err != nil || attempts != 2 {
			t.Fatalf("lease recovery counted %d attempts: %v", attempts, err)
		}
	})

	for i, change := range []string{"Reauthorize", "Disconnect"} {
		t.Run(change, func(t *testing.T) {
			owner := int64(9181 + i)
			grant := newGrant(t, owner, randomID())
			enqueue(t, owner, grant, "claimed", true)
			claims, err := db.claimProactive(t.Context(), 1, []int64{owner})
			if err != nil || len(claims) != 1 || claims[0].OwnerID != owner {
				t.Fatalf("claim: %v %v", claims, err)
			}
			enqueue(t, owner, grant, "pending", true)
			actionID := randomID()
			sealed, err := db.actionSeal(owner, actionID, actionPayload{Account: grant.Account.ID})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.actionCreateTainted(t.Context(), owner, actionID, "gmail_reply", "fixture",
				proactiveActionPrefix+claims[0].ID, sealed, true); err != nil {
				t.Fatal(err)
			}
			currentGrant := func() grantRecord {
				t.Helper()
				rows, err := db.connectionList(t.Context(), owner, grant.Account.ID)
				if err != nil || len(rows) != 1 {
					t.Fatalf("load grant: %d rows, %v", len(rows), err)
				}
				return rows[0]
			}
			stale := currentGrant()
			refresh := stale
			refresh.Token = &oauth2.Token{AccessToken: "refreshed fixture"}
			if err := db.saveConnection(t.Context(), owner, refresh); err != nil {
				t.Fatal(err)
			}
			if err := db.deleteConnection(t.Context(), owner, stale); !errors.Is(err, errConflict) {
				t.Fatalf("stale disconnect: %v", err)
			}
			if _, err := db.loadProactiveClaim(t.Context(), claims[0]); err != nil {
				t.Fatalf("refresh or stale disconnect revoked a live claim: %v", err)
			}
			before, _, _, err := db.actionGet(t.Context(), owner, actionID)
			if err != nil || before.Status != "pending" {
				t.Fatalf("refresh or stale disconnect changed the draft: %q %v", before.Status, err)
			}
			var pending int
			err = adminDB.QueryRow(t.Context(), `SELECT count(*) FROM webchat.proactive_events
				WHERE owner_id=$1 AND account_id=$2 AND status='pending'`, owner, grant.Account.ID).Scan(&pending)
			if err != nil || pending != 1 {
				t.Fatalf("refresh or stale disconnect left %d pending events: %v", pending, err)
			}
			switch change {
			case "Reauthorize":
				replacement := newGrant(t, owner, grant.Account.ID)
				if currentGrant().Epoch != replacement.Epoch {
					t.Fatal("replacement grant did not commit")
				}
			case "Disconnect":
				if err := db.deleteConnection(t.Context(), owner, currentGrant()); err != nil {
					t.Fatal(err)
				}
				rows, err := db.connectionList(t.Context(), owner, grant.Account.ID)
				if err != nil || len(rows) != 0 {
					t.Fatalf("disconnect left %d rows: %v", len(rows), err)
				}
			}
			if _, err := db.loadProactiveClaim(t.Context(), claims[0]); !errors.Is(err, errConflict) {
				t.Fatalf("retired grant still has a live claim: %v", err)
			}
			got, _, _, err := db.actionGet(t.Context(), owner, actionID)
			if err != nil || got.Status != "cancelled" {
				t.Fatalf("associated action status=%q err=%v", got.Status, err)
			}
			var revoked int
			err = adminDB.QueryRow(t.Context(), `SELECT count(*) FROM webchat.proactive_events
				WHERE owner_id=$1 AND account_id=$2 AND status='revoked'`, owner, grant.Account.ID).Scan(&revoked)
			if err != nil || revoked != 2 {
				t.Fatalf("revoked events = %d, %v", revoked, err)
			}
		})
	}

	t.Run("ConcurrentDailyBudgetAndRLS", func(t *testing.T) {
		const owner, other = 9172, 9173
		grant := newGrant(t, owner, randomID())
		otherGrant := newGrant(t, other, grant.Account.ID)
		for i := 0; i < 12; i++ {
			enqueue(t, owner, grant, fmt.Sprint(i), true)
		}
		enqueue(t, other, otherGrant, "0", true)

		const workers = 12
		start := make(chan struct{})
		results := make(chan []proactiveClaim, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Go(func() {
				<-start
				claims, err := db.claimProactive(t.Context(), 2, []int64{owner, other})
				if err != nil {
					t.Errorf("claim: %v", err)
				}
				results <- claims
			})
		}
		close(start)
		wg.Wait()
		close(results)
		count := map[int64]int{}
		seen := map[string]bool{}
		for claims := range results {
			for _, claim := range claims {
				if seen[claim.ID] {
					t.Fatalf("duplicate lease: %+v", claim)
				}
				seen[claim.ID] = true
				count[claim.OwnerID]++
			}
		}
		if count[owner] != 6 || count[other] != 1 || len(count) != 2 {
			t.Fatalf("leases per owner = %v, want six and one", count)
		}
		denyUpdate(t, owner, `UPDATE webchat.proactive_events
			SET status='claimed',claimed_until=statement_timestamp()+interval '2 minutes'
			WHERE owner_id=$1 AND status='pending'`, owner)
		denyUpdate(t, owner, `UPDATE webchat.proactive_events SET claimed_until=claimed_until+interval '2 minutes'
			WHERE owner_id=$1 AND status='claimed'`, owner)
		if err := db.scoped(t.Context(), other, func(tx pgx.Tx) error {
			var events, budgets int
			err := tx.QueryRow(t.Context(), `SELECT
				(SELECT count(*) FROM webchat.proactive_events WHERE owner_id=$1),
				(SELECT count(*) FROM webchat.proactive_daily_budget WHERE owner_id=$1)`, owner).Scan(&events, &budgets)
			if err == nil && (events != 0 || budgets != 0) {
				return fmt.Errorf("other owner can see %d events and %d budgets", events, budgets)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := adminDB.Exec(t.Context(), "UPDATE webchat.proactive_daily_budget SET budget_day=budget_day-1 WHERE owner_id=$1", owner); err != nil {
			t.Fatal(err)
		}
		next, err := db.claimProactive(t.Context(), 1, []int64{owner})
		if err != nil || len(next) != 1 || next[0].OwnerID != owner {
			t.Fatalf("prior-day budget blocked a new lease: %v %v", next, err)
		}
	})
	t.Run("OptedOutRowsAreSkippedBeforeBudget", func(t *testing.T) {
		const disabled, enabled = 9187, 9188
		disabledGrant := newGrant(t, disabled, randomID())
		enabledGrant := newGrant(t, enabled, randomID())
		enqueue(t, disabled, disabledGrant, "expired", true)
		old, err := db.claimProactive(t.Context(), 1, []int64{disabled})
		if err != nil || len(old) != 1 {
			t.Fatalf("create expired lease fixture: %v %v", old, err)
		}
		var expired time.Time
		err = adminDB.QueryRow(t.Context(), `UPDATE webchat.proactive_events SET claimed_until=statement_timestamp()-interval '1 second'
			WHERE owner_id=$1 AND id=$2 RETURNING claimed_until`, disabled, old[0].ID).Scan(&expired)
		if err != nil {
			t.Fatal(err)
		}
		enqueue(t, disabled, disabledGrant, "pending", true)
		enqueue(t, enabled, enabledGrant, "later", true)
		claims, err := db.claimProactive(t.Context(), 1, []int64{enabled})
		if err != nil || len(claims) != 1 || claims[0].OwnerID != enabled {
			t.Fatalf("filter did not find later enabled event: %v %v", claims, err)
		}
		var pending, attempts int
		var lease time.Time
		err = adminDB.QueryRow(t.Context(), `SELECT
			(SELECT count(*) FROM webchat.proactive_events WHERE owner_id=$1 AND status='pending'),
			(SELECT attempts FROM webchat.proactive_daily_budget WHERE owner_id=$1),
			(SELECT claimed_until FROM webchat.proactive_events WHERE owner_id=$1 AND id=$2 AND status='claimed')`,
			disabled, old[0].ID).Scan(&pending, &attempts, &lease)
		if err != nil || pending != 1 || attempts != 1 || !lease.Equal(expired) {
			t.Fatalf("disabled owner changed: pending %d attempts %d lease %v, err %v", pending, attempts, lease, err)
		}
	})

	t.Run("PendingActionAdmissionIsShared", func(t *testing.T) {
		const owner = 9189
		insert := func(ctx context.Context, tx pgx.Tx, target int64) error {
			_, err := tx.Exec(ctx, `INSERT INTO webchat.actions
				(owner_id,id,kind,status,summary,payload) VALUES($1,$2,'gmail_reply','pending','fixture',$3)`,
				target, randomID(), []byte("fixture"))
			return err
		}
		for i := 1; i < actionPendingLimit; i++ {
			if err := db.scoped(t.Context(), owner, func(tx pgx.Tx) error { return insert(t.Context(), tx, owner) }); err != nil {
				t.Fatal(err)
			}
		}
		start := make(chan struct{})
		ready := make(chan struct{}, 2)
		results := make(chan error, 2)
		for i := 0; i < 2; i++ {
			go func() {
				results <- db.scoped(t.Context(), owner, func(tx pgx.Tx) error {
					var count int
					err := tx.QueryRow(t.Context(), "SELECT count(*) FROM webchat.actions WHERE owner_id=$1 AND status='pending'", owner).Scan(&count)
					ready <- struct{}{}
					<-start
					if err != nil || count != actionPendingLimit-1 {
						return fmt.Errorf("pre-admission count %d: %v", count, err)
					}
					return insert(t.Context(), tx, owner)
				})
			}()
		}
		<-ready
		<-ready
		close(start)
		var admitted, denied int
		for i := 0; i < 2; i++ {
			err := <-results
			var limit *pgconn.PgError
			switch {
			case err == nil:
				admitted++
			case errors.As(err, &limit) && limit.Code == "23514" && limit.Message == "pending action limit reached":
				denied++
			default:
				t.Fatalf("unexpected admission error: %v", err)
			}
		}
		if admitted != 1 || denied != 1 {
			t.Fatalf("concurrent admissions: %d allowed, %d rejected", admitted, denied)
		}
		for _, target := range []int64{owner, owner + 1} {
			err := db.scoped(t.Context(), owner+2, func(tx pgx.Tx) error {
				return insert(t.Context(), tx, target)
			})
			var denied *pgconn.PgError
			if !errors.As(err, &denied) || denied.Code != "42501" || denied.Message != "action owner scope mismatch" {
				t.Fatalf("cross-owner insert returned %v", err)
			}
		}
		err := pgx.BeginFunc(t.Context(), db.db, func(tx pgx.Tx) error {
			return insert(t.Context(), tx, owner)
		})
		var unscoped *pgconn.PgError
		if !errors.As(err, &unscoped) || unscoped.Code != "42501" || unscoped.Message != "action owner scope mismatch" {
			t.Fatalf("unscoped insert returned %v", err)
		}
	})
}
