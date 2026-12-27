// Package delegation decides whether handing text to another conversation or Agent stays inside the custody of the
// conversation that hands it. Two hand-offs do: one to the caller's own custody descendant, and a report by
// conversation_send from a known, unrestricted space up to the live main conversation. A caller that is a guest, an
// outward reader or in a "Just me" turn has no custody boundary of its own, and nothing it hands on stays inside.
//
// The package owns the order the facts are asked in and what an unreadable one means; the ports below only tell facts.
//
//persona:layer library
package delegation

import (
	"cmp"
	"context"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/proto"
)

// reportTool is the one tool that may go up to the main conversation.
const reportTool = "conversation_send"

// Sessions is what the conversations and the computers know.
type Sessions interface {
	// Manager is this assistant's id, as its session rows name it.
	Manager() string
	// Canonical is a machine's id as the manager keeps it.
	Canonical(machine string) string
	// Homes is the main conversation, the machine it is reached on and the assistant's own machine, by one reading of
	// the settings.
	Homes(ctx context.Context) (main, mainMachine, assistant string)
	// HostOf is the machine that hosts a conversation.
	HostOf(ctx context.Context, conversation string) string
	Session(ctx context.Context, machine, id string) (proto.Session, bool)
}

// Readers is who else hears or holds a conversation.
type Readers interface {
	// Guest is an error when the guest book cannot be read.
	Guest(ctx context.Context, machine, session string) (bool, error)
	// WritesOutward is true also for a conversation whose origin cannot be told.
	WritesOutward(ctx context.Context, machine, session string) bool
	// JustMe is true also when the private turns cannot be read.
	JustMe(machine, session string) bool
}

// Spaces is the spaces of conversations and what each allows.
type Spaces interface {
	SelfSpace(ctx context.Context, conversation string) (space string, known bool)
	Policy(ctx context.Context, space string) sceneuse.TrackPolicy
	// Noted is the spaces recorded for conversations and Agents, by id.
	Noted(ctx context.Context, ids []string) (map[string]string, error)
}

// Ledger is who dispatched or supervises whom.
type Ledger interface {
	Descends(ctx context.Context, ancestor, machine, session string) bool
}

// Tasks answers for the to-dos: the work domain decides what a task's privacy means.
type Tasks interface {
	Readable(ctx context.Context) error
	// OpenTaskRestricted says whether the open task of machine/session belongs to a space its work may not leave
	// (toMain: not even for the main conversation); false when it has no open task.
	OpenTaskRestricted(ctx context.Context, home, machine, session string, toMain bool) bool
}

// Boundary is the custody boundary of the assistant's conversations.
type Boundary struct {
	sessions Sessions
	readers  Readers
	spaces   Spaces
	ledger   Ledger
	tasks    Tasks
}

// New is the boundary on its providers.
func New(sessions Sessions, readers Readers, spaces Spaces, ledger Ledger, tasks Tasks) *Boundary {
	return &Boundary{sessions: sessions, readers: readers, spaces: spaces, ledger: ledger, tasks: tasks}
}

// Inside says whether what conversation self, calling from callerMachine, hands to targetMachine/targetSession with tool
// stays inside its custody. newDescendant is an Agent or conversation being started for it, which has no row yet.
func (b *Boundary) Inside(ctx context.Context, callerMachine, self, targetMachine, targetSession string, newDescendant bool, tool string) bool {
	if self == "" || requestrole.Outward(ctx) {
		return false
	}
	main, mainMachine, assistant := b.sessions.Homes(ctx)
	report := !newDescendant && tool == reportTool && targetSession != "" && targetSession == main
	home := b.sessions.Canonical(callerMachine)
	if report {
		home = b.sessions.Canonical(b.sessions.HostOf(ctx, self))
	} else if home == "" {
		home = b.sessions.Canonical(assistant)
	}
	if home != "" && (b.readers.WritesOutward(ctx, home, self) || b.readers.JustMe(home, self) || b.guest(ctx, home, self)) {
		return false
	}
	if newDescendant {
		return true
	}
	if targetMachine == "" || targetSession == "" {
		return false
	}
	target := b.sessions.Canonical(targetMachine)
	if report {
		return home != "" && target != "" && target == b.sessions.Canonical(mainMachine) && b.reportsToMain(ctx, home, self, target, targetSession)
	}
	return b.handsDown(ctx, home, self, cmp.Or(target, targetMachine), targetSession)
}

// guest takes a session for a guest when the guest book cannot be read.
func (b *Boundary) guest(ctx context.Context, machine, session string) bool {
	guest, err := b.readers.Guest(ctx, machine, session)
	return err != nil || guest
}

// reportsToMain is the way up. Both ends must be live conversations of this assistant, seen and recorded in the spaces
// they claim: the main one in the main space, the caller in a known space that does not restrict it, reading from the
// main conversation included. Whatever cannot be read refuses.
func (b *Boundary) reportsToMain(ctx context.Context, home, self, target, main string) bool {
	if b.guest(ctx, target, main) || b.readers.JustMe(target, main) {
		return false
	}
	manager := b.sessions.Manager()
	row, ok := b.sessions.Session(ctx, target, main)
	if !ok || !spacework.LiveAssistant(row, manager) || spacework.RunSpace(row) != "" || b.readers.WritesOutward(ctx, target, main) {
		return false
	}
	space, known := b.spaces.SelfSpace(ctx, self)
	if policy := b.spaces.Policy(ctx, space); !known || space == "" || policy.BlocksTaskTransfer(true) {
		return false
	}
	source, ok := b.sessions.Session(ctx, home, self)
	if !ok || !spacework.LiveAssistant(source, manager) || spacework.RunSpace(source) != space {
		return false
	}
	noted, err := b.spaces.Noted(ctx, []string{self, main})
	if err != nil || noted[main] != "" || noted[self] != "" && noted[self] != space {
		return false
	}
	return b.tasks.Readable(ctx) == nil && !b.tasks.OpenTaskRestricted(ctx, home, home, self, true) &&
		!b.tasks.OpenTaskRestricted(ctx, home, target, main, true)
}

// handsDown is the way to a custody descendant. Its row may be missing (a stopped or unlisted Agent): the recorded space
// still counts. Unreadable to-dos do not hold a hand-off to one's own descendant back.
func (b *Boundary) handsDown(ctx context.Context, home, self, target, session string) bool {
	if !b.ledger.Descends(ctx, self, target, session) || b.guest(ctx, target, session) || b.readers.JustMe(target, session) {
		return false
	}
	if row, ok := b.sessions.Session(ctx, target, session); ok {
		if b.spaces.Policy(ctx, spacework.RunSpace(row)).BlocksTaskTransfer() || !spacework.ManagedBy(row, b.sessions.Manager()) {
			return false
		}
	}
	noted, err := b.spaces.Noted(ctx, []string{session})
	if err != nil || b.spaces.Policy(ctx, noted[session]).BlocksTaskTransfer() {
		return false
	}
	return b.tasks.Readable(ctx) != nil || !b.tasks.OpenTaskRestricted(ctx, home, target, session, false)
}
