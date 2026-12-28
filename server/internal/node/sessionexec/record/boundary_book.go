package record

import (
	"github.com/nwverse/persona/server/internal/proto"
)

const maxPendingBoundaryEntries = 512

// PendingBoundaryBook holds bounded structured boundary constraints that arrived before a
// session's persisted record was loaded or created. Callers synchronize access under their state mutex.
type PendingBoundaryBook struct {
	entries map[string]*proto.BoundaryConstraints
}

// Get returns any pending active boundary constraints for id.
func (b *PendingBoundaryBook) Get(id string) *proto.BoundaryConstraints {
	if b == nil || id == "" {
		return nil
	}
	return b.entries[id].Clone()
}

// Delete removes any pending boundary entry for id.
func (b *PendingBoundaryBook) Delete(id string) {
	if b == nil || id == "" {
		return
	}
	delete(b.entries, id)
}

// Record stores or monotonically merges active boundary constraints for id until a session row exists.
func (b *PendingBoundaryBook) Record(id string, bc *proto.BoundaryConstraints) {
	if b == nil || id == "" || !bc.Active() {
		return
	}
	if b.entries == nil {
		b.entries = map[string]*proto.BoundaryConstraints{}
	}
	if _, exists := b.entries[id]; !exists && len(b.entries) >= maxPendingBoundaryEntries {
		return
	}
	b.entries[id] = proto.MergeBoundaryConstraints(b.entries[id], bc)
}

// Reconcile merges any pending boundary constraints for id into cur and clears the pending entry.
// It returns true when cur changed and should be persisted back to the hub.
func (b *PendingBoundaryBook) Reconcile(id string, cur **proto.BoundaryConstraints) bool {
	if b == nil || id == "" {
		return false
	}
	pending, ok := b.entries[id]
	if !ok {
		return false
	}
	delete(b.entries, id)
	if !pending.Active() {
		return false
	}
	merged := proto.MergeBoundaryConstraints(*cur, pending)
	if merged.Equal(*cur) {
		return false
	}
	*cur = merged
	return true
}
