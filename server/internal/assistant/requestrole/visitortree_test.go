package requestrole

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// VisitorTree walks back to the root a session's own record, or one it came from, names; the channel's books name one too. A
// session nothing tells the origin of is the owner's; what cannot be read, or a chain too long to walk, fails closed.
func TestVisitorTreeWalksBack(t *testing.T) {
	from := map[string][]string{"agent": {"child"}, "child": {"full"}, "loop": {"loop2"}, "loop2": {"loop"}, "owners": {"main"},
		"blind": {"unreadable"}, "started": {"main"}, "worker": {"m2/leader"}}
	machines := map[string]string{}
	step := func(m, id string) (root string, unknown bool, came [][2]string) {
		machines[id] = m
		for _, f := range from[id] {
			came = append(came, [2]string{"m", f})
		}
		if id == "full" {
			root = "full"
		}
		return root, id == "unreadable", came
	}
	books := func(_ context.Context, id string) (root, from string, err error) {
		return map[string]string{"started": "full", "kept": "full", "leader": "full"}[id],
			map[string]string{"made-unsure": "agent", "owners-unsure": "owners", "made-from-leader": "m2/leader"}[id], nil
	}
	// A task leader's Agent named machine/session (a to-do's origin, where a start came from) is looked up by its bare
	// id, on its machine.
	for session, want := range map[string]string{"agent": "full", "owners": "", "loop": "", "blind": UnsureVisitor, "by hand": "", "": "",
		"started": "full", "kept": "full", "made-unsure": "full", "owners-unsure": "", "worker": "full", "made-from-leader": "full", "m2/leader": "full"} {
		if got := VisitorTree(context.Background(), "m", session, step, books); got != want {
			t.Errorf("VisitorTree(%q) = %q, want %q", session, got, want)
		}
	}
	if machines["leader"] != "m2" || machines["m2/leader"] != "" {
		t.Errorf("a task leader's Agent was looked up as %v", machines)
	}
	deep := func(_, id string) (string, bool, [][2]string) { return "", false, [][2]string{{"m", id + "+"}} }
	if VisitorTree(context.Background(), "m", "x", deep, books) != UnsureVisitor {
		t.Error("a chain too long to walk does not fail closed")
	}
	unreadable := func(context.Context, string) (string, string, error) { return "", "", errors.New("down") }
	if VisitorTree(context.Background(), "m", "owners", step, unreadable) != UnsureVisitor {
		t.Error("the channel's books unreadable do not fail closed")
	}
}

// A row leads to the Agent that started it and to every id its conversation ran under before.
func TestCameFrom(t *testing.T) {
	switched := proto.Session{SessionID: "codex-2"}
	switched.SetEngineHistory([]proto.EngineLeg{{SessionID: "claude-1", Agent: "claude"}})
	aliased := proto.Session{SessionID: "agy-pane"}
	aliased.SetAliases([]string{"agy-conv"})
	got := CameFrom("mac", aliased)
	switched.SetAliases([]string{"codex-2-old"})
	got = append(got, CameFrom("mac", switched)...)
	want := [][2]string{{"mac", ""}, {"mac", "agy-conv"}, {"mac", ""}, {"mac", "claude-1"}, {"mac", "codex-2-old"}}
	if !slices.Equal(got, want) {
		t.Errorf("CameFrom = %v, want %v", got, want)
	}
}
