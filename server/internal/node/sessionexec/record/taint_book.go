// Package record holds the pure rules and bounded books of a node session record that the
// node root stateFile and the sessionexec execution home share. It depends only on shared
// contracts and the standard library so the execution home can use it without reaching into
// ordinary node domains.
//
//persona:layer library
package record

import (
	"github.com/nwverse/persona/server/internal/proto"
)

const maxPendingTaintEntries = 512

// PendingTaintBook holds bounded content-taint updates and clears that arrived before a session's
// persisted record was loaded or created. Callers synchronize access under their state mutex.
type PendingTaintBook struct {
	taints  map[string]*proto.ContentTaint
	cleared map[string]bool
}

// Get returns any pending active taint for id.
func (b *PendingTaintBook) Get(id string) *proto.ContentTaint {
	if b == nil || id == "" {
		return nil
	}
	return b.taints[id].Clone()
}

// Delete removes any pending taint or clear tombstone for id.
func (b *PendingTaintBook) Delete(id string) {
	if b == nil || id == "" {
		return
	}
	delete(b.taints, id)
	delete(b.cleared, id)
}

// Record stores a bounded pending taint or clear tombstone for id.
func (b *PendingTaintBook) Record(id string, ct *proto.ContentTaint, clear bool) {
	if b == nil || id == "" {
		return
	}
	if ct.Active() {
		delete(b.cleared, id)
		if b.taints == nil {
			b.taints = map[string]*proto.ContentTaint{}
		}
		if _, exists := b.taints[id]; !exists && len(b.taints) >= maxPendingTaintEntries {
			for k := range b.taints {
				delete(b.taints, k)
				break
			}
		}
		b.taints[id] = proto.MergeContentTaint(b.taints[id], ct)
		return
	}
	if clear {
		delete(b.taints, id)
		if b.cleared == nil {
			b.cleared = map[string]bool{}
		}
		if !b.cleared[id] && len(b.cleared) >= maxPendingTaintEntries {
			for k := range b.cleared {
				delete(b.cleared, k)
				break
			}
		}
		b.cleared[id] = true
	}
}

// Reconcile applies and consumes any pending taint or clear tombstone for id onto (*cur, *cleared).
// Returns true when cur/cleared changed and should be written through to durable storage.
func (b *PendingTaintBook) Reconcile(id string, cur **proto.ContentTaint, cleared *bool) bool {
	if b == nil || id == "" {
		return false
	}
	if b.cleared[id] {
		delete(b.cleared, id)
		if !(*cur).Active() {
			*cleared = true
			return false
		}
		*cur, *cleared = nil, true
		return true
	}
	if pt := b.taints[id]; pt.Active() {
		delete(b.taints, id)
		*cur, *cleared = proto.MergeContentTaint(*cur, pt), false
		return true
	}
	return false
}
