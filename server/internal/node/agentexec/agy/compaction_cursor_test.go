package agy_test

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
)

func makeCheckpoint(key, afterInput string, explicit bool) agytranscript.AgyCheckpoint {
	var c agytranscript.AgyCheckpoint
	c.SetKey(key).SetAfterInput(afterInput).SetExplicit(explicit)
	return c
}

func TestCompactionCursorBaselineAndNativeRecovery(t *testing.T) {
	c := agy.NewCompactionCursor(1)
	initial := []agytranscript.AgyCheckpoint{makeCheckpoint("cp-0", "", false)}

	// First readable transcript after restart sets baseline without arming recovery.
	if c.Observe(initial, "input-1", false) {
		t.Fatal("startup baseline armed recovery")
	}
	// Observing a new native checkpoint arms recovery once.
	withNative := append(initial, makeCheckpoint("cp-1", "input-1", false))
	if !c.Observe(withNative, "input-1", true) {
		t.Fatal("new native checkpoint did not arm recovery")
	}
	// Re-observing the same checkpoint (even after a rewind/replay) must not re-arm.
	if c.Observe(initial, "input-1", true) || c.Observe(withNative, "input-1", true) {
		t.Fatal("duplicate observation of same checkpoint armed recovery")
	}
}

func TestCompactionCursorStartedNewArmsOnFirstCheckpoint(t *testing.T) {
	// A conversation created by this node starts with an empty baseline (known=true on first export).
	c := agy.NewCompactionCursor(0)
	if !c.Observe([]agytranscript.AgyCheckpoint{makeCheckpoint("cp-1", "input-1", false)}, "input-1", true) {
		t.Fatal("first checkpoint in newly created conversation did not arm recovery")
	}
}

func TestCompactionCursorExplicitMatchesMarkedAndUnmarkedCheckpoints(t *testing.T) {
	for _, explicitMarked := range []bool{true, false} {
		name := "unmarked"
		if explicitMarked {
			name = "marked"
		}
		t.Run(name, func(t *testing.T) {
			c := agy.NewCompactionCursor(1)
			base := []agytranscript.AgyCheckpoint{makeCheckpoint("cp-0", "", false)}
			if c.Observe(base, "input-1", false) {
				t.Fatal("baseline armed recovery")
			}
			// Explicit /compact accepted on input-1.
			c.MarkExplicitPending()
			// Late export includes the checkpoint on input-1 AND the subsequent user input-2.
			afterExplicit := append(base, makeCheckpoint("cp-explicit", "input-1", explicitMarked))
			if c.Observe(afterExplicit, "input-2", true) {
				t.Fatal("explicit compaction checkpoint armed duplicate recovery")
			}
			// A subsequent native checkpoint on input-2 must arm recovery.
			afterNative := append(afterExplicit, makeCheckpoint("cp-native", "input-2", false))
			if !c.Observe(afterNative, "input-2", true) {
				t.Fatal("subsequent native checkpoint did not arm recovery")
			}
		})
	}
}

func TestCompactionEligibilityAndConversationID(t *testing.T) {
	if agy.CompactionSessionEligible(true, true, true, true, true) {
		t.Fatal("remote agent must not be eligible")
	}
	if agy.CompactionSessionEligible(false, false, false, false, false) {
		t.Fatal("non-assistant session must not be eligible")
	}
	if !agy.CompactionSessionEligible(false, false, true, false, false) {
		t.Fatal("runtime assistant must be eligible")
	}
	if conv, ok := agy.CompactionConversationID("agy-11111111-2222-4333-8444-555555555555", nil); !ok || conv != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("CompactionConversationID = %q, %v", conv, ok)
	}
	if _, ok := agy.CompactionConversationID("claude-123", nil); ok {
		t.Fatal("non-agy id accepted")
	}
	validUUID := func(s string) bool { return s == "11111111-2222-4333-8444-555555555555" }
	if conv, ok := agy.CompactionConversationIDForRuntime("agy2-11111111-2222-4333-8444-555555555555", "agy2", validUUID); !ok || conv != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("managed agy2 id = %q, %v", conv, ok)
	}
	if conv, ok := agy.CompactionConversationIDForRuntime("agy-work-11111111-2222-4333-8444-555555555555", "agy-work", validUUID); !ok || conv != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("managed agy-work id = %q, %v", conv, ok)
	}
	if conv, ok := agy.CompactionConversationIDForRuntime("agy-11111111-2222-4333-8444-555555555555", "", validUUID); !ok || conv != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("default agy id with empty runtime = %q, %v", conv, ok)
	}
	if _, ok := agy.CompactionConversationIDForRuntime("agy-work-11111111-2222-4333-8444-555555555555", "", validUUID); ok {
		t.Fatal("managed agy-work id without runtimeID should not pass agy- prefix with UUID check")
	}
	if _, ok := agy.CompactionConversationIDForRuntime("claude-11111111-2222-4333-8444-555555555555", "agy-work", validUUID); ok {
		t.Fatal("mismatched runtime prefix accepted")
	}
	if !agy.IsLocalCompactionRuntime("agy", "agy-work", "", false) || !agy.IsLocalCompactionRuntime("", "agy", "", false) {
		t.Fatal("local agy runtimes rejected")
	}
	if agy.IsLocalCompactionRuntime("agy", "agy-remote", "", false) ||
		agy.IsLocalCompactionRuntime("agy", "antigravity-desktop", "", false) ||
		agy.IsLocalCompactionRuntime("agy", "desktop-agy", "", false) ||
		agy.IsLocalCompactionRuntime("agy", "agy-work", "", true) ||
		agy.IsLocalCompactionRuntime("agy", "agy-work", "daemon-1", false) {
		t.Fatal("non-local agy runtime accepted")
	}
}

func TestObserveCompactionConcurrentBaselineAndMarkExplicit(t *testing.T) {
	var mu sync.Mutex
	var cursors map[string]*agy.CompactionCursor
	baseline := []agytranscript.AgyCheckpoint{makeCheckpoint("cp-0", "", false)}

	// Concurrent initial baseline observations must never race or falsely arm recovery.
	var armed atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, compacted := agy.ObserveCompaction(&mu, &cursors, "agy-11111111-2222-4333-8444-555555555555", false, true, baseline, "input-1")
			if compacted {
				armed.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if got := armed.Load(); got != 0 {
		t.Fatalf("concurrent baseline armed recovery %d times, want 0", got)
	}

	// Concurrent ObserveCompaction and MarkExplicitPending must be race-free.
	cursor, _ := agy.ObserveCompaction(&mu, &cursors, "agy-11111111-2222-4333-8444-555555555555", false, true, baseline, "input-1")
	for i := range 8 {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			cps := append([]agytranscript.AgyCheckpoint{}, baseline...)
			cps = append(cps, makeCheckpoint(fmt.Sprintf("cp-exp-%d", i), "input-1", true))
			agy.ObserveCompaction(&mu, &cursors, "agy-11111111-2222-4333-8444-555555555555", false, true, cps, "input-1")
		}(i)
		go func() {
			defer wg.Done()
			cursor.MarkExplicitPending()
		}()
	}
	wg.Wait()
}
