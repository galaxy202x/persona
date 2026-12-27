package fleetinventory

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ChangedMachines returns machines whose session list needs to be refreshed.
func ChangedMachines(old, now map[string]assistantwire.SessionView) []string {
	var out []string
	add := func(mid string) {
		if !slices.Contains(out, mid) {
			out = append(out, mid)
		}
	}
	for id, v := range now {
		o, ok := old[id]
		if !ok || !SameListView(o, v) {
			add(v.MachineID)
			if ok {
				add(o.MachineID)
			}
		}
	}
	for id, o := range old {
		if _, ok := now[id]; !ok {
			add(o.MachineID)
		}
	}
	return out
}

// SameListView compares the fields that drive session list refreshes for a matched session ID.
// Direction changes are published by the direction tree.
func SameListView(a, b assistantwire.SessionView) bool {
	return a.MachineID == b.MachineID && a.Title == b.Title && a.Archived == b.Archived && a.ListedInAgents == b.ListedInAgents &&
		a.Origin == b.Origin && a.OriginRef == b.OriginRef && a.OpenedBy == b.OpenedBy && a.Supervising == b.Supervising && a.UpdatesPausedCount == b.UpdatesPausedCount &&
		(a.Direction != nil) == (b.Direction != nil) &&
		slices.Equal(a.Tags, b.Tags) && slices.Equal(a.Queued, b.Queued) &&
		slices.EqualFunc(a.Undelivered, b.Undelivered, sameUndelivered) && sameModelPick(a.ModelPick, b.ModelPick)
}

// UnreadInputsChanged reports whether a snapshot changed what the lists' Unread projection reads of it, so every list
// is told again: the supervised tasks' quiet Unread, read with no rule on, and, only while an opt-in quiet rule is on
// (rulesOn), the readiness, profile protection and inbox ownership AssistantProtected reads. With every rule off no
// row reads them, and a list told again unchanged is a whole list copied for nothing.
func UnreadInputsChanged(rulesOn, oldReady, ready bool, old, cur *assistantwire.Profile, oldInbox, inbox map[string]bool) bool {
	if (old != nil && old.SupervisedTasksQuietUnread) != (cur != nil && cur.SupervisedTasksQuietUnread) {
		return true
	}
	return rulesOn && (oldReady != ready || ProfileProtectionChanged(old, cur) || InboxChanged(oldInbox, inbox))
}

// ProfileProtectionChanged reports whether profile fields governing Unread quiet/protection rules changed.
func ProfileProtectionChanged(old, cur *assistantwire.Profile) bool {
	if old == cur {
		return false
	}
	if old == nil || cur == nil {
		return true
	}
	samePtr := func(a, b *string) bool {
		return a == b || (a != nil && b != nil && *a == *b)
	}
	return old.Main != cur.Main ||
		old.SupervisedTasksQuietUnread != cur.SupervisedTasksQuietUnread ||
		!samePtr(old.BackgroundSupervisor, cur.BackgroundSupervisor) ||
		!slices.Equal(old.PinnedConversations, cur.PinnedConversations)
}

// InboxChanged reports whether the set of inbox-owned agent session IDs changed.
func InboxChanged(old, cur map[string]bool) bool {
	if len(old) != len(cur) {
		return true
	}
	for k, v := range cur {
		if old[k] != v {
			return true
		}
	}
	return false
}

func sameModelPick(a, b *proto.ModelPick) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func sameUndelivered(a, b proto.UndeliveredMessage) bool {
	sameNext := a.NextAt == b.NextAt || a.NextAt != nil && b.NextAt != nil && a.NextAt.Equal(*b.NextAt)
	return a.ID == b.ID && a.Text == b.Text && a.Images == b.Images && a.State == b.State &&
		a.Attempts == b.Attempts && a.Error == b.Error && a.DeleteOnly == b.DeleteOnly && a.Queued == b.Queued &&
		a.Computer == b.Computer && a.Reason == b.Reason && a.Ahead == b.Ahead && a.Behind == b.Behind &&
		a.BlockedBy == b.BlockedBy && a.Blocker == b.Blocker && a.BackgroundTasksCount == b.BackgroundTasksCount &&
		a.At.Equal(b.At) && a.Since.Equal(b.Since) && a.Deadline.Equal(b.Deadline) && sameNext &&
		slices.EqualFunc(a.BackgroundTasks, b.BackgroundTasks, func(a, b proto.BlockingBackgroundTask) bool {
			return a.Description == b.Description && a.StartedAt.Equal(b.StartedAt)
		})
}

// WithProvisional is seeded, the session views read from durable metadata before the first complete snapshot, with
// the cached views of the sessions it does not know kept: a partial snapshot's provisional views stay until a complete
// report replaces them, and a later seed still improves the views an earlier one made (#29441).
func WithProvisional(seeded, cached map[string]assistantwire.SessionView) map[string]assistantwire.SessionView {
	for id, v := range cached {
		if _, ok := seeded[id]; !ok {
			seeded[id] = v
		}
	}
	return seeded
}

// DiffFleetSnapshotMaps appends machines whose work, links, completion, quiet, or channel marks changed
// between the old and new snapshot maps, and returns sessions that left an open task link.
func DiffFleetSnapshotMaps(
	changed []string,
	oldWork, newWork map[[2]string]proto.WorkState,
	oldLinks, newLinks map[[2]string]assistantwire.TodoLink,
	oldCompleted, newCompleted map[[2]string]assistantwire.TodoLink,
	oldQuiet, newQuiet map[[2]string]bool,
	oldMarks, newMarks map[[2]string][]string,
) ([]string, []assistantwire.SessionRef) {
	add := func(mid string) {
		if !slices.Contains(changed, mid) {
			changed = append(changed, mid)
		}
	}
	for k, w := range newWork {
		if o, ok := oldWork[k]; !ok || !sameJSON(o, w) {
			add(k[0])
		}
	}
	for k := range oldWork {
		if _, ok := newWork[k]; !ok {
			add(k[0])
		}
	}
	for k, l := range newLinks {
		if o, ok := oldLinks[k]; !ok || o != l {
			add(k[0])
		}
	}
	var left []assistantwire.SessionRef
	for k, o := range oldLinks {
		if l, ok := newLinks[k]; !ok || l.TodoID != o.TodoID {
			add(k[0])
			left = append(left, assistantwire.SessionRef{MachineID: k[0], SessionID: k[1]})
		}
	}
	for k, l := range newCompleted {
		if o, ok := oldCompleted[k]; !ok || o != l {
			add(k[0])
		}
	}
	for k := range oldCompleted {
		if _, ok := newCompleted[k]; !ok {
			add(k[0])
		}
	}
	for k := range newQuiet {
		if !oldQuiet[k] {
			add(k[0])
		}
	}
	for k := range oldQuiet {
		if !newQuiet[k] {
			add(k[0])
		}
	}
	for k, v := range newMarks {
		if !slices.Equal(oldMarks[k], v) {
			add(k[0])
		}
	}
	for k := range oldMarks {
		if _, ok := newMarks[k]; !ok {
			add(k[0])
		}
	}
	return changed, left
}

func sameJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// IndexWorkSnapshot indexes a WorkReport's sessions and active flag.
func IndexWorkSnapshot(w *assistantwire.WorkReport) (map[[2]string]proto.WorkState, bool) {
	work := make(map[[2]string]proto.WorkState, len(w.Sessions))
	for _, sw := range w.Sessions {
		work[[2]string{sw.MachineID, sw.SessionID}] = sw.Work
	}
	return work, w.On
}

// IndexChannelSnapshot indexes a ChannelsReport's source marks and answer times.
func IndexChannelSnapshot(c *assistantwire.ChannelsReport) (map[[2]string][]string, map[[2]string]time.Time) {
	marks := make(map[[2]string][]string, len(c.Marks))
	for _, m := range c.Marks {
		marks[[2]string{m.MachineID, m.SessionID}] = m.Channels
	}
	turns := make(map[[2]string]time.Time, len(c.Turns))
	for _, t := range c.Turns {
		turns[[2]string{t.MachineID, t.SessionID}] = t.Answered
	}
	return marks, turns
}

// IndexInboxAgents indexes an InboxReport's agent session IDs.
func IndexInboxAgents(in *assistantwire.InboxReport) map[string]bool {
	inbox := make(map[string]bool, len(in.Agents))
	for _, a := range in.Agents {
		inbox[a.SessionID] = true
	}
	return inbox
}

// SeedTodoLinks merges a durable todo report into fleet report maps before the first complete snapshot arrives.
// It returns true when it seeded the maps (when none were populated yet) and leaves existing snapshot data untouched.
func SeedTodoLinks(
	t *assistantwire.TodoReport,
	links, completed map[[2]string]assistantwire.TodoLink,
	quiet map[[2]string]bool,
	origins map[string]proto.WorkState,
) (
	map[[2]string]assistantwire.TodoLink,
	map[[2]string]assistantwire.TodoLink,
	map[[2]string]bool,
	map[string]proto.WorkState,
	bool,
) {
	if t == nil || links != nil || completed != nil || quiet != nil || origins != nil {
		return links, completed, quiet, origins, false
	}
	nextLinks, nextCompleted, nextQuiet, nextOrigins := IndexTodoSnapshot(t)
	return nextLinks, nextCompleted, nextQuiet, nextOrigins, true
}

// IndexTodoSnapshot indexes a TodoReport's links, completed links, quiet set, and origin counts.
func IndexTodoSnapshot(t *assistantwire.TodoReport) (
	links map[[2]string]assistantwire.TodoLink,
	completed map[[2]string]assistantwire.TodoLink,
	quiet map[[2]string]bool,
	origins map[string]proto.WorkState,
) {
	links = make(map[[2]string]assistantwire.TodoLink, len(t.Links))
	for _, l := range t.Links {
		links[[2]string{l.MachineID, l.SessionID}] = l
	}
	completed = make(map[[2]string]assistantwire.TodoLink, len(t.Completed))
	for _, l := range t.Completed {
		completed[[2]string{l.MachineID, l.SessionID}] = l
	}
	quiet = make(map[[2]string]bool, len(t.Quiet))
	for _, q := range t.Quiet {
		quiet[[2]string{q.MachineID, q.SessionID}] = true
	}
	return links, completed, quiet, t.Origins
}

type ownerProfileKey struct{}

// ProfileSeedContext lets the full owner's default conversation list use the
// session book before task links arrive. Scoped views keep their usual checks.
func ProfileSeedContext(ctx context.Context, full bool, extension, space string) context.Context {
	if !full || extension != "" || space != "" {
		return ctx
	}
	return context.WithValue(ctx, ownerProfileKey{}, true)
}

// SeedLinksNow leaves absent link maps unset for the next publisher. Never
// replace an unknown link set with an authoritative empty one.
func SeedLinksNow(ctx context.Context, loaded func() bool) bool {
	return ctx.Value(ownerProfileKey{}) == nil || loaded()
}
