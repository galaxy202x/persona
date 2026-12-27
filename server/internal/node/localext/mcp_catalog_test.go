package localext

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestLeaderToolWatchRechecksLatePaneIdentity(t *testing.T) {
	for _, tc := range []struct{ name, previous, current, want string }{
		{"still unknown", "", "", "revision"},
		{"late leader", "", "leader", ""},
		{"same leader", "leader", "leader", "revision"},
		{"pane reused", "leader", "worker", ""},
		{"identity lost", "leader", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"revision": "revision", "session": tc.previous})
			got := Query(raw, tc.current, false, true)
			if got.Revision != tc.want || got.SessionID.String() != tc.current || got.Assistant || !got.Guest {
				t.Fatalf("watch changed caller identity or reused a stale cursor: %v", got)
			}
		})
	}
}

func TestProbePrepareAndWarmStartsAfterFlightRetirement(t *testing.T) {
	var cache assistantwire.VisibilityCache[Key, Snapshots]
	key, ok := CacheKey(ClaudePrewarmQuery("chat", "/workspace", ""))
	if !ok {
		t.Fatal("Claude prewarm query is not cacheable")
	}
	fkey := assistantwire.FlightKey[Key]{Key: key}
	cache.Flights = map[assistantwire.FlightKey[Key]]*assistantwire.DiscoverFlight{
		fkey: {Done: make(chan struct{})},
	}
	discover := func(_ context.Context, q assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
		if !q.CatalogOnly || q.IdleSendCheck {
			t.Fatalf("launch probe query = %+v, want CatalogOnly that is no idle send check", q)
		}
		return assistantwire.MCPToolsReply{CatalogDigest: "digest"}, nil
	}
	oldFlightStillPresent := false
	digest := ProbePrepareAndWarm(t.Context(), &cache, discover, "chat", "chat", "/workspace", "", false, func() {
		cache.Mu.Lock()
		_, oldFlightStillPresent = cache.Flights[fkey]
		cache.Flights[fkey] = &assistantwire.DiscoverFlight{Done: make(chan struct{})}
		cache.Mu.Unlock()
	})
	if digest != "digest" {
		t.Fatalf("catalog digest = %q", digest)
	}
	if oldFlightStillPresent {
		t.Fatal("PrepareCatalog did not retire the pre-existing flight before warm started")
	}
	cache.Mu.Lock()
	_, warmFlightPresent := cache.Flights[fkey]
	cache.Mu.Unlock()
	if !warmFlightPresent {
		t.Fatal("PrepareCatalog deleted the flight started by warm")
	}

	now := time.Unix(100, 0)
	cache.Mu.Lock()
	delete(cache.Flights, fkey)
	cache.Snapshots.Put(key, 0, 0, assistantwire.MCPToolsReply{Revision: "prewarm"}, now)
	cache.Mu.Unlock()
	if got, hit := cache.Snapshots.Get(key, 0, 0, now); !hit || got.Revision != "prewarm" {
		t.Fatalf("prewarm snapshot = %+v, hit=%v", got, hit)
	}
}

// Only a difference the hub's list has now restarts a process: the idle send check may see a list from a moment ago.

func TestStaleCatalog(t *testing.T) {
	for _, tc := range []struct {
		name, startup, now string
		err                error
		stale              bool
	}{
		{name: "unchanged", startup: "a", now: "a"},
		{name: "changed", startup: "a", now: "b", stale: true},
		{name: "no digest from the start", now: "a", stale: true},
		{name: "no digest now", startup: "a"},
		{name: "failed check", startup: "a", now: "b", err: errors.New("disconnected")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probes := 0
			discover := func(context.Context, assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
				probes++
				return assistantwire.MCPToolsReply{CatalogDigest: tc.now}, tc.err
			}
			if stale, answered := Stale(t.Context(), discover, "session", "workspace", "", false, func() string { return tc.startup }); stale != tc.stale || answered != (tc.err == nil) || probes != 1 {
				t.Fatalf("stale %t, answered %t after %d probes, want %t, %t after 1", stale, answered, probes, tc.stale, tc.err == nil)
			}
		})
	}
}

func TestCatalogProbe(t *testing.T) {
	for _, tc := range []struct {
		name, digest, want string
		err                error
	}{
		{"current", "new", "new", nil},
		{"legacy", "", "", nil},
		{"failed", "partial", "", errors.New("disconnected")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			discover := func(ctx context.Context, q assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
				if _, ok := ctx.Deadline(); !ok || !q.CatalogOnly || !q.WithVisibility || !q.Assistant || q.SessionID != "session" || q.ToolSet != "restricted" || !q.Guest || q.CallerCwd != "workspace" || q.IdleSendCheck {
					t.Fatalf("wrong scope: %+v", q)
				}
				return assistantwire.MCPToolsReply{CatalogDigest: tc.digest}, tc.err
			}
			if got, answered := Probe(t.Context(), discover, "session", "workspace", "restricted", true); got != tc.want || answered != (tc.err == nil) {
				t.Fatalf("got %q, answered %t", got, answered)
			}
		})
	}
}

func TestRuntimePrewarmQueryCacheKeyAlignmentAndIsolation(t *testing.T) {
	const (
		session  = "agy-space-first-turn"
		spaceCwd = "/home/example/.persona/tracks/qa-space"
		otherCwd = "/home/example/.persona/tracks/qa-other"
	)
	prewarm := PrewarmQuery(session, true, RuntimePrewarmQuery("raw-alias", spaceCwd))
	if prewarm.SessionID.String() != session || !prewarm.Assistant || prewarm.CallerCwd != spaceCwd || !prewarm.WithVisibility {
		t.Fatalf("PrewarmQuery(RuntimePrewarmQuery) = %+v", prewarm)
	}
	prewarmKey, ok := CacheKey(prewarm)
	if !ok {
		t.Fatal("RuntimePrewarmQuery is not cacheable")
	}

	realQuery := Query(nil, session, true, false)
	realQuery.CallerCwd = spaceCwd
	realQuery.WithSOTASurface = true
	realQuery.WithSOTASurfaceScene = true
	realQuery.SOTAClient = &assistantwire.SOTAClientBudget{Client: assistantwire.CapabilityBudgetAntigravity, BudgetBytes: 26_000}
	realKey, ok := CacheKey(realQuery)
	if !ok {
		t.Fatal("CallerCwd-scoped mcp.tools query is not cacheable")
	}
	if prewarmKey != realKey {
		t.Fatalf("prewarm key %+v != mcp.tools key %+v", prewarmKey, realKey)
	}

	emptyCwdQuery := realQuery
	emptyCwdQuery.CallerCwd = ""
	emptyKey, ok := CacheKey(emptyCwdQuery)
	if !ok {
		t.Fatal("empty CallerCwd query is not cacheable")
	}
	if prewarmKey == emptyKey {
		t.Fatal("RuntimePrewarmQuery collided with empty-CallerCwd cache key")
	}

	otherCwdQuery := realQuery
	otherCwdQuery.CallerCwd = otherCwd
	otherKey, ok := CacheKey(otherCwdQuery)
	if !ok {
		t.Fatal("other CallerCwd query is not cacheable")
	}
	if prewarmKey == otherKey {
		t.Fatal("RuntimePrewarmQuery collided with another CallerCwd cache key")
	}

	var snapshots Snapshots
	now := time.Unix(100, 0)
	snapshots.Put(prewarmKey, 1, 1, assistantwire.MCPToolsReply{Revision: "rev-space-1"}, now)
	if got, hit := snapshots.Get(realKey, 1, 1, now); !hit || got.Revision != "rev-space-1" {
		t.Fatalf("real mcp.tools lookup = (%+v, %v), want rev-space-1 hit", got, hit)
	}
	if _, hit := snapshots.Get(emptyKey, 1, 1, now); hit {
		t.Fatal("empty CallerCwd query unexpectedly hit space prewarm snapshot")
	}
	if _, hit := snapshots.Get(otherKey, 1, 1, now); hit {
		t.Fatal("different CallerCwd query unexpectedly hit space prewarm snapshot")
	}
}
