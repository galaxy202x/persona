package classic

import (
	"context"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

func TestHerdrSessionsBlockedInHostDiscoveryAndLookup(t *testing.T) {
	own := newFakeHerdr(t)
	agentSrv := newFakeHerdr(t)
	buildSrv := newFakeHerdr(t)

	own.reply("session.snapshot", snapshot(
		[]any{map[string]any{"id": "w1", "label": "main"}},
		[]any{map[string]any{"id": "t1", "workspace_id": "w1", "label": "tab"}},
		[]any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": "idle", "cwd": "/work/main"}},
		nil,
	))
	agentSrv.reply("session.snapshot", snapshot(
		[]any{map[string]any{"id": "w1", "label": "bot"}},
		[]any{map[string]any{"id": "t1", "workspace_id": "w1", "label": "tab"}},
		[]any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": "working", "cwd": "/work/bot"}},
		nil,
	))
	buildSrv.reply("session.snapshot", snapshot(
		[]any{map[string]any{"id": "w1", "label": "ci"}},
		[]any{map[string]any{"id": "t1", "workspace_id": "w1", "label": "tab"}},
		[]any{map[string]any{"pane_id": "w1:p1", "tab_id": "t1", "workspace_id": "w1", "agent": "claude", "agent_status": "idle", "cwd": "/work/ci"}},
		nil,
	))

	c := &herdr.Client{Bin: "/nonexistent/herdr", Socket: own.sock}
	named := &Sessions{
		Own: c,
		List: func(context.Context) ([]herdr.SessionInfo, error) {
			return []herdr.SessionInfo{
				{Name: "default", Default: true, Running: true, Socket: own.sock},
				{Name: "agent", Running: true, Socket: agentSrv.sock},
				{Name: "build", Running: true, Socket: buildSrv.sock},
			}, nil
		},
	}
	h := NewHost(c, named)

	// Default: both named sessions appear.
	snap, err := h.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	paneIDs := func(l *host.Layout) []string {
		out := make([]string, len(l.Agents))
		for i, a := range l.Agents {
			out[i] = a.PaneID
		}
		slices.Sort(out)
		return out
	}
	if got := paneIDs(snap); !slices.Equal(got, []string{"@agent:w1:p1", "@build:w1:p1", "w1:p1"}) {
		t.Fatalf("initial panes = %v", got)
	}

	// Blocking "agent" immediately drops it from snapshots and lookups.
	named.SetBlocked([]string{"agent"})
	snap, err = h.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot after block: %v", err)
	}
	if got := paneIDs(snap); !slices.Equal(got, []string{"@build:w1:p1", "w1:p1"}) {
		t.Fatalf("after block panes = %v, want [@build:w1:p1 w1:p1]", got)
	}
	if ns := named.Lookup(context.Background(), "agent"); ns != nil {
		t.Fatalf("blocked session lookup returned %+v, want nil", ns)
	}

	// Unblocking "agent" brings it back immediately on the next snapshot.
	named.SetBlocked(nil)
	snap, err = h.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot after unblock: %v", err)
	}
	if got := paneIDs(snap); !slices.Equal(got, []string{"@agent:w1:p1", "@build:w1:p1", "w1:p1"}) {
		t.Fatalf("after unblock panes = %v", got)
	}
}

// The named sessions are asked about only from the default server at its usual socket, and not on Windows.
func TestNamedSessionsOnlyBesideTheDefaultServer(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	for _, c := range []*herdr.Client{{Socket: filepath.Join(cfg, "herdr", "herdr.sock")}, {Socket: "/tmp/elsewhere.sock"},
		{Socket: filepath.Join(cfg, "herdr", "sessions", "persona-1a2b3c4d", "herdr.sock"), Session: "persona-1a2b3c4d"}} {
		if want := filepath.Dir(c.Socket) == filepath.Join(cfg, "herdr") && runtime.GOOS != "windows"; (NewSessions(c, nil) != nil) != want {
			t.Errorf("%+v drives named sessions: %v, want %v", c, !want, want)
		}
	}
}
