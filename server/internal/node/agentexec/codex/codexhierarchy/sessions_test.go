package codexhierarchy_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexHierarchyCycleTerminates(t *testing.T) {
	list := []proto.Session{
		{SessionID: "a", ParentSessionID: "b", IsSubagent: true, SpaceID: "space-a", RepoRoot: "/repo/a"},
		{SessionID: "b", ParentSessionID: "a", IsSubagent: true, SpaceID: "space-b", RepoRoot: "/repo/b"},
	}
	codexhierarchy.ResolveSessions(list)
	for _, s := range list {
		if s.RootSessionID != "" {
			t.Fatalf("cycle has root: %+v", s)
		}
	}
	if list[0].SpaceID != "space-a" || list[0].RepoRoot != "/repo/a" {
		t.Fatalf("cyclic session a inherited peer space: %+v", list[0])
	}
	if list[1].SpaceID != "space-b" || list[1].RepoRoot != "/repo/b" {
		t.Fatalf("cyclic session b inherited peer space: %+v", list[1])
	}
}

// A sub-Agent takes its root's whole place: a Codex CLI's sub-Agent (no pane, no place of its own) under a root in a
// home space tab says it is in the home space, and one placed elsewhere loses its own role and parent with its space.
func TestCodexSubagentTakesItsRootsSpaceRole(t *testing.T) {
	list := []proto.Session{
		{SessionID: "root", SpaceKind: "herdr", SpaceID: "w3", SpaceName: "Persona ~/", SpaceIndex: 3, SpaceRole: proto.SessionSpaceHome},
		{SessionID: "sub", ParentSessionID: "root", IsSubagent: true},
		{SessionID: "other", SpaceKind: "orca", SpaceID: "child", SpaceName: "child", ParentSpaceID: "parent"},
		{SessionID: "placed", ParentSessionID: "other", IsSubagent: true, SpaceKind: "herdr", SpaceID: "w3",
			SpaceName: "Persona ~/", SpaceRole: proto.SessionSpaceHome, ParentSpaceID: "w0"},
	}
	codexhierarchy.ResolveSessions(list)
	if s := list[1]; s.SpaceID != "w3" || s.SpaceName != "Persona ~/" || s.SpaceRole != proto.SessionSpaceHome {
		t.Errorf("sub-Agent of a root in the home space: %q %q role %q", s.SpaceID, s.SpaceName, s.SpaceRole.PaneSpaceRole())
	}
	if s := list[3]; s.SpaceID != "child" || s.SpaceRole != proto.SessionSpaceOrdinary || s.ParentSpaceID != "parent" {
		t.Errorf("sub-Agent of a root elsewhere: %q under %q role %q", s.SpaceID, s.ParentSpaceID, s.SpaceRole.PaneSpaceRole())
	}
}
