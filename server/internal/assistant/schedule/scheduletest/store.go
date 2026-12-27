package scheduletest

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Store opens the run's test database and clears the named settings; without a database the test skips.
func Store(t *testing.T, keys ...string) *db.DB {
	t.Helper()
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set (scripts/test/test-server.sh runs this on the hub machine)")
	}
	database, err := db.Open(context.Background(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	for _, k := range keys {
		if err := database.PutSetting(context.Background(), k, nil); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

// Writer makes store the manager writer, superseding the lease before it.
func Writer(t *testing.T, store *db.DB) *db.ManagerWriterLease {
	t.Helper()
	lease, err := store.TakeoverManagerWriterLease(t.Context(), "schedule-test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	store.SetWriterLease(lease)
	t.Cleanup(func() {
		if err := store.ReleaseManagerWriterLease(context.Background(), lease); err != nil {
			t.Error(err)
		}
	})
	return lease
}
