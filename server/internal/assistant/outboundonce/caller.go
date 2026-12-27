package outboundonce

import (
	"cmp"
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// callerHome is the machine conversation self belongs on, whatever machine a call says it came from.
func (g *Gate) callerHome(ctx context.Context, self string) string {
	main, mainMachine, assistant := g.sessions.Homes(ctx)
	home := cmp.Or(g.sessions.HostOf(ctx, self), assistant)
	if self != "" && self == main {
		return mainMachine
	}
	return home
}

// caller verifies that self, calling from machine, is a live conversation of this assistant on its own machine (home),
// and neither a guest, an outward reader nor in a "Just me" turn. An unreadable guest book makes a guest of it.
func (g *Gate) caller(ctx context.Context, home, machine, self string) (string, proto.Session, bool) {
	home = g.sessions.Canonical(home)
	if self == "" || home == "" || machine != "" && g.sessions.Canonical(machine) != home || requestrole.Outward(ctx) || g.readers.WritesOutward(ctx, home, self) {
		return "", proto.Session{}, false
	}
	row, ok := g.sessions.Session(ctx, home, self)
	if !ok || !spacework.LiveAssistant(row, g.sessions.Manager()) || g.guestOrPrivate(ctx, home, self) {
		return "", proto.Session{}, false
	}
	return home, row, true
}

func (g *Gate) guestOrPrivate(ctx context.Context, machine, session string) bool {
	guest, err := g.readers.Guest(ctx, machine, session)
	return err != nil || guest || g.readers.JustMe(machine, session)
}

// ownMachine: a computer of the owner's own, not another manager's hub.
func ownMachine(d assistantwire.Device, known bool) bool { return known && d.Kind != "hub" }

func (g *Gate) onOwnMachine(ctx context.Context, machine string) bool {
	return ownMachine(g.sessions.Device(ctx, machine))
}

// workspaceAgent verifies an agent_send, or an agent_interrupt with a follow-up, that may go without asking the owner:
// a supervisor on its own machine writes to an Agent of this assistant, neither side a guest or private, both in the
// same space, and nothing seen, recorded or tasked on either says that space keeps its work. Whatever cannot be read
// refuses.
func (g *Gate) workspaceAgent(ctx context.Context, machine, self, targetMachine, session string) (proto.Session, bool) {
	claimed := g.callerHome(ctx, self)
	if !g.sessions.Supervises(ctx, self) || targetMachine == "" || session == "" {
		return proto.Session{}, false
	}
	home, source, ok := g.caller(ctx, claimed, machine, self)
	if !ok {
		return proto.Session{}, false
	}
	target := g.sessions.Canonical(targetMachine)
	if target == "" || !g.onOwnMachine(ctx, target) {
		return proto.Session{}, false
	}
	row, ok := g.sessions.Session(ctx, target, session)
	if !ok || row.Assistant || row.IsDeleted() || row.HiddenByDirectory() || !spacework.ManagedBy(row, g.sessions.Manager()) ||
		row.SourceKind == proto.SourceRuntime && !row.StartedByPersona || g.guestOrPrivate(ctx, target, row.SessionID) {
		return proto.Session{}, false
	}
	space := spacework.RunSpace(source)
	if space != spacework.RunSpace(row) || spacework.SpaceOf(source) != spacework.SpaceOf(row) ||
		g.spaces.Policy(ctx, space).BlocksTaskTransfer() || g.selfPolicy(ctx, self).BlocksTaskTransfer() {
		return proto.Session{}, false
	}
	ids := []string{self, row.SessionID}
	noted, err := g.spaces.Noted(ctx, ids)
	if err != nil || slices.ContainsFunc(ids, func(id string) bool { return g.spaces.Policy(ctx, noted[id]).BlocksTaskTransfer() }) {
		return proto.Session{}, false
	}
	if g.taskKeepsAgent(ctx, home, target, row.SessionID) || targetMachine != target && g.taskKeepsAgent(ctx, home, targetMachine, row.SessionID) {
		return proto.Session{}, false
	}
	return row, true
}

func (g *Gate) selfPolicy(ctx context.Context, self string) sceneuse.TrackPolicy {
	space, _ := g.spaces.SelfSpace(ctx, self)
	return g.spaces.Policy(ctx, space)
}

func (g *Gate) taskKeepsAgent(ctx context.Context, home, machine, session string) bool {
	return g.tasks.Readable(ctx) != nil || g.tasks.OpenTaskRestricted(ctx, home, machine, session, false)
}

// taskCaller verifies a conversation that writes the owner's own to-dos or plans: a caller seen and recorded in space,
// which must let its work go as far as the main conversation.
func (g *Gate) taskCaller(ctx context.Context, machine, self, space string, known bool) (string, bool) {
	home, row, ok := g.caller(ctx, g.callerHome(ctx, self), machine, self)
	if !known || !ok || spacework.RunSpace(row) != space || spacework.SpaceOf(row) != space ||
		g.spaces.SessionRestricted(ctx, home, self, true) || g.spaces.Policy(ctx, space).BlocksTaskTransfer(true) {
		return "", false
	}
	noted, err := g.spaces.Noted(ctx, []string{self})
	if err != nil || noted[self] != "" && noted[self] != space || g.spaces.Policy(ctx, noted[self]).BlocksTaskTransfer(true) {
		return "", false
	}
	return home, true
}

// ownTask says whether to-do id is self's to write without asking: self answers for it, and neither it nor anything it
// names belongs to a space that keeps its work, to another manager or to a computer that is not the owner's.
func (g *Gate) ownTask(ctx context.Context, home, self, id string) bool {
	task, found, err := g.tasks.Task(ctx, home, self, id)
	if err != nil || !found || id == "" || task.restricted {
		return false
	}
	named := slices.DeleteFunc(slices.Clone(task.linked), func(id string) bool { return id == "" || id == self })
	for _, id := range named {
		if g.spaces.SessionRestricted(ctx, home, id, true) {
			return false
		}
	}
	manager := g.sessions.Manager()
	for _, agent := range task.agents {
		machine, session := g.sessions.Canonical(agent[0]), agent[1]
		if machine == "" || !g.onOwnMachine(ctx, machine) {
			return false
		}
		if session != "" {
			if g.spaces.SessionRestricted(ctx, machine, session, true) {
				return false
			}
			named = append(named, session)
		}
		if row, ok := g.sessions.Session(ctx, machine, session); ok &&
			(!spacework.ManagedBy(row, manager) || g.spaces.Policy(ctx, spacework.RunSpace(row)).BlocksTaskTransfer(true)) {
			return false
		}
	}
	if len(named) > 0 {
		noted, err := g.spaces.Noted(ctx, named)
		if err != nil || slices.ContainsFunc(named, func(id string) bool { return g.spaces.Policy(ctx, noted[id]).BlocksTaskTransfer(true) }) {
			return false
		}
	}
	if task.origin != "" && task.origin != self {
		if row, ok := g.sessions.Session(ctx, home, task.origin); ok && !spacework.LiveAssistant(row, manager) {
			return false
		}
	}
	return task.owned
}

// ownTargets says whether every planned task runs on a computer of the owner's, in a space the caller's may hand work
// to, and takes over no to-do whose work may not leave its space. A task with no machine yet may land on any of them.
func (g *Gate) ownTargets(ctx context.Context, home, space string, targets []PlanTarget) bool {
	in := func(d assistantwire.Device, dir string) bool {
		return g.SpaceAllowed(ctx, space, g.spaces.At(ctx, d, proto.ExpandHome(dir, d.Home)))
	}
	runsIn := func(machine, dir string) bool {
		if machine != "" {
			d, ok := g.sessions.DeviceNamed(ctx, machine)
			return ok && in(d, dir)
		}
		return in(assistantwire.Device{}, dir) && !slices.ContainsFunc(g.sessions.Computers(ctx), func(d assistantwire.Device) bool { return !in(d, dir) })
	}
	for _, t := range targets {
		if t.machine != "" && !ownMachine(g.sessions.DeviceNamed(ctx, t.machine)) {
			return false
		}
		if t.reuseTodo != "" {
			if restricted, err := g.tasks.TaskRestricted(ctx, home, t.reuseTodo); err != nil || restricted {
				return false
			}
		}
		if t.hasSpace {
			if !g.SpaceAllowed(ctx, space, t.space) {
				return false
			}
			continue
		}
		if !runsIn(t.machine, t.dir) || t.existing != "" && t.existing != t.dir && !runsIn(t.machine, t.existing) {
			return false
		}
	}
	return true
}
