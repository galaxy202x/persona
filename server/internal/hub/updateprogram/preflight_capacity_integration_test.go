package updateprogram_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hub/updateprogram/upgradetest"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/upgrade"
)

// Exceed the test server's capacity on paper without opening all those connections.
func TestPreflightConnectionWarningDoesNotBlock(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires disposable PostgreSQL")
	}
	dsn, _ := upgradetest.Database(t, base, db.HubSet)
	hub, err := db.Attach(t.Context(), dsn, db.HubSet, db.WithMaxConns(1<<20))
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	var log strings.Builder
	result := updateprogram.CandidatePreflight(t.Context(), &update.Published{Manifest: &update.Manifest{}}, "",
		updateprogram.PreflightDeps{
			Config:    &updateprogram.DatabaseConfig{Dir: t.TempDir(), DatabaseURL: dsn, AssistantExternal: true},
			ActiveHub: hub,
			Topology:  func(context.Context, upgrade.CutoverPlan, bool) string { return "" },
			Logf:      func(format string, args ...any) { fmt.Fprintf(&log, format, args...) },
		})
	if result.Problem() != "" || len(result.Checks()) != 0 {
		t.Fatalf("advisory changed preflight: %q, %+v", result.Problem(), result.Checks())
	}
	if !strings.Contains(log.String(), "max_connections=") || strings.Contains(log.String(), dsn) {
		t.Fatal("expected a connection warning without a database address")
	}
}
