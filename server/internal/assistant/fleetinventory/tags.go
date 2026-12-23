package fleetinventory

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type deferSeedTagRefreshKey struct{}

// WithDeferredSeedTagRefresh marks ctx so seedFleetSessionViews leaves tag-recovery refreshes
// to the caller's follow-up after locks are released.
func WithDeferredSeedTagRefresh(ctx context.Context) context.Context {
	return context.WithValue(ctx, deferSeedTagRefreshKey{}, true)
}

// SeedTagRefreshDeferred reports whether ctx defers seed-triggered tag refreshes.
func SeedTagRefreshDeferred(ctx context.Context) bool {
	return ctx.Value(deferSeedTagRefreshKey{}) != nil
}

// UnknownTagMachines tracks machines whose published assistant rows omitted "tags" while neither
// a complete snapshot nor a complete book seed had loaded yet, so recovery republishes them even
// if the tag book is empty (#38511).
type UnknownTagMachines struct {
	machines map[string]bool
}

// Mark records machine as needing an authoritative tag republish once tags are known.
func (u *UnknownTagMachines) Mark(machine string) {
	if machine == "" {
		return
	}
	if u.machines == nil {
		u.machines = map[string]bool{}
	}
	u.machines[machine] = true
}

// MarkAll records each non-empty machine in machines.
func (u *UnknownTagMachines) MarkAll(machines []string) {
	for _, mid := range machines {
		u.Mark(mid)
	}
}

// Clear removes machine after an authoritative publication has been delivered.
func (u *UnknownTagMachines) Clear(machine string) {
	delete(u.machines, machine)
}

// Pending returns sorted machine IDs waiting for an authoritative tag republish when ready is true.
func (u *UnknownTagMachines) Pending(ready bool) []string {
	if !ready || len(u.machines) == 0 {
		return nil
	}
	out := make([]string, 0, len(u.machines))
	for mid := range u.machines {
		out = append(out, mid)
	}
	slices.Sort(out)
	return out
}

// ApplyPublishedAssistantTags sets row.Tags for an assistant row and reports whether a published
// row omitted tags because authoritative tags are not yet known (#38511).
func ApplyPublishedAssistantTags(row *proto.Session, tags []string, publish, tagsKnown bool) bool {
	if len(tags) > 0 {
		row.Tags = convtags.RowTags(tags)
		return false
	}
	if publish && tagsKnown {
		empty := []string{}
		row.Tags = &empty
		return false
	}
	row.Tags = nil
	return publish && !tagsKnown
}

// ChangedTagMachines returns sorted machine IDs whose session tag lists differ between old and now.
func ChangedTagMachines(old, now map[string]assistantwire.SessionView) []string {
	var out []string
	add := func(mid string) {
		if mid != "" && !slices.Contains(out, mid) {
			out = append(out, mid)
		}
	}
	for id, v := range now {
		o, ok := old[id]
		if !slices.Equal(o.Tags, v.Tags) {
			add(v.MachineID)
			if ok {
				add(o.MachineID)
			}
		}
	}
	for id, o := range old {
		if _, ok := now[id]; !ok && len(o.Tags) > 0 {
			add(o.MachineID)
		}
	}
	slices.Sort(out)
	return out
}

// SeedSessionViews merges durable book views with cached provisional views, clears stale provisional
// tags once a complete seed (!partial) loads, and returns the next map plus machines with tag diffs.
func SeedSessionViews(
	views map[string]*assistantwire.SessionView,
	cached map[string]assistantwire.SessionView,
	partial bool,
) (map[string]assistantwire.SessionView, []string) {
	seeded := make(map[string]assistantwire.SessionView, len(views))
	for id, v := range views {
		seeded[id] = *v
	}
	next := WithProvisional(seeded, cached)
	if !partial {
		for id, v := range next {
			if _, inSeed := views[id]; !inSeed && len(v.Tags) > 0 {
				v.Tags = nil
				next[id] = v
			}
		}
	}
	return next, ChangedTagMachines(cached, next)
}
