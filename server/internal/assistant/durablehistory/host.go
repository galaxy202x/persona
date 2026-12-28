// Package durablehistory is the manager's durable copy of assistant conversations (docs/assistant/assistant.md
// "Durable assistant history"): the reads it answers from the database instead of the node (pages, single items and
// images, user-input indexes, the handoff), the background stores of what readers fetched from the source, the
// revision-driven sweep that keeps listed conversations stored and copies the quiet ones a computer lists no more
// (quiet.go), the repair of an archived Antigravity generation, and its two routes. It moved out of the assistant root
// package (conversation_history*.go, #7891); kernel/assembly supplies its Host and runs the loop that also drives the
// logical, conversation-switch and machine-fallback sweeps.
//
//persona:layer application
package durablehistory

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what durable history takes from the rest of the assistant: the platform, its routes, and what it reads of
// the fleet's machines, the settings and the logical conversations, in its own words.
type Host interface {
	platform.Base
	platform.Routes

	// ConversationAvailable refuses a conversation that is deleted or protected (conversation_delete.go).
	ConversationAvailable(ctx context.Context, machine string, id string) error
	// Eligible says whether durable history keeps machine's conversation sid, which it has stored nothing of yet: an
	// assistant conversation that is not shadowed, never a coding Agent's merely because its launcher runs assistants.
	// One the machine lists no more is judged by its history scan's row (Quiet).
	Eligible(ctx context.Context, machine string, sid string) bool
	// ListedSession is machine's session sid as it lists it, marked an assistant's by its machine; false when the
	// machine lists none (a read of a logical conversation's physical segment never falls back to the logical row).
	ListedSession(ctx context.Context, machine string, sid string) (proto.Session, bool)
	// ListedSessions are machine's physical sessions, each marked an assistant's by its machine; false when it lists
	// none.
	ListedSessions(ctx context.Context, machine string) ([]proto.Session, bool)
	// LogicalConversation is the logical conversation machine's physical session sid belongs to; nil without one.
	LogicalConversation(ctx context.Context, machine string, sid string) (*db.LogicalConversation, error)
	// ObserveLogical tells the logical conversation machine's session sid belongs to that its history is stored up to
	// end at revision (previous: the generation stored before).
	ObserveLogical(ctx context.Context, machine string, sid string, previous string, history string, end int, revision int64) error
	// PhysicalAliases are the ids machine's conversations are kept under, its own first.
	PhysicalAliases(machine string) []string
	// SameMachine says whether two machine ids name one physical machine.
	SameMachine(a string, b string) bool
	// Shadows says, with the settings as they are now, whether an assistant conversation is shadowed by another.
	Shadows(ctx context.Context) func(machine, sid string) bool
}

// PendingInteractionsFunc enumerates the live fleet interactions for one session. The root supplies it from its
// in-memory fleet mirror so the background fold's O(1) active-card boundary needs no extra database scan. A nil
// function means the component folds with transcript-intrinsic boundaries only (unpaired calls and terminal signals).
type PendingInteractionsFunc func(machine, sid string) []proto.Interaction

// OpenPlanIDsFunc enumerates the task-plan ids still open and awaiting the owner's Start for one session. The root
// supplies it from its plan store/live tasks so the background fold keeps a waiting plan card visible. A nil function
// means no open-plan protection beyond transcript-intrinsic boundaries.
type OpenPlanIDsFunc func(ctx context.Context, machine, sid string) []string

// AfterHistorySyncFunc runs after durable history persists or confirms a synced conversation page. The root supplies
// it so Space conversations whose first durable page was missing at registration are adopted once synced. A nil
// function skips post-sync hooks.
type AfterHistorySyncFunc func(ctx context.Context, st PageStore, machine string, c proto.Session)

// Option configures a Component at construction.
type Option func(*Component)

// WithReconnectGrace identifies machines shown from a retained snapshot while their node reconnects.
func WithReconnectGrace(f func(string) bool) Option {
	return func(c *Component) { c.reconnectGrace = f }
}

// WithPendingInteractions supplies the live fleet interactions used to keep active approval/decision/plan rounds
// visible during background folding.
func WithPendingInteractions(f PendingInteractionsFunc) Option {
	return func(c *Component) { c.pendingInteractions = f }
}

// WithOpenPlanIDs supplies the open task-plan ids used to keep a waiting Start card visible during background folding.
func WithOpenPlanIDs(f OpenPlanIDsFunc) Option {
	return func(c *Component) { c.openPlanIDs = f }
}

// WithAfterHistorySync supplies the post-sync callback run after sweep or delta sync confirms a conversation's durable
// page.
func WithAfterHistorySync(f AfterHistorySyncFunc) Option {
	return func(c *Component) { c.afterHistorySync = f }
}

// Component is durable conversation history, with its book: what changed, what was read, the probes, the retries and
// the stores in flight; and the manager's origin book as Booked reads it.
type Component struct {
	reconnectGrace      func(string) bool
	host                Host
	history             conversationHistoryBook
	booked              conversationhistory.Book[struct{}]
	pendingInteractions PendingInteractionsFunc
	openPlanIDs         OpenPlanIDsFunc
	afterHistorySync    AfterHistorySyncFunc
}

// New is durable history on h, with an empty book.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Component) notifyAfterHistorySync(ctx context.Context, st PageStore, machine string, sess proto.Session) {
	if c != nil && c.afterHistorySync != nil {
		c.afterHistorySync(ctx, st, machine, sess)
	}
}
