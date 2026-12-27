package main

import (
	"strings"
	"testing"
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
