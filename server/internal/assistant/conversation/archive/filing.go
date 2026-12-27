package archive

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

var (
	ErrMain = i18n.Err("assistant-conversations.archive_main")
	// ErrBackground: the background supervisor is built in and stays listed.
	ErrBackground = i18n.Err("assistant-conversations.archive_background_supervisor")
)

// Filing is one conversation on its way into the archive or out of it, inside a settings commit.
type Filing struct {
	archive     *Archive
	machine, id string
	on          bool
	by          string

	edit            Edit
	changed         bool // the book changes
	ended, unpinned bool // the settings change
}

// Change decides the filing on the settings under change. An error saves nothing.
func (f *Filing) Change(ctx context.Context, seat Seat, w Write) error {
	if f.on && seat.IsMain() {
		return ErrMain
	}
	if f.on && seat.IsBackground() {
		return ErrBackground
	}
	stored, err := f.archive.stored(ctx, w, f.machine, f.id)
	if err != nil {
		return err
	}
	_, was := stored[f.id]
	f.changed = was != f.on
	next := stored
	switch {
	case f.changed && f.on:
		next = stored.with(NewEntry(f.machine, f.id, time.Now().UTC(), f.by))
	case f.changed:
		next = stored.without(f.id)
	}
	f.edit = Edit{archive: f.archive, next: next, reread: true}
	// An old archive restored for the first time must also come back unpinned.
	touched := f.on || was
	f.ended = touched && seat.LeadsDirection()
	f.unpinned = touched && seat.Unpin()
	if !f.ended {
		return nil
	}
	if outside, known := f.archive.directions.Direction(ctx, f.id); !known || outside {
		return f.archive.directions.Unavailable()
	}
	seat.StepDown()
	return nil
}

// ProfileChanged reports whether Save writes the profile too, once Change has decided.
func (f *Filing) ProfileChanged() bool { return f.ended || f.unpinned }

// Save writes what Change decided: the book, and the profile when it changed. A filing that changes nothing still checks
// that what it read is what is stored.
func (f *Filing) Save(ctx context.Context, w Write, profile any) error {
	put := func(values map[string]any) error { return w.Put(ctx, values) }
	switch {
	case f.ProfileChanged():
		return f.edit.Save(map[string]any{settings.ProfileKey: profile}, put)
	case f.changed:
		return f.edit.Save(nil, put)
	default:
		return f.edit.settle(w.CheckGuards(ctx))
	}
}

// Set archives conversation id (on) or brings it back; by is who did it. It reports whether anything changed.
func (a *Archive) Set(ctx context.Context, machine, id string, on bool, by string) (bool, error) {
	if err := a.conversations.Available(ctx, machine, id); err != nil {
		return false, err
	}
	// Preserve the main chat protection even if a fresh settings read fails.
	if on && a.profiles.Main(ctx) == id {
		return false, ErrMain
	}
	f := &Filing{archive: a, machine: machine, id: id, on: on, by: by}
	if err := a.profiles.Commit(ctx, id, f); err != nil {
		return false, err
	}
	if on && !f.ended {
		if err := a.spaces.EndSpaceConversation(ctx, id); err != nil {
			return f.changed, err
		}
	}
	if f.ended {
		a.directions.Finish(context.WithoutCancel(ctx), id)
		a.profiles.Changed(ctx)
	}
	if f.changed || f.unpinned {
		a.spaces.CatalogChanged()
		if f.changed && on {
			a.Archived(ctx, machine, id)
		}
		a.profiles.Publish(ctx)
	}
	return f.changed, nil
}

// Archived is what follows archiving conversation id, once it is saved: it counts as read, its cache goes, the main
// conversation takes over the tasks it followed, and its shares pause.
func (a *Archive) Archived(ctx context.Context, machine, id string) {
	a.conversations.MarkSeen(ctx, machine, id)
	a.conversations.ClearCache(ctx, machine, id)
	a.conversations.HandOver(ctx, id)
	a.pauseShares(ctx, machine, id)
}

// Replaced is Archived for a direction's leader another conversation replaced: that one takes its tasks.
func (a *Archive) Replaced(ctx context.Context, machine, id string) {
	a.conversations.MarkSeen(ctx, machine, id)
	a.conversations.ClearCache(ctx, machine, id)
	a.pauseShares(ctx, machine, id)
	a.spaces.CatalogChanged()
}

func (a *Archive) pauseShares(ctx context.Context, machine, id string) {
	if database, ok := a.core.Store().(*db.DB); ok {
		_, _ = database.PauseConversationShares(context.WithoutCancel(ctx), machine, id, "conversation_archived")
	}
}

// ReopenForMessage brings an archived conversation back when something is sent to it (the user from the app, or another
// conversation), and reports whether it did.
func (a *Archive) ReopenForMessage(machine, id string) bool {
	if !a.Has(id) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	changed, err := a.Set(ctx, machine, id, false, "user")
	if err != nil {
		a.core.Logf("unarchive %s: %v", textfmt.Short(id), err)
	}
	return changed
}
