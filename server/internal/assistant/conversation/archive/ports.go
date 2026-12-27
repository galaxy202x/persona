package archive

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
)

// Core is the part of platform.Base the archive uses.
type Core interface {
	Store() platform.Store
	Logf(format string, args ...any)
}

// Write is a settings commit under way (settings.ProfileEdit): what it reads guarded, it saves only if unchanged.
type Write interface {
	ReadGuarded(ctx context.Context, key string, out any) error
	Put(ctx context.Context, values map[string]any) error
	CheckGuards(ctx context.Context) error
}

// Seat is a conversation's place in the settings under change.
type Seat interface {
	IsMain() bool
	IsBackground() bool
	LeadsDirection() bool
	// StepDown takes it off the directions' leaders.
	StepDown()
	// Unpin takes its pin off, and reports whether it had one.
	Unpin() bool
}

// Profiles is the settings' side: they own the lock every change takes, and the commit.
type Profiles interface {
	// Main is the main conversation in force, from the last good settings when they cannot be read.
	Main(ctx context.Context) string
	// Commit runs f's Change on f's conversation in the settings, then its Save, under the settings' lock.
	Commit(ctx context.Context, id string, f *Filing) error
	// Changed tells the rest of the assistant that the settings changed.
	Changed(ctx context.Context)
	Publish(ctx context.Context)
}

// Conversations is what the rest of the assistant knows of a conversation and keeps for it.
type Conversations interface {
	// Available is an error for a deleted conversation; CheckDeleted is, too, from the deletions w reads guarded.
	Available(ctx context.Context, machine, id string) error
	CheckDeleted(ctx context.Context, w Write, machine, id string) error
	MarkSeen(ctx context.Context, machine, id string)
	ClearCache(ctx context.Context, machine, id string)
	// HandOver gives the open tasks a side conversation follows to the main one.
	HandOver(ctx context.Context, id string)
}

// Directions is the directions' records.
type Directions interface {
	// Direction reports whether id's direction runs outside the assistant; known is false while the records cannot be read.
	Direction(ctx context.Context, id string) (outside, known bool)
	Unavailable() error
	// Finish ends the record of a direction whose leader stepped down.
	Finish(ctx context.Context, id string)
}

// Spaces is the spaces' conversations.
type Spaces interface {
	// EndSpaceConversation ends id's supervision of its space.
	EndSpaceConversation(ctx context.Context, id string) error
	CatalogChanged()
}
