package extension

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
)

// RetiredBackfillFacts are the persisted facts the one-time backfill reads
// before writing the row a removed default-on built-in would have had. They are
// built by the store from one transaction and read only by the pure decision.
type RetiredBackfillFacts struct {
	evidence  bool
	switchOff bool
	moduleOff bool
	occupied  bool
	retained  bool
	stopShell bool
}

// NewRetiredBackfillFacts assembles the six facts the backfill decision needs.
func NewRetiredBackfillFacts(evidence, switchOff, moduleOff, occupied, retained, stopShell bool) RetiredBackfillFacts {
	return RetiredBackfillFacts{
		evidence: evidence, switchOff: switchOff, moduleOff: moduleOff,
		occupied: occupied, retained: retained, stopShell: stopShell,
	}
}

// RetiredBackfillShouldWrite is the single decision for the one-time missing-row
// backfill. It writes only for a server that really ran the default-on built-in
// and where no owner choice, module switch, slot occupant or uninstall trace
// forbids the row. Evidence that cannot be read is an error from the store, not
// a decision here; the next start retries.
func RetiredBackfillShouldWrite(f RetiredBackfillFacts) bool {
	return f.evidence && !f.switchOff && !f.moduleOff && !f.occupied && !f.retained && !f.stopShell
}

// RetiredBuiltinBackfillStore is the persistence seam the registry uses before
// Load reads its rows. The production implementation is *db.DB; a store that
// does not implement it (an in-memory test registry) simply skips the step.
type RetiredBuiltinBackfillStore interface {
	// BackfillRetiredBuiltin writes the missing built-in row for id in one
	// transaction when the evidence and all guards allow it. moduleOff carries
	// the registry's effective module hold. It returns written=false, nil when
	// no row was due (no evidence or a guard blocked it).
	BackfillRetiredBuiltin(ctx context.Context, id string, manifest json.RawMessage, moduleOff bool) (written bool, err error)
}

var (
	retiredBuiltinsMu sync.RWMutex
	retiredBuiltins   = map[string]json.RawMessage{}
)

// SetRetiredBuiltinManifests replaces the composition-provided data list of
// frozen last manifests (id -> manifest). It is a data seam, not a built-in
// program registration: there is no runner, so it deliberately does not use
// builtinext.RegisterStandard. Composition init calls it once.
func SetRetiredBuiltinManifests(manifests map[string]json.RawMessage) {
	retiredBuiltinsMu.Lock()
	defer retiredBuiltinsMu.Unlock()
	retiredBuiltins = make(map[string]json.RawMessage, len(manifests))
	for id, manifest := range manifests {
		retiredBuiltins[id] = append(json.RawMessage(nil), manifest...)
	}
}

// RetiredBuiltinIDs returns the registered ids in sorted order.
func RetiredBuiltinIDs() []string {
	retiredBuiltinsMu.RLock()
	defer retiredBuiltinsMu.RUnlock()
	ids := make([]string, 0, len(retiredBuiltins))
	for id := range retiredBuiltins {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// RetiredBuiltinManifest returns the frozen manifest for id and whether one is
// registered.
func RetiredBuiltinManifest(id string) (json.RawMessage, bool) {
	retiredBuiltinsMu.RLock()
	defer retiredBuiltinsMu.RUnlock()
	manifest, ok := retiredBuiltins[id]
	if !ok {
		return nil, false
	}
	return append(json.RawMessage(nil), manifest...), true
}

// retiredPresence is the build/switch state of one retired id at Load time.
type retiredPresence struct {
	compiled  bool // this build still compiles and registers (or held) the built-in
	moduleOff bool // the registry holds the slot off
}

// backfillRetiredBuiltins writes the row a removed default-on built-in would
// have had, before Load reads the plugins table, so the normal dormant/orphan
// path and the official package takeover (#45088) handle it unchanged. A failure
// is logged and retried at the next start; it never fails Load.
func (r *Registry) backfillRetiredBuiltins(ctx context.Context, store RetiredBuiltinBackfillStore) {
	for _, id := range RetiredBuiltinIDs() {
		manifest, ok := RetiredBuiltinManifest(id)
		if !ok {
			continue
		}
		r.mu.Lock()
		hold := r.moduleHolds[id]
		_, registered := r.extensions[id]
		present := retiredPresence{
			compiled:  registered || hold.compiled || hold.builtin != nil,
			moduleOff: hold.off,
		}
		r.mu.Unlock()
		// A built-in still compiled in this build is entirely inert: today's
		// behaviour must not change on a full build.
		if present.compiled {
			continue
		}
		written, err := store.BackfillRetiredBuiltin(ctx, id, manifest, present.moduleOff)
		if err != nil {
			r.logf("retired built-in %s backfill skipped: %v", id, err)
			continue
		}
		if written {
			r.logf("retired built-in %s: restored the row it would have had for takeover", id)
		}
	}
}
