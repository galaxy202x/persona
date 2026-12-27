package archive

import (
	"context"
	"maps"
	"time"
)

// Key is the settings row of the archived conversations. Only this package reads and writes it in the assistant
// (archguard's TestConversationArchiveHasOneOwner).
const Key = "assistant.archived"

// record is one archived conversation, as stored.
type record struct {
	MachineID string    `json:"machine_id"`
	At        time.Time `json:"at"`
	By        string    `json:"by"` // user | assistant
}

// rows is the book by session id. It is replaced whole and never changed, so a Snapshot needs no copy.
type rows map[string]*record

func (r rows) with(e Entry) rows {
	next := make(rows, len(r)+1)
	maps.Copy(next, r)
	next[e.id] = &record{MachineID: e.machine, At: e.at, By: e.by}
	return next
}

func (r rows) without(id string) rows {
	next := maps.Clone(r)
	delete(next, id)
	return next
}

// Entry is one conversation to archive. The zero Entry names none and is not archived.
type Entry struct {
	machine, id string
	at          time.Time
	by          string
}

// NewEntry archives conversation id on machine; by is who does it (user | assistant).
func NewEntry(machine, id string, at time.Time, by string) Entry {
	return Entry{machine: machine, id: id, at: at, by: by}
}

// Snapshot is the archived conversations at one moment. The zero Snapshot has none: what an unreadable book gives beside
// its error.
type Snapshot struct{ rows rows }

// Has reports whether conversation id is archived.
func (s Snapshot) Has(id string) bool { return s.rows[id] != nil }

// Machines is each archived conversation's machine, by session id, in a map of the caller's own.
func (s Snapshot) Machines() map[string]string {
	out := make(map[string]string, len(s.rows))
	for id, r := range s.rows {
		if r != nil {
			out[id] = r.MachineID
		}
	}
	return out
}

// Read is the book as read stores it, for a check inside a commit that guards the row it read.
func Read(ctx context.Context, read func(ctx context.Context, key string, out any) error) (Snapshot, error) {
	stored, err := readRows(ctx, read)
	return Snapshot{stored}, err
}

func readRows(ctx context.Context, read func(ctx context.Context, key string, out any) error) (rows, error) {
	stored := rows{}
	if err := read(ctx, Key, &stored); err != nil {
		return nil, err
	}
	if stored == nil {
		stored = rows{}
	}
	return stored, nil
}
