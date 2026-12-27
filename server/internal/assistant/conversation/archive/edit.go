package archive

import (
	"context"
	"maps"
)

// Edit is a change of the book on its way into a settings commit. Stage it inside the commit's change, and let Save run
// the write. The zero Edit archives nothing.
type Edit struct {
	archive *Archive
	next    rows
	reread  bool // a failed save leaves it unknown what is stored: read the book again, not keep the one in memory
}

// StageEntry archives e on the stored book, which w reads guarded. It fails for an unreadable book and a deleted
// conversation.
func (a *Archive) StageEntry(ctx context.Context, w Write, e Entry) (Edit, error) {
	stored, err := a.stored(ctx, w, e.machine, e.id)
	if err != nil {
		return Edit{}, err
	}
	return Edit{archive: a, next: stored.with(e)}, nil
}

func (a *Archive) stored(ctx context.Context, w Write, machine, id string) (rows, error) {
	stored, err := readRows(ctx, w.ReadGuarded)
	if err != nil {
		return nil, err
	}
	return stored, a.conversations.CheckDeleted(ctx, w, machine, id)
}

// Save runs put with the archive's row beside values, all in one write or none. The edit takes effect once that is saved.
func (e Edit) Save(values map[string]any, put func(values map[string]any) error) error {
	if e.archive == nil {
		return put(values)
	}
	all := make(map[string]any, len(values)+1)
	maps.Copy(all, values)
	all[Key] = e.next
	return e.settle(put(all))
}

// settle puts the edit in effect after a write that saved it, and answers the write's error.
func (e Edit) settle(err error) error {
	a := e.archive
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case err == nil:
		a.book, a.loaded = e.next, true
	case e.reread:
		a.loaded = false
	}
	return err
}

// SaveBeside archives e, on the book as it is in memory, in the write that put runs for values. Its caller has just seen
// the conversation end its role, inside the settings commit.
func (a *Archive) SaveBeside(ctx context.Context, e Entry, values map[string]any, put func(values map[string]any) error) error {
	book, err := a.current(ctx)
	if err != nil {
		return err
	}
	return Edit{archive: a, next: book.with(e)}.Save(values, put)
}
