package mainchat

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// maxFormer is how many earlier main conversations the assistant's machine keeps listing however quiet.
const maxFormer = 10

// Former is a main conversation that was replaced, and until when it was the main one.
type Former struct {
	machine, session string
	until            time.Time
}

// NewFormer is conversation session on machine, the main one until until.
func NewFormer(machine, session string, until time.Time) Former {
	return Former{machine: machine, session: session, until: until}
}

func (f Former) Machine() string  { return f.machine }
func (f Former) Session() string  { return f.session }
func (f Former) Until() time.Time { return f.until }

// Selection is which conversation is the main one. Its methods are every change to it, each returning the selection
// after the change; a refused one returns the selection as it was. The zero Selection has no main conversation.
type Selection struct {
	main, machine string
	revision      string // changes with every choice, clearing included; a start reserves its own
	rotatedFrom   *assistantwire.SessionRef
	former        []Former // newest first
}

// RestoreSelection is the selection as the settings store it.
func RestoreSelection(main, machine, revision string, rotatedFrom *assistantwire.SessionRef, former []Former) Selection {
	return Selection{main: main, machine: machine, revision: revision, rotatedFrom: rotatedFrom, former: former}
}

func (s Selection) Main() string                           { return s.main }
func (s Selection) Machine() string                        { return s.machine }
func (s Selection) Revision() string                       { return s.revision }
func (s Selection) RotatedFrom() *assistantwire.SessionRef { return s.rotatedFrom }
func (s Selection) Former() []Former                       { return slices.Clone(s.former) }

// stamp binds seed to the current route as well, in case an older writer preserves unknown fields.
func (s Selection) stamp(seed string) string {
	stamp, _ := startops.Digest([3]string{s.main, s.machine, seed})
	return stamp
}

// Version names this selection: a later choice, clearing or reservation has another one.
func (s Selection) Version() string { return s.stamp(s.revision) }

// Reserved keeps the selection for start op without moving the route, unless it changed since version.
func (s Selection) Reserved(version string, op proto.StartOpID) (Selection, error) {
	if s.Version() != version {
		return s, settings.ErrProfileConflict
	}
	s.revision = s.stamp(op.String())
	return s, nil
}

// Committed makes a started conversation the main one. A start with an op needs its own reservation, one without it the
// version it began with: a superseded start is refused. An external start never replaces a main conversation.
func (s Selection) Committed(started assistantwire.SessionRef, op proto.StartOpID, version string, external bool) (Selection, error) {
	if op != "" && s.revision != s.stamp(op.String()) || op == "" && version != s.Version() {
		return s, settings.ErrProfileConflict
	}
	if s.main != "" && s.main != started.SessionID {
		if external {
			return s, i18n.Err("external-adapter.scope_required")
		}
		s.rotatedFrom = nil
	}
	s.main, s.machine = started.SessionID, started.MachineID
	return s, nil
}

// Chosen is the user's choice of an existing conversation.
func (s Selection) Chosen(main, machine string) Selection {
	s.main, s.machine, s.rotatedFrom = main, machine, nil
	return s
}

// Cleared leaves no main conversation; the former ones stay as they are.
func (s Selection) Cleared() Selection { return s.Chosen("", "") }

// Forgotten clears a selection that has no main conversation: the link to a rotated one goes, and revision supersedes a
// start under way.
func (s Selection) Forgotten(revision string) Selection {
	s.rotatedFrom, s.revision = nil, revision
	return s
}

// Bound records the machine of a main conversation saved before machines were, while it is still main.
func (s Selection) Bound(main, machine string) Selection {
	if s.main == main && s.machine == "" {
		s.machine = machine
	}
	return s
}

// PutAway leaves no main conversation and lists away first among the former ones.
func (s Selection) PutAway(away Former) Selection {
	former := []Former{away}
	for _, f := range s.former {
		if f.session != away.session && len(former) < maxFormer {
			former = append(former, f)
		}
	}
	s = s.Cleared()
	s.former = former
	return s
}

// Rotated is PutAway by the idle rotation: the next main conversation links back to away.
func (s Selection) Rotated(away Former) Selection {
	s = s.PutAway(away)
	s.rotatedFrom = &assistantwire.SessionRef{MachineID: away.machine, SessionID: away.session}
	return s
}

// Renewed gives the selection its own revision when it is not previous's any more, or was chosen again.
func (s Selection) Renewed(previous Selection, chosen bool, revision string) Selection {
	if chosen || previous.main != s.main || previous.machine != s.machine {
		s.revision = revision
	}
	return s
}

// RotationPolicy is when an idle main conversation is rotated. The zero policy never rotates.
type RotationPolicy struct {
	enabled              bool
	minutes, turns, days int
}

// NewRotationPolicy rotates after minutes without activity, once the conversation has turns inputs or is days old.
func NewRotationPolicy(enabled bool, minutes, turns, days int) RotationPolicy {
	return RotationPolicy{enabled: enabled, minutes: minutes, turns: turns, days: days}
}

// Profile is what the main conversation's flows read of the settings at one moment.
type Profile struct {
	selection         Selection
	machine, launcher string // the assistant's own
	rotation          RotationPolicy
	skipsBackground   bool
}

// NewProfile is the selection with the assistant's machine and launcher, the rotation policy and whether a handoff
// leaves the background rounds out.
func NewProfile(selection Selection, machine, launcher string, rotation RotationPolicy, skipsBackground bool) Profile {
	return Profile{selection: selection, machine: machine, launcher: launcher, rotation: rotation, skipsBackground: skipsBackground}
}

// route is where the main conversation is: its confirmed machine, else the assistant's.
func (p Profile) route() assistantwire.SessionRef {
	ref := assistantwire.SessionRef{MachineID: p.selection.machine, SessionID: p.selection.main}
	if ref.MachineID == "" {
		ref.MachineID = p.machine
	}
	return ref
}

// isMain reports whether ref is the main conversation on its machine.
func (p Profile) isMain(ref assistantwire.SessionRef) bool {
	return ref.SessionID != "" && ref.MachineID != "" && p.route() == ref
}
