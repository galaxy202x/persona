package db

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHubSendPoolLimitFromEnv(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want int32
	}{
		{name: "default", env: "", want: 4},
		{name: "custom", env: "6", want: 6},
		{name: "clamped", env: "99", want: 16},
		{name: "non-positive fallback", env: "0", want: 4},
		{name: "invalid fallback", env: "bad", want: 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PERSONA_HUB_DB_SEND_CONNS", tc.env)
			if got := HubSendPoolLimitFromEnv(); got != tc.want {
				t.Fatalf("HubSendPoolLimitFromEnv() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestBeginClientOpAtomicAndNoOrphanOnCancel(t *testing.T) {
	d, err := Open(t.Context(), freshDatabase(t), HubSet, WithRolePool(PoolSend, 4))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Pre-canceled context must never insert an orphan pending row.
	const canceledID = "10000000-0000-0000-0000-000000000001"
	canceledCtx, cancel := context.WithCancel(Send(t.Context()))
	cancel()
	if _, _, err := d.BeginClientOp(canceledCtx, ClientOp{
		ID: canceledID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-cancel",
	}); err == nil {
		t.Fatal("BeginClientOp succeeded on canceled context")
	}
	stored, err := d.ClientOp(Send(t.Context()), canceledID)
	if err != nil {
		t.Fatalf("ClientOp after cancel: %v", err)
	}
	if stored != nil {
		t.Fatalf("canceled BeginClientOp left orphan row: %+v", stored)
	}

	// Concurrent 16-goroutine BeginClientOp race: strictly 1 claimer, every caller observes the row.
	const raceID = "10000000-0000-0000-0000-000000000002"
	const workers = 16
	start := make(chan struct{})
	var claimedCount atomic.Int32
	var errs atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			<-start
			got, claimed, err := d.BeginClientOp(Send(t.Context()), ClientOp{
				ID: raceID, DeviceID: "dev-1", Kind: "message",
				Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-race",
			})
			if err != nil || got == nil || got.ID != raceID {
				errs.Add(1)
				return
			}
			if claimed {
				claimedCount.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if errs.Load() != 0 {
		t.Fatalf("concurrent BeginClientOp errors = %d, want 0", errs.Load())
	}
	if got := claimedCount.Load(); got != 1 {
		t.Fatalf("concurrent BeginClientOp claimers = %d, want 1", got)
	}
}

func TestClaimOrphanClientOpPGClockAndFencingToken(t *testing.T) {
	d, err := Open(t.Context(), freshDatabase(t), HubSet, WithRolePool(PoolSend, 4))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// 1. Fresh (<15s on PG server clock) pending row must NOT be stolen (protects active blue-green peer).
	const freshID = "20000000-0000-0000-0000-000000000001"
	freshOp, claimed, err := d.BeginClientOp(Send(t.Context()), ClientOp{
		ID: freshID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-fresh",
	})
	if err != nil || !claimed {
		t.Fatalf("BeginClientOp fresh = (%+v, %v, %v)", freshOp, claimed, err)
	}
	if _, taken, err := d.ClaimOrphanClientOp(t.Context(), freshID, freshOp.UpdatedAt, 15*time.Second); err != nil || taken {
		t.Fatalf("ClaimOrphanClientOp fresh = (taken=%v, err=%v), want (false, nil)", taken, err)
	}

	// 2. Aged (>15s on PG server clock) orphan with no sent_messages: strictly 1 of 8 concurrent claimers wins
	// and receives a new server-assigned updated_at fencing token that blocks stale Finish/Forget.
	const agedID = "20000000-0000-0000-0000-000000000002"
	if _, claimed, err := d.BeginClientOp(Send(t.Context()), ClientOp{
		ID: agedID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-aged",
	}); err != nil || !claimed {
		t.Fatalf("BeginClientOp aged: claimed=%v err=%v", claimed, err)
	}
	if _, err := d.pool.Exec(Send(t.Context()), `UPDATE client_ops SET updated_at = now() - interval '20 seconds' WHERE id = $1`, agedID); err != nil {
		t.Fatal(err)
	}
	agedOp, err := d.ClientOp(Send(t.Context()), agedID)
	if err != nil || agedOp == nil {
		t.Fatalf("ClientOp aged: %+v, %v", agedOp, err)
	}
	staleFence := agedOp.UpdatedAt
	const workers = 8
	start := make(chan struct{})
	var winners atomic.Int32
	var mu sync.Mutex
	var winnerFence time.Time
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			<-start
			nextFence, ok, err := d.ClaimOrphanClientOp(t.Context(), agedID, staleFence, 15*time.Second)
			if err != nil {
				t.Errorf("ClaimOrphanClientOp error: %v", err)
				return
			}
			if ok {
				winners.Add(1)
				mu.Lock()
				winnerFence = nextFence
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := winners.Load(); got != 1 {
		t.Fatalf("aged orphan takeover winners = %d, want 1", got)
	}
	if winnerFence.IsZero() || winnerFence.Equal(staleFence) {
		t.Fatalf("winner fencing token = %v (stale=%v), want distinct non-zero PG timestamp", winnerFence, staleFence)
	}

	// Stale original executor holding staleFence cannot overwrite or delete the new owner's row.
	if applied, err := d.FinishClientOpFenced(Send(t.Context()), agedID, "failed", json.RawMessage(`{"status":502}`), staleFence); err != nil || applied {
		t.Fatalf("stale FinishClientOpFenced = (%v, %v), want (false, nil)", applied, err)
	}
	if applied, err := d.ForgetClientOpFenced(Send(t.Context()), agedID, staleFence); err != nil || applied {
		t.Fatalf("stale ForgetClientOpFenced = (%v, %v), want (false, nil)", applied, err)
	}
	stillPending, err := d.ClientOp(Send(t.Context()), agedID)
	if err != nil || stillPending == nil || stillPending.State != "pending" {
		t.Fatalf("row after stale Finish/Forget = (%+v, %v), want state=pending intact", stillPending, err)
	}
	// New owner holding winnerFence commits cleanly.
	if applied, err := d.FinishClientOpFenced(Send(t.Context()), agedID, "done", json.RawMessage(`{"status":200,"body":"e30K"}`), winnerFence); err != nil || !applied {
		t.Fatalf("winner FinishClientOpFenced = (%v, %v), want (true, nil)", applied, err)
	}

	// 3. ReopenClientOpFenced returns a fresh fencing token that gates subsequent FinishClientOpFenced.
	const reopenID = "20000000-0000-0000-0000-000000000004"
	opR, claimed, err := d.BeginClientOp(Send(t.Context()), ClientOp{
		ID: reopenID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-reopen",
	})
	if err != nil || !claimed {
		t.Fatalf("BeginClientOp reopen: claimed=%v err=%v", claimed, err)
	}
	if applied, err := d.FinishClientOpFenced(Send(t.Context()), reopenID, "failed", json.RawMessage(`{"status":409,"body":"e30K"}`), opR.UpdatedAt); err != nil || !applied {
		t.Fatalf("FinishClientOpFenced failed = (%v, %v)", applied, err)
	}
	reopenFence, taken, err := d.ReopenClientOpFenced(Send(t.Context()), reopenID, "failed")
	if err != nil || !taken || reopenFence.IsZero() {
		t.Fatalf("ReopenClientOpFenced = (%v, %v, %v), want non-zero fence and taken=true", reopenFence, taken, err)
	}
	if applied, err := d.FinishClientOpFenced(Send(t.Context()), reopenID, "done", json.RawMessage(`{"status":200}`), opR.UpdatedAt); err != nil || applied {
		t.Fatalf("old fence after reopen = (%v, %v), want (false, nil)", applied, err)
	}
	if applied, err := d.FinishClientOpFenced(Send(t.Context()), reopenID, "done", json.RawMessage(`{"status":200}`), reopenFence); err != nil || !applied {
		t.Fatalf("reopen fence finish = (%v, %v), want (true, nil)", applied, err)
	}

	// 4. Blue-green RecoverClientOps compatibility: original executor may still finish a recovered unknown row.
	const recID = "20000000-0000-0000-0000-000000000005"
	opRec, claimed, err := d.BeginClientOp(Send(t.Context()), ClientOp{
		ID: recID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-rec",
	})
	if err != nil || !claimed {
		t.Fatalf("BeginClientOp rec: claimed=%v err=%v", claimed, err)
	}
	if err := d.RecoverClientOps(t.Context()); err != nil {
		t.Fatalf("RecoverClientOps: %v", err)
	}
	if applied, err := d.FinishClientOpFenced(Send(t.Context()), recID, "done", json.RawMessage(`{"status":200}`), opRec.UpdatedAt); err != nil || !applied {
		t.Fatalf("FinishClientOpFenced after RecoverClientOps = (%v, %v), want (true, nil)", applied, err)
	}

	// 5. Aged (>15s) row that already has a sent_messages record must NEVER be taken over.
	const sentID = "20000000-0000-0000-0000-000000000003"
	if _, claimed, err := d.BeginClientOp(Send(t.Context()), ClientOp{
		ID: sentID, DeviceID: "dev-1", Kind: "message",
		Target: json.RawMessage(`{"path":"/send"}`), Digest: "digest-sent",
	}); err != nil || !claimed {
		t.Fatalf("BeginClientOp sent: claimed=%v err=%v", claimed, err)
	}
	if _, err := d.ClaimSend(Send(t.Context()), sentID, "box-1", "asst-1"); err != nil {
		t.Fatalf("ClaimSend: %v", err)
	}
	if _, err := d.pool.Exec(Send(t.Context()), `UPDATE client_ops SET updated_at = now() - interval '20 seconds' WHERE id = $1`, sentID); err != nil {
		t.Fatal(err)
	}
	sentOp, err := d.ClientOp(Send(t.Context()), sentID)
	if err != nil || sentOp == nil {
		t.Fatalf("ClientOp sent: %+v, %v", sentOp, err)
	}
	if _, taken, err := d.ClaimOrphanClientOp(t.Context(), sentID, sentOp.UpdatedAt, 15*time.Second); err != nil || taken {
		t.Fatalf("ClaimOrphanClientOp with sent_messages = (taken=%v, err=%v), want (false, nil)", taken, err)
	}
}

func TestPoolSendIsolatedUnder100PctSaturatedBackgroundAndPrimary(t *testing.T) {
	d, err := Open(
		t.Context(),
		freshDatabase(t),
		HubSet,
		WithMaxConns(2),
		WithRolePool(PoolBackground, 2),
		WithRolePool(PoolControl, 1),
		WithRolePool(PoolSend, 4),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Hold every non-send connection until the send assertions complete.
	satCtx, cancelSat := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelSat()
	for _, ctx := range []context.Context{satCtx, satCtx, Background(satCtx), Background(satCtx), Control(satCtx)} {
		conn, err := d.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
	}

	// Confirm non-send foreground pool is genuinely blocked right now.
	probeCtx, probeCancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	var one int
	probeErr := d.pool.QueryRow(probeCtx, `SELECT 1`).Scan(&one)
	probeCancel()
	if probeErr == nil {
		t.Fatal("expected PoolPrimary to be saturated")
	}

	// Run 10 consecutive full send-path DB transactions on PoolSend; every one must finish well under 3s.
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("30000000-0000-0000-0000-%012d", i)
		start := time.Now()
		sendCtx := Send(t.Context())
		op, claimed, err := d.BeginClientOp(sendCtx, ClientOp{
			ID: id, DeviceID: "dev-1", Kind: "message",
			Target: json.RawMessage(`{"path":"/send"}`), Digest: fmt.Sprintf("d-%d", i),
		})
		if err != nil || !claimed || op == nil {
			t.Fatalf("send #%d BeginClientOp failed: op=%+v claimed=%v err=%v", i, op, claimed, err)
		}
		if st, err := d.ClaimSend(sendCtx, id, "box-1", "asst-1"); err != nil || st != "" {
			t.Fatalf("send #%d ClaimSend = (%q, %v)", i, st, err)
		}
		if err := d.SettleSend(sendCtx, id, "delivered"); err != nil {
			t.Fatalf("send #%d SettleSend: %v", i, err)
		}
		if err := d.FinishClientOp(sendCtx, id, "done", json.RawMessage(`{"status":200,"body":"e30K"}`)); err != nil {
			t.Fatalf("send #%d FinishClientOp: %v", i, err)
		}
		elapsed := time.Since(start)
		t.Logf("PoolSend isolated tx #%d completed in %s", i, elapsed)
		if elapsed >= 3*time.Second {
			t.Fatalf("send #%d took %s (>= 3s) under saturated non-send pools", i, elapsed)
		}
	}
}
