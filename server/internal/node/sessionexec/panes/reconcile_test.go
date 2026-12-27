package panes

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

func TestForgetAgentsRemovesOnlyTheExitedPane(t *testing.T) {
	const pane = "orca:t1:l1"
	listed := map[string]bool{"session-a": true, "session-b": true}
	agents := map[string]host.Agent{
		"session-a": {PaneID: pane},
		"session-b": {PaneID: "orca:t2:l2"},
	}
	hostAgents := map[string][]host.Agent{host.Orca: {{PaneID: pane}, {PaneID: "orca:t2:l2"}}}
	ForgetAgents(agents, &listed, hostAgents, pane, host.Orca)

	if _, ok := agents["session-a"]; ok {
		t.Fatal("exited agent remains")
	}
	if _, ok := agents["session-b"]; !ok {
		t.Fatal("another pane's agent was removed")
	}
	if listed["session-a"] || !listed["session-b"] {
		t.Fatalf("agents-list markers = %v", listed)
	}
	if len(hostAgents[host.Orca]) != 1 || hostAgents[host.Orca][0].PaneID != "orca:t2:l2" {
		t.Fatalf("host agents = %+v", hostAgents[host.Orca])
	}
}

func TestCommitFenceAdvancesAgentGeneration(t *testing.T) {
	sequences := map[string]uint64{}
	gen, committed := uint64(4), uint64(4)
	seq := CommitFence(&sequences, &gen, &committed, func(kind string) uint64 { return 9 }, host.Orca)
	if seq != 9 || sequences[host.Orca] != 9 || gen != 5 || committed != 5 {
		t.Fatalf("fence: seq=%d rows=%v gen=%d committed=%d", seq, sequences, gen, committed)
	}
}

func TestForgetAliasesMatchesPane(t *testing.T) {
	type alias struct{ pane string }
	aliases := map[string]alias{
		"fallback": {pane: "orca:t1:l1"},
		"keep":     {pane: "orca:t2:l2"},
	}
	ForgetAliases(aliases, "orca:t1:l1", func(a alias) string { return a.pane })
	if _, ok := aliases["fallback"]; ok {
		t.Fatal("exited pane alias remains")
	}
	if _, ok := aliases["keep"]; !ok {
		t.Fatal("another pane's alias was removed")
	}
}
