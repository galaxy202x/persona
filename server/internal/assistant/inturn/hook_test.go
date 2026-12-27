package inturn

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

type testDevice struct {
	enabled bool
	events  []devicewire.NodeEvent
}

func (d *testDevice) NodeAnnounced(id, capability string) bool {
	return d.enabled && capability == nodeproto.InTurnHook
}
func (d *testDevice) Notify(e devicewire.NodeEvent) { d.events = append(d.events, e) }
func TestSignalOnlyToSupportingNode(t *testing.T) {
	d := new(testDevice)
	var b Book[string]
	b.Signal(d, "machine", "chat", func() bool { return true })
	if len(d.events) != 0 {
		t.Fatal("legacy node received a hook event")
	}
	d.enabled = true
	b.Signal(d, "machine", "chat", func() bool { return true })
	if len(d.events) != 1 || d.events[0].MachineID != "machine" || d.events[0].Event != assistantwire.EventInTurn || string(d.events[0].Params) != `{"session_id":"chat","pending":true}` {
		t.Fatal(d.events)
	}
}

func TestHookClaimExcludesConcurrentToolsAndExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b Book[string]
		var claimed, committed, restored atomic.Int32
		expired := make(chan struct{})
		req := assistantwire.InTurnQuery{SessionID: "chat", Used: 31}
		take := func(_ context.Context, budget int) (string, bool, func(bool)) {
			if budget != MaxInlineToolResultBytes-31 {
				t.Errorf("budget %d", budget)
			}
			claimed.Add(1)
			return "block", false, func(ok bool) {
				if ok {
					committed.Add(1)
				} else {
					restored.Add(1)
					close(expired)
				}
			}
		}
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				if _, err := b.Pull(t.Context(), "machine", req, take); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if claimed.Load() != 1 || b.Begin("chat") || !b.Begin("other") {
			t.Fatal("claim lock not session scoped")
		}
		b.End("other")
		<-expired
		synctest.Wait()
		if restored.Load() != 1 || b.Busy("chat") {
			t.Fatal("unacknowledged reply not released")
		}
		out, err := b.Pull(t.Context(), "machine", req, take)
		if err != nil || out.Block != "block" || out.Receipt == "" {
			t.Fatal(out, err)
		}
		req.Receipt = out.Receipt
		b.Pull(t.Context(), "other", req, take)
		if !b.Busy("chat") {
			t.Fatal("accepted ack from different machine")
		}
		for range 2 {
			b.Pull(t.Context(), "machine", req, take)
		}
		if b.Busy("chat") || committed.Load() != 1 || restored.Load() != 1 {
			t.Fatal("claim settled twice")
		}
	})
}

func TestHookPullCancellation(t *testing.T) {
	var b Book[string]
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	restored := false
	out, err := b.Pull(ctx, "machine", assistantwire.InTurnQuery{SessionID: "chat"}, func(context.Context, int) (string, bool, func(bool)) {
		cancel()
		return "block", false, func(ok bool) { restored = !ok }
	})
	if err == nil || out.Block != "" || !restored || b.Busy("chat") {
		t.Fatal("canceled pull consumed the update")
	}
}

func TestHookOversizedHeadClearsHint(t *testing.T) {
	checkHookHeadBudget(t, MaxInlineToolResultBytes+1, 0, false)
}

func TestHookReceiptLeavesHeadForNextTool(t *testing.T) {
	checkHookHeadBudget(t, MaxInlineToolResultBytes, 1, true)
}

func checkHookHeadBudget(t *testing.T, size, used int, wantMore bool) {
	t.Helper()
	var b Book[string]
	head := strings.Repeat("x", size)
	now := time.Now()
	b.Hold("chat", "first", now, head)
	b.Hold("chat", "second", now, "later")
	req := assistantwire.InTurnQuery{SessionID: "chat", Used: used}
	out, err := b.Pull(t.Context(), "machine", req, func(_ context.Context, budget int) (string, bool, func(bool)) {
		taken := b.TakeFitting("chat", now, nil, func(text string) string { return text }, budget)
		return Merge(taken), b.HasMatching("chat", nil), nil
	})
	if err != nil || out.Block != "" || out.Receipt != "" || out.More != wantMore || b.Busy("chat") {
		t.Fatalf("pull with %d bytes used: %+v, %v", used, out, err)
	}
	if left := b.Take("chat", now); len(left) != 2 || left[0] != head || left[1] != "later" {
		t.Fatal("non-fitting head was removed or overtaken")
	}
}

func TestLatePickupCannotReplaceReceipt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b Book[string]
		q := assistantwire.InTurnQuery{SessionID: "chat"}
		started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var rollback, commit atomic.Int32
		go func() {
			defer close(done)
			out, err := b.Pull(t.Context(), "machine", q, func(ctx context.Context, _ int) (string, bool, func(bool)) {
				close(started)
				<-release // Simulate a dependency that ignores cancellation.
				if ctx.Err() != context.DeadlineExceeded {
					t.Error("pickup did not receive the deadline")
				}
				return "old", false, func(delivered bool) {
					if delivered {
						t.Error("expired pickup was delivered")
					}
					rollback.Add(1)
				}
			})
			if err != context.DeadlineExceeded || out.Receipt != "" || out.Block != "" {
				t.Errorf("late pickup: %+v, %v", out, err)
			}
		}()
		<-started
		b.mu.Lock()
		old := b.flights["chat"]
		b.mu.Unlock()
		<-time.After(claimTimeout)
		synctest.Wait()
		if b.Busy("chat") {
			t.Fatal("blocked pickup kept its slot")
		}
		out, err := b.Pull(t.Context(), "machine", q, func(context.Context, int) (string, bool, func(bool)) {
			return "new", false, func(ok bool) {
				if ok {
					commit.Add(1)
				}
			}
		})
		if err != nil || out.Receipt == "" || out.Block != "new" {
			t.Fatal(out, err)
		}
		close(release)
		<-done
		b.end("chat", old)
		b.End("chat")
		if b.resolve("machine", "chat", out.Receipt, old) || !b.Busy("chat") || rollback.Load() != 1 {
			t.Fatal("late cleanup settled the replacement")
		}
		q.Receipt = out.Receipt
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				if _, err := b.Pull(t.Context(), "machine", q, nil); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if b.Busy("chat") || commit.Load() != 1 {
			t.Fatal("replacement did not settle exactly once")
		}
	})
}

func TestPickupCancellationAndInterruption(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b Book[string]
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			if got := b.Inline(ctx, "chat", func(pickup context.Context) func(bool) string {
				close(started)
				<-release
				return func(current bool) string {
					if current || pickup.Err() != context.Canceled {
						t.Error("canceled inline reservation committed")
					}
					return ""
				}
			}); got != "" {
				t.Error("canceled inline result escaped")
			}
		}()
		<-started
		cancel()
		synctest.Wait()
		if b.Busy("chat") {
			t.Fatal("cancellation did not release the slot")
		}
		close(release)
		<-done
		for _, inline := range []bool{false, true} {
			func() {
				defer func() {
					if recover() != "interrupted" || b.Busy("chat") {
						t.Fatal("interrupted pickup leaked a slot or swallowed the panic")
					}
				}()
				if inline {
					b.Inline(t.Context(), "chat", func(context.Context) func(bool) string { panic("interrupted") })
					return
				}
				b.Pull(t.Context(), "machine", assistantwire.InTurnQuery{SessionID: "chat"}, func(context.Context, int) (string, bool, func(bool)) { panic("interrupted") })
			}()
		}
	})
}

func TestReceiptGetsFullWindowAfterPickup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b Book[string]
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		q := assistantwire.InTurnQuery{SessionID: "chat"}
		out, err := b.Pull(ctx, "machine", q, func(context.Context, int) (string, bool, func(bool)) {
			<-time.After(claimTimeout - time.Second)
			return "update", false, nil
		})
		cancel()
		<-time.After(claimTimeout - time.Nanosecond)
		synctest.Wait()
		if err != nil || out.Receipt == "" || !b.Busy("chat") {
			t.Fatal("pickup expiry shortened the receipt window")
		}
		<-time.After(time.Nanosecond)
		synctest.Wait()
		if b.Busy("chat") {
			t.Fatal("receipt without a settlement callback kept the slot")
		}
	})
}

func TestManualExclusionAlsoExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b Book[string]
		if !b.Begin("chat") || b.Begin("chat") {
			t.Fatal("manual exclusion was not exclusive")
		}
		<-time.After(claimTimeout)
		synctest.Wait()
		if b.Busy("chat") {
			t.Fatal("abandoned exclusion leaked")
		}
	})
}
