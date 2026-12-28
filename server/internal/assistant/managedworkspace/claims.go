package managedworkspace

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"
)

// Occupancy owns the claims between admission and linking, and serializes
// dequeue against other releases. The lock order is dequeue, admission, mu.
// Only mu protects the maps. Never call the store or a node while holding it.
type Occupancy struct {
	dequeue     sync.Mutex
	admission   sync.Mutex
	mu          sync.Mutex
	claims      map[Directory]string
	dispatching map[string]bool
	stopped     map[[2]string]bool
	lastQueued  time.Time
}

func NewOccupancy() Occupancy {
	return Occupancy{claims: make(map[Directory]string), dispatching: make(map[string]bool), stopped: make(map[[2]string]bool)}
}

// Directory identifies a workspace on a particular machine.
type Directory struct{ machine, path string }

func At(machine, path string) Directory { return Directory{machine, path} }

func (d Directory) Location() (string, string) { return d.machine, d.path }

// WorkspaceLookup supplies the canonical path and the task occupying it,
// including already-linked agents that no longer need a claim.
type WorkspaceLookup interface {
	WorkspaceOccupant(ctx context.Context, machine, path, except string, isolated bool) (id, title, ownerPath string)
	WorkspaceDirectory(ctx context.Context, machine, path string) Directory
}

// Reserve checks the active links and claims in the same admission as the write.
func (b *Occupancy) Reserve(ctx context.Context, h WorkspaceLookup, machine, path, id string, isolated bool) (owner, title, ownerPath string) {
	b.admission.Lock()
	defer b.admission.Unlock()
	return b.reserve(ctx, h, machine, path, id, isolated)
}

func (b *Occupancy) reserve(ctx context.Context, h WorkspaceLookup, machine, path, id string, isolated bool) (owner, title, ownerPath string) {
	if owner, title, ownerPath = h.WorkspaceOccupant(ctx, machine, path, id, isolated); owner != "" {
		return
	}
	if id != "" {
		dir := h.WorkspaceDirectory(ctx, machine, path)
		b.mu.Lock()
		b.claims[dir] = id
		b.mu.Unlock()
	}
	return
}

// LocalAdmission resolves a checkout and writes its resulting plan fields.
// Node dispatch runs outside local admission. A shared path needs no claim.
type LocalAdmission interface {
	Prepare(context.Context) error
	Target() (machine, path, todo string, isolated, exclusive, dispatched bool)
	Occupied(id, title string) error
	Save(context.Context) error
}

// Admit serializes preparation through persistence. The start releases the
// claim after the link or failure is recorded, even if saving the plan fails.
func (b *Occupancy) Admit(ctx context.Context, h WorkspaceLookup, task LocalAdmission) error {
	b.admission.Lock()
	defer b.admission.Unlock()
	if err := task.Prepare(ctx); err != nil {
		return err
	}
	machine, path, id, isolated, exclusive, dispatched := task.Target()
	if dispatched {
		return nil
	}
	if exclusive {
		if owner, title, _ := b.reserve(ctx, h, machine, path, id, isolated); owner != "" {
			return task.Occupied(owner, title)
		}
	}
	return task.Save(ctx)
}

// Claimant prefers an exact match. Checking a parent may need Git evidence
// from a node, so only the snapshot is taken under mu.
func (b *Occupancy) Claimant(dir Directory, cwd, except string, overlaps func(string) bool) (string, string) {
	claims := b.claimSnapshot()
	if owner := claims[dir]; owner != "" && owner != except {
		return owner, cwd
	}
	for other, owner := range claims {
		if other.machine == dir.machine && owner != except && overlaps(other.path) {
			return owner, other.path
		}
	}
	return "", ""
}

func (b *Occupancy) claimSnapshot() map[Directory]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.claims)
}

func (b *Occupancy) Owns(dir Directory, id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.claims[dir] == id
}

func (b *Occupancy) OtherClaim(machine, except string, usesPath func(string) bool) bool {
	for dir, id := range b.claimSnapshot() {
		if dir.machine == machine && id != except && usesPath(dir.path) {
			return true
		}
	}
	return false
}

func (b *Occupancy) Paths(machine, id string) []string {
	var paths []string
	b.mu.Lock()
	for dir, owner := range b.claims {
		if dir.machine == machine && owner == id {
			paths = append(paths, dir.path)
		}
	}
	b.mu.Unlock()
	slices.Sort(paths)
	return paths
}

func (b *Occupancy) Release(id string) []Directory {
	if id == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var released []Directory
	for dir, owner := range b.claims {
		if owner == id {
			delete(b.claims, dir)
			if dir.machine != "" && dir.path != "" {
				released = append(released, dir)
			}
		}
	}
	return released
}

type StoppedHolder struct{ session, path string }

func Stopped(session, path string) StoppedHolder { return StoppedHolder{session, path} }

// NewlyStopped emits each holder's paths on its transition to stopped.
// An intervening live list makes the next stop observable again.
func (b *Occupancy) NewlyStopped(machine string, ended []StoppedHolder) []string {
	now := make(map[[2]string]bool, len(ended))
	var drain []string
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range ended {
		key := [2]string{machine, h.session}
		now[key] = true
		if !b.stopped[key] {
			drain = append(drain, h.path)
		}
	}
	for key := range b.stopped {
		if key[0] == machine && !now[key] {
			delete(b.stopped, key)
		}
	}
	maps.Copy(b.stopped, now)
	return drain
}
