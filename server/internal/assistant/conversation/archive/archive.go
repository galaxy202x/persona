package archive

import (
	"context"
	"errors"
	"sync"
)

// ErrUnread is an archive that could not be read. It is never taken for an empty one, and nothing is saved over it.
var ErrUnread = errors.New("archived conversations could not be read")

// Archive owns the book of archived conversations. Its lock covers the loading and the replacement of the book, and is
// the innermost: nothing else is taken, and nothing is saved, under it. Every change runs inside a settings commit, whose
// lock orders the changes.
type Archive struct {
	core          Core
	profiles      Profiles
	conversations Conversations
	directions    Directions
	spaces        Spaces

	mu     sync.Mutex
	loaded bool
	book   rows
}

// New is the archive on its providers.
func New(core Core, profiles Profiles, conversations Conversations, directions Directions, spaces Spaces) *Archive {
	return &Archive{core: core, profiles: profiles, conversations: conversations, directions: directions, spaces: spaces}
}

// current is the book, read once. A failed read leaves it unloaded: the next look reads it again.
func (a *Archive) current(ctx context.Context) (rows, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.loaded {
		return a.book, nil
	}
	stored := rows{}
	if st := a.core.Store(); st != nil {
		var err error
		stored, err = readRows(ctx, func(ctx context.Context, key string, out any) error {
			_, err := st.Setting(ctx, key, out)
			return err
		})
		if err != nil {
			a.core.Logf("load archived conversations: %v", err)
			return nil, ErrUnread
		}
	}
	a.book, a.loaded = stored, true
	return stored, nil
}

// Snapshot is the archived conversations now, or ErrUnread.
func (a *Archive) Snapshot(ctx context.Context) (Snapshot, error) {
	book, err := a.current(ctx)
	return Snapshot{book}, err
}

// Has reports whether conversation id is archived; false, too, while the book cannot be read.
func (a *Archive) Has(id string) bool {
	now, _ := a.Snapshot(context.Background())
	return now.Has(id)
}

// Machines is Snapshot.Machines now; known is false while the book cannot be read.
func (a *Archive) Machines() (machines map[string]string, known bool) {
	now, err := a.Snapshot(context.Background())
	if err != nil {
		return nil, false
	}
	return now.Machines(), true
}
