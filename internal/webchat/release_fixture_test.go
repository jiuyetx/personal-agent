package webchat

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// Exercised only by deploy/check-webchat-release.sh against its temporary DB.
func TestReleaseHistoryFixture(t *testing.T) {
	dsn := os.Getenv("WEBCHAT_RELEASE_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated release fixture only")
	}
	ctx := context.Background()
	if reader, err := newInterestReader(""); err != nil || reader != nil {
		t.Fatal("interest is not disabled by default")
	}
	db, err := openStore(ctx, dsn, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer db.db.Close()
	const owner int64 = 98201
	const conv = "00000000000000000000000000098201"
	const marker = "synthetic_interest_release_history"
	if os.Getenv("WEBCHAT_RELEASE_SEED") != "" {
		err = db.appendTurn(ctx, owner, conv, turn{Revision: 1, Automatic: true, InterestBrief: true, Question: "个人兴趣简报 · 01-01 08:00", Answer: marker})
		if err != nil {
			t.Fatal(err)
		}
		grant := interestGrant{Owner: owner}
		row, err := db.createScheduledPayload(ctx, owner, interestBriefKind, "0 8 * * *", conv,
			schedPayload{Text: "个人兴趣简报", Interest: &grant}, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.scheduledUpdate(ctx, owner, row.ID, "pause"); err != nil {
			t.Fatal(err)
		}
	}
	h, err := db.history(ctx, owner, conv, 0)
	if err != nil || len(h) != 1 || h[0].Answer != marker {
		t.Fatalf("encrypted history lost: %v", err)
	}
	hits, err := db.search(context.WithValue(ctx, interestModelSearchKey{}, true), owner, marker)
	if err != nil || len(hits) != 0 {
		t.Fatal("protected history reachable from tool", err)
	}
	rows, err := db.scheduledList(ctx, owner, 10)
	if err != nil {
		t.Fatal(err)
	}
	paused := 0
	for _, row := range rows {
		if strings.EqualFold(row.Kind, interestBriefKind) {
			if row.Status != "paused" {
				t.Fatal("interest task unexpectedly changed state")
			}
			paused++
		}
	}
	if paused != 1 {
		t.Fatal("paused interest task missing")
	}
}
