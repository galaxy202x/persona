package undelivered

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestKeepUndeliveredUsesPoolSendUnderSaturatedManagerForeground verifies pool isolation.
// saveUndeliveredLocked and LoadLocked stay on PoolSend even when Manager PoolForeground and
// PoolBackground are 100% saturated by blocked queries.
func TestKeepUndeliveredUsesPoolSendUnderSaturatedManagerForeground(t *testing.T) {
	pgBase := os.Getenv(dbtest.Env)
	if pgBase == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	dsn, cleanup, err := dbtest.Own(t.Context(), pgBase)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	store, err := db.Open(
		t.Context(),
		dsn,
		db.ManagerSet,
		db.WithPoolRole(db.PoolForeground),
		db.WithMaxConns(2),
		db.WithRolePool(db.PoolBackground, 2),
		db.WithRolePool(db.PoolSend, 4),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Lock todos from an external PG transaction so 2 foreground + 2 background ListTodos calls
	// 100% occupy Manager PoolForeground (2/2) and PoolBackground (2/2) without locking settings.
	lockPool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer lockPool.Close()
	lockTx, err := lockPool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockTx.Rollback(context.Background()) }()
	if _, err := lockTx.Exec(t.Context(), `LOCK TABLE todos IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatalf("lock todos: %v", err)
	}

	satCtx, cancelSat := context.WithCancel(t.Context())
	defer cancelSat()
	var satWG sync.WaitGroup
	for _, qctx := range []context.Context{satCtx, satCtx, db.Background(satCtx), db.Background(satCtx)} {
		satWG.Add(1)
		go func(c context.Context) {
			defer satWG.Done()
			_, _ = store.ListTodos(c)
		}(qctx)
	}
	lockCtx, stopPoll := context.WithTimeout(t.Context(), 5*time.Second)
	defer stopPoll()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for {
		var waiting int
		if err := lockPool.QueryRow(lockCtx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND state = 'active'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting >= 4 {
			break
		}
		select {
		case <-lockCtx.Done():
			t.Fatalf("pool did not saturate, waiting connections: %d", waiting)
		case <-poll.C:
		}
	}

	// Confirm Manager PoolForeground is genuinely exhausted right now (even on unlocked settings table).
	probeCtx, probeCancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	var probeVal map[string]any
	_, probeErr := store.Setting(probeCtx, undeliveredKey, &probeVal)
	probeCancel()
	if probeErr == nil {
		t.Fatal("expected Manager PoolForeground to be 100% saturated")
	}

	c, h := newBook(t)
	h.SetStore(store)

	// Keep 5 consecutive undelivered messages while PoolForeground is 100% saturated:
	// LoadLocked + saveUndeliveredLocked must run on PoolSend well under 3s.
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("kept-msg-%d", i)
		start := time.Now()
		got, err := c.KeepUndelivered(db.Send(t.Context()), assistantwire.KeepUndeliveredParams{
			MachineID: "box-1",
			SessionID: "conv-1",
			Params:    map[string]any{"client_msg_id": id, "text": fmt.Sprintf("queued under saturation #%d", i)},
			Human:     true,
			Code:      assistantwire.CodeConversationBusy,
		})
		elapsed := time.Since(start)
		t.Logf("KeepUndelivered #%d under 100%% saturated Manager PoolForeground: elapsed=%s", i, elapsed)
		if err != nil {
			t.Fatalf("KeepUndelivered #%d failed: %v", i, err)
		}
		if got.ID != id {
			t.Fatalf("KeepUndelivered #%d id=%q, want %q", i, got.ID, id)
		}
		if elapsed >= 3*time.Second {
			t.Fatalf("KeepUndelivered #%d took %s (>= 3s)", i, elapsed)
		}
	}

	// Verify KeepsBehind, WakeFor, and undeliveredDropMachine also stay fast on PoolSend.
	start := time.Now()
	if !c.KeepsBehind(db.Send(t.Context()), assistantwire.SendParams{
		MachineID: "box-1",
		SessionID: "conv-1",
		Params:    map[string]any{"client_msg_id": "newer-msg", "text": "behind"},
		Human:     true,
	}) {
		t.Fatal("expected KeepsBehind to return true when older kept messages wait")
	}
	c.WakeFor("box-1", "conv-1")
	if _, dropped := c.undeliveredDropMachine("conv-1", "kept-msg-1"); !dropped {
		t.Fatal("expected undeliveredDropMachine to drop kept-msg-1")
	}
	if elapsed := time.Since(start); elapsed >= 3*time.Second {
		t.Fatalf("KeepsBehind + WakeFor + drop took %s (>= 3s)", elapsed)
	}

	cancelSat()
	_ = lockTx.Rollback(t.Context())
	satWG.Wait()
}
