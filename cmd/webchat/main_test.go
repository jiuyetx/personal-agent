package main

import (
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMigrateRejectsInvalidTarget(t *testing.T) {
	for _, args := range [][]string{
		{"--db", "postgres"}, {"--db", "pa_webchat", "--socket", "localhost"},
		{"--db", "pa_webchat", "--port", "0"}, {"--db", "pa_webchat", "--port", "65536"},
	} {
		if err := migrate(t.Context(), args); err == nil || !strings.Contains(err.Error(), "usage:") {
			t.Fatalf("expected invalid target for %v, got %v", args, err)
		}
	}
}

func TestMigrateRefusesLiveRuntimeConnection(t *testing.T) {
	socket := os.Getenv("WEBCHAT_RELEASE_TEST_SOCKET")
	if socket == "" {
		t.Skip("isolated release fixture only")
	}
	conn, err := pgx.Connect(t.Context(), "host="+socket+" port=55182 user=pa_webchat dbname=pa_webchat_test sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	err = migrate(t.Context(), []string{"--db", "pa_webchat_test", "--socket", socket, "--port", "55182"})
	if err == nil || !strings.Contains(err.Error(), "runtime connections remain") {
		t.Fatalf("migration accepted a live runtime connection: %v", err)
	}
}
