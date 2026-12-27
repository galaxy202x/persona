package outboundonce

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/privacy"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The gate's collaborators, one interface a provider. Each method tells a fact, or a conclusion its provider draws from
// its own facts; what follows from them for a hand-off, an unreadable one included, is decided in this package.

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
	// Supervises says whether a conversation may hand out tasks: the main one or a leader.
	Supervises(ctx context.Context, conversation string) bool
	Device(ctx context.Context, machine string) (assistantwire.Device, bool)
	// DeviceNamed finds a machine by what a plan calls it.
	DeviceNamed(ctx context.Context, name string) (assistantwire.Device, bool)
	Computers(ctx context.Context) []assistantwire.Device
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

// Spaces is the spaces of conversations, what each allows and what the words from them carry.
type Spaces interface {
	SelfSpace(ctx context.Context, conversation string) (space string, known bool)
	Policy(ctx context.Context, space string) sceneuse.TrackPolicy
	// Noted is the spaces recorded for conversations and Agents, by id.
	Noted(ctx context.Context, ids []string) (map[string]string, error)
	// SessionRestricted says whether a session is seen, on any computer, in a space its work may not leave (toMain: not
	// even for the main conversation).
	SessionRestricted(ctx context.Context, home, session string, toMain bool) bool
	// At is the space that owns a directory of a computer.
	At(ctx context.Context, d assistantwire.Device, dir string) string
	// Floor is the categories everything from a space carries, and whether the space is registered; Rules its own.
	Floor(ctx context.Context, space string) (categories []string, registered bool)
	Rules(ctx context.Context, space string) []assistantwire.TrackUsageRule
	// Exit is what words leaving a conversation of a space carry. It may wait for the tagging model.
	Exit(ctx context.Context, words, conversation, space string) (sceneuse.InfoUse, privacy.Tag)
}

// Tasks answers for the to-dos: the work domain decides what a task's privacy means and who answers for it.
type Tasks interface {
	Readable(ctx context.Context) error
	// OpenTaskRestricted says whether the open task of machine/session belongs to a space its work may not leave
	// (toMain: not even for the main conversation); false when it has no open task.
	OpenTaskRestricted(ctx context.Context, home, machine, session string, toMain bool) bool
	// Follows says whether conversation follows up the open task of machine/session, and whether there is one.
	Follows(conversation, machine, session string) (follows, open bool)
	// Task is to-do id as conversation stands to it.
	Task(ctx context.Context, home, conversation, id string) (task Task, found bool, err error)
	// TaskRestricted is OpenTaskRestricted's answer, for the main conversation too, of to-do id; false for none.
	TaskRestricted(ctx context.Context, home, id string) (bool, error)
}

// Custody says whether a hand-off stays inside the custody of the conversation that makes it (custody/delegation).
type Custody interface {
	Inside(ctx context.Context, callerMachine, self, targetMachine, targetSession string, newDescendant bool, tool string) bool
}

// Owner is the owner at their phone.
type Owner interface {
	Lang(ctx context.Context) i18n.Lang
	NewCardID() string
	Ask(ctx context.Context, card proto.Interaction) (proto.Resolution, error)
	Logf(format string, args ...any)
}

// Task is one to-do as the work domain tells it to a conversation that writes it: whether its work may not leave its
// space, whether the conversation answers for it, where it came from, the conversations it names and the Agents on it.
// The zero Task is nobody's.
type Task struct {
	restricted bool
	owned      bool
	origin     string
	linked     []string
	agents     [][2]string
}

// NewTask is that to-do; agents are machine and session.
func NewTask(restricted, owned bool, origin string, linked []string, agents [][2]string) Task {
	return Task{restricted: restricted, owned: owned, origin: origin, linked: linked, agents: agents}
}

// PlanTarget is where one planned task runs: a machine or none yet, a space's own workspace or a directory, an existing
// workspace, and the to-do it takes over.
type PlanTarget struct {
	machine   string
	space     string
	hasSpace  bool
	dir       string
	existing  string
	reuseTodo string
}

func NewPlanTarget(machine, space string, hasSpace bool, dir, existing, reuseTodo string) PlanTarget {
	return PlanTarget{machine, space, hasSpace, dir, existing, reuseTodo}
}
