package fleetinventory

import (
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// RecentStartTTL bounds how long a newly started conversation stays overlaid when
	// the node's full sessions.list has not reported it yet.
	RecentStartTTL = 5 * time.Minute
	// recentStartCap bounds the number of retained started conversations in memory.
	recentStartCap = 128
)

type recentStartKey struct {
	machine string
	session string
}

type recentStartEntry struct {
	row       proto.Session
	expiresAt time.Time
}

// RecentStarts retains newly started assistant conversations in memory for a short
// TTL so GET /api/v1/assistant and fleet.sessions publication include them even while
// a node's initial sessions.list is delayed. Real node rows always take precedence
// and clear the temporary entry.
type RecentStarts struct {
	mu  sync.Mutex
	by  map[recentStartKey]recentStartEntry
	ttl time.Duration
}

// Record stores a newly started conversation for machine until ttl elapses or the
// node lists it.
func (r *RecentStarts) Record(machine string, row proto.Session, now time.Time) {
	if r == nil || machine == "" || row.SessionID == "" || !row.Assistant || row.IsDeleted() {
		return
	}
	row.MachineID = machine
	r.mu.Lock()
	defer r.mu.Unlock()
	ttl := r.ttl
	if ttl <= 0 {
		ttl = RecentStartTTL
	}
	if r.by == nil {
		r.by = map[recentStartKey]recentStartEntry{}
	}
	r.pruneLocked(now)
	k := recentStartKey{machine: machine, session: row.SessionID}
	if _, exists := r.by[k]; !exists && len(r.by) >= recentStartCap {
		r.evictOldestLocked()
	}
	r.by[k] = recentStartEntry{row: row, expiresAt: now.Add(ttl)}
}

// Lookup returns a non-expired newly started conversation for machine and sid.
func (r *RecentStarts) Lookup(machine, sid string, now time.Time, sameMachine func(string, string) bool) (proto.Session, bool) {
	if r == nil || machine == "" || sid == "" {
		return proto.Session{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.by) == 0 {
		return proto.Session{}, false
	}
	r.pruneLocked(now)
	for k, e := range r.by {
		if k.session != sid {
			continue
		}
		if k.machine == machine || (sameMachine != nil && sameMachine(k.machine, machine)) {
			row := e.row
			row.MachineID = machine
			return row, true
		}
	}
	return proto.Session{}, false
}

// Forget removes one session (for example when deleted or archived).
func (r *RecentStarts) Forget(machine, sid string) {
	if r == nil || sid == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if machine != "" {
		delete(r.by, recentStartKey{machine: machine, session: sid})
		return
	}
	for k := range r.by {
		if k.session == sid {
			delete(r.by, k)
		}
	}
}

// Merge appends any non-expired newly started rows for machine that are absent from
// list, and drops entries that are now present in list. When sameMachine is nil,
// exact machine string equality is used.
func (r *RecentStarts) Merge(machine string, list []proto.Session, now time.Time, sameMachine func(string, string) bool) []proto.Session {
	if r == nil || machine == "" {
		return list
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.by) == 0 {
		return list
	}
	r.pruneLocked(now)
	if len(r.by) == 0 {
		return list
	}
	listed := make(map[string]bool, len(list))
	for i := range list {
		listed[list[i].SessionID] = true
	}
	var add []proto.Session
	for k, e := range r.by {
		match := k.machine == machine
		if !match && sameMachine != nil {
			match = sameMachine(k.machine, machine)
		}
		if !match {
			continue
		}
		if listed[k.session] {
			delete(r.by, k)
			continue
		}
		row := e.row
		row.MachineID = machine
		add = append(add, row)
	}
	if len(add) == 0 {
		return list
	}
	slices.SortFunc(add, func(a, b proto.Session) int {
		if a.UpdatedAt.Equal(b.UpdatedAt) {
			if a.SessionID < b.SessionID {
				return -1
			}
			if a.SessionID > b.SessionID {
				return 1
			}
			return 0
		}
		if a.UpdatedAt.After(b.UpdatedAt) {
			return -1
		}
		return 1
	})
	return append(list, add...)
}

func (r *RecentStarts) pruneLocked(now time.Time) {
	for k, e := range r.by {
		if !e.expiresAt.After(now) {
			delete(r.by, k)
		}
	}
}

func (r *RecentStarts) evictOldestLocked() {
	var oldestKey recentStartKey
	var oldest time.Time
	first := true
	for k, e := range r.by {
		if first || e.expiresAt.Before(oldest) {
			oldestKey, oldest, first = k, e.expiresAt, false
		}
	}
	if !first {
		delete(r.by, oldestKey)
	}
}
