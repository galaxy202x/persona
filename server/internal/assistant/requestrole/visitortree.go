package requestrole

import (
	"cmp"
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// visitorDepth bounds how many sessions VisitorTree looks at; past it, a session is taken for a visitor's.
const visitorDepth = 64

// VisitorTree is whose tree session on canonical machine is: the root (the visitor's full session or guest) that its own
// record, or that of a session it came from however far back, names; UnsureVisitor when what would tell cannot be read;
// "" when it is none of theirs. step tells of each session the root its record names (a guest: itself; one noted a
// visitor's: its root), whether what tells could not be read, and the sessions it came from (machine and id); kept is
// what the visitors' channel keeps of it: a root, or the session it came from. A session named machine/session (a task
// leader's Agent as a to-do's origin, where a start came from) is that session, by its bare id. A session nothing tells
// the origin of is the owner's (one they started by hand). A cycle is walked once.
func VisitorTree(ctx context.Context, machine, session string, step func(machine, session string) (root string, unknown bool, from [][2]string),
	kept func(ctx context.Context, session string) (root, from string, err error)) string {
	next, seen, unsure := [][2]string{{machine, session}}, map[string]bool{}, false
	for ; len(next) > 0 && len(seen) < visitorDepth; next = next[1:] {
		m, id := next[0][0], next[0][1]
		if lm, lid, ok := strings.Cut(id, "/"); ok && lid != "" {
			m, id = cmp.Or(lm, m), lid
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		root, unknown, from := step(m, id)
		booked, came, err := kept(ctx, id)
		if came != "" { // made while its tree could not be told: from there
			from = append(from, [2]string{"", came})
		}
		if root = cmp.Or(root, booked); root != "" {
			return root
		}
		unsure, next = unsure || unknown || err != nil, append(next, from...)
	}
	if unsure || len(next) > 0 {
		return UnsureVisitor
	}
	return ""
}

// CameFrom is what an Agent's row on machine says it came from, each of whose trees it is in (VisitorTree's step): the
// Agent that started it (ParentAgentID), and the conversation it carries on under other ids, the sessions an engine
// switch moved it from (EngineHistory) and its other ids (Aliases).
func CameFrom(machine string, row proto.Session) [][2]string {
	from := [][2]string{{machine, row.ParentAgentID()}}
	for _, leg := range row.EngineHistory() {
		from = append(from, [2]string{machine, leg.SessionID})
	}
	for _, id := range row.Aliases() {
		from = append(from, [2]string{machine, id})
	}
	return from
}
