package localext

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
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
	failed := errors.New("no answer in time")
	for _, tc := range []struct {
		name, startup string
		idleSend      bool
		recent, now   string // the digests with the phones' tools listed a moment ago and with the current ones
		recentErr     error
		nowErr        error
		stale         bool
		marks         []bool // of the probes, in order
	}{
		{name: "unchanged", startup: "a", idleSend: true, recent: "a", now: "b", marks: []bool{true}},
		{name: "changed", startup: "a", idleSend: true, recent: "b", now: "b", stale: true, marks: []bool{true, false}},
		{name: "changed and changed back", startup: "a", idleSend: true, recent: "b", now: "a", marks: []bool{true, false}},
		{name: "no digest from the start, still no answer", idleSend: true, recent: "a", nowErr: failed, marks: []bool{true, false}},
		{name: "no digest from the start", idleSend: true, recent: "a", now: "a", stale: true, marks: []bool{true, false}},
		{name: "no digest now", startup: "a", idleSend: true, recent: "b", marks: []bool{true, false}},
		{name: "failed check", startup: "a", idleSend: true, recentErr: failed, now: "b", marks: []bool{true}},
		{name: "changed spare", startup: "a", recent: "a", now: "b", stale: true, marks: []bool{false}},
		{name: "unchanged spare", startup: "a", recent: "b", now: "a", marks: []bool{false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var marks []bool
			discover := func(_ context.Context, q assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
				marks = append(marks, q.IdleSendCheck)
				if q.IdleSendCheck {
					return assistantwire.MCPToolsReply{CatalogDigest: tc.recent}, tc.recentErr
				}
				return assistantwire.MCPToolsReply{CatalogDigest: tc.now}, tc.nowErr
			}
			stale := Stale(t.Context(), discover, "session", "workspace", "", false, tc.idleSend, func() string { return tc.startup })
			if stale != tc.stale || !slices.Equal(marks, tc.marks) {
				t.Fatalf("stale %t after probes marked %v, want %t after %v", stale, marks, tc.stale, tc.marks)
			}
		})
	}
}

// The second probe gets what the first left of the timeout. A hub too slow for both in one check does not hold the
// message longer, and the change restarts the process at the next one, whose first probe finds the list already there.
func TestStaleCatalogProbesShareOneTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const answers = 1500 * time.Millisecond
		listed, startup := false, "a"
		discover := func(ctx context.Context, q assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
			if !q.IdleSendCheck || !listed {
				select {
				case <-time.After(answers):
				case <-ctx.Done():
					return assistantwire.MCPToolsReply{}, ctx.Err()
				}
				listed = true
			}
			return assistantwire.MCPToolsReply{CatalogDigest: "b"}, nil
		}
		for send, want := range []struct {
			stale bool
			took  time.Duration
		}{{false, probeTimeout}, {true, answers}, {false, 0}} {
			began := time.Now()
			stale := Stale(t.Context(), discover, "session", "workspace", "", false, true, func() string { return startup })
			if took := time.Since(began); stale != want.stale || took != want.took {
				t.Fatalf("send %d: stale %t after %s, want %t after %s", send+1, stale, took, want.stale, want.took)
			}
			if stale {
				startup = "b" // the restarted process has the current catalog
			}
		}
	})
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
			for _, idleSend := range []bool{false, true} {
				discover := func(ctx context.Context, q assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
					if _, ok := ctx.Deadline(); !ok || !q.CatalogOnly || !q.WithVisibility || !q.Assistant || q.SessionID != "session" || q.ToolSet != "restricted" || !q.Guest || q.CallerCwd != "workspace" || q.IdleSendCheck != idleSend {
						t.Fatalf("wrong scope: %+v", q)
					}
					return assistantwire.MCPToolsReply{CatalogDigest: tc.digest}, tc.err
				}
				if got := Probe(t.Context(), discover, "session", "workspace", "restricted", true, idleSend); got != tc.want {
					t.Fatalf("got %q", got)
				}
			}
		})
	}
}
