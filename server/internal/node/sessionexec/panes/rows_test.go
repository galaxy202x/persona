package panes

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

type rowGrants struct {
	revoked []string
	rebound []string
}

func (g *rowGrants) Bind(string, string, string, bool) bool { return true }
func (g *rowGrants) RebindPane(pane, oldSession, newSession string) {
	g.rebound = append(g.rebound, pane)
}
func (g *rowGrants) RevokePane(pane string) { g.revoked = append(g.revoked, pane) }

func agentRow(pane, id string) host.Agent {
	return host.Agent{Agent: "codex", PaneID: pane, AgentSession: &host.AgentSession{Kind: "id", Value: id}}
}

// A scan binding rename keeps the grant: the sweep, not the rename, ends it.
func TestCommitScanRenameDoesNotRevokeGrant(t *testing.T) {
	var b PaneBook
	g := &rowGrants{}
	b.Bind(g, "p1", "old")
	g.revoked = nil
	b.CommitScan(g, ScanPlan{
		agents:   map[string]host.Agent{"new": agentRow("p1", "new")},
		onList:   map[string]bool{},
		relabels: []CommitRelabel{{pane: "p1", newID: "new"}},
	})
	if b.Session("p1") != "new" {
		t.Fatal("binding was not renamed")
	}
	if len(g.revoked) != 0 {
		t.Fatalf("rename revoked grants: %v", g.revoked)
	}
	if len(g.rebound) != 0 {
		t.Fatalf("rename rebound grants: %v", g.rebound)
	}
}

// The agents-list table is replaced whole; a map a list build captured stays untouched.
func TestCommitScanReplacesListTableWithoutMutatingOldMap(t *testing.T) {
	var b PaneBook
	held := map[string]bool{"old": true}
	b.onList = held
	b.CommitScan(&rowGrants{}, ScanPlan{
		agents: map[string]host.Agent{"new": agentRow("p1", "new")},
		onList: map[string]bool{"new": true},
	})
	if held["new"] || !held["old"] {
		t.Fatalf("the map held by a building list was mutated: %v", held)
	}
	if !b.OnAgentsList("new") || b.OnAgentsList("old") {
		t.Fatal("the committed list markers were not replaced")
	}
}

// Promotion moves the active row and its list marker from the waiting id to the thread in the same call.
func TestPromoteMovesActiveRow(t *testing.T) {
	var b PaneBook
	g := &rowGrants{}
	w := NewWait("wait-1", "p1", "/tmp", time.Now(), false, "")
	b.AddManualWait(w)
	b.agents = map[string]host.Agent{"wait-1": agentRow("p1", "wait-1")}
	b.onList = map[string]bool{"wait-1": true}

	if !b.Promote(g, w, "thread-1", "p1", time.Now()) {
		t.Fatal("promotion refused")
	}
	if _, ok := b.AgentOK("wait-1"); ok {
		t.Fatal("waiting id row remains after promotion")
	}
	row, ok := b.AgentOK("thread-1")
	if !ok || row.PaneID != "p1" {
		t.Fatalf("thread row missing: %+v ok=%v", row, ok)
	}
	if !b.OnAgentsList("thread-1") || b.OnAgentsList("wait-1") {
		t.Fatal("list marker did not move with the row")
	}
}

// Eviction drops the active row and alias for the gone pane while the other pane's row stays.
func TestForgetRowsScopedToPane(t *testing.T) {
	var b PaneBook
	b.agents = map[string]host.Agent{
		"a": agentRow("p1", "a"),
		"c": agentRow("p2", "c"),
	}
	b.aliases = map[string]Alias{"fallback": {id: "a", pane: "p1"}, "keep": {id: "c", pane: "p2"}}
	b.onList = map[string]bool{"a": true, "c": true}

	b.ForgetRows("p1")

	if _, ok := b.AgentOK("a"); ok {
		t.Fatal("evicted pane row remains")
	}
	if _, ok := b.AgentOK("c"); !ok {
		t.Fatal("other pane row removed")
	}
	if _, ok := b.Alias("fallback"); ok {
		t.Fatal("evicted pane alias remains")
	}
	if _, ok := b.Alias("keep"); !ok {
		t.Fatal("other pane alias removed")
	}
}
