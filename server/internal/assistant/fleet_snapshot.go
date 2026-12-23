package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/proto"
)

func (r *fleetReport) tagsKnown() bool {
	r.mu.RLock()
	known := r.got || r.seedComplete
	r.mu.RUnlock()
	return known
}

func (r *fleetReport) clearUnknownTag(machine string) {
	r.mu.Lock()
	r.unknownTags.Clear(machine)
	r.mu.Unlock()
}

func (s *Service) refreshUnknownTagMachines() {
	r := &s.fleet.rep
	r.mu.Lock()
	refresh := r.unknownTags.Pending(r.got || r.seedComplete)
	r.mu.Unlock()
	for _, mid := range refresh {
		s.sessionsChanged(mid)
	}
}

// seedFleetSessionViews seeds the cache from durable metadata before the first complete snapshot.
func (s *Service) seedFleetSessionViews(ctx context.Context) {
	if !s.fleetOn() {
		return
	}
	r := &s.fleet.rep
	r.mu.RLock()
	ready := r.got || r.seedComplete
	r.mu.RUnlock()
	if ready {
		return
	}
	cfg := s.settings(ctx)
	views, view, _, partial := s.seedBookSessionViews(ctx, cfg)
	if cfg.Main != "" {
		view(cfg.Main, cfg.mainRouteMachine()).Title = mainTitle
	}
	var refresh []string
	r.mu.Lock()
	if !r.got && !r.seedComplete {
		next, tagChanged := fleetinventory.SeedSessionViews(views, r.sessions, partial)
		r.sessions, r.seedComplete = next, !partial // #29441
		r.unknownTags.MarkAll(tagChanged)
	}
	if !fleetinventory.SeedTagRefreshDeferred(ctx) {
		refresh = r.unknownTags.Pending(r.got || r.seedComplete)
	}
	r.mu.Unlock()
	for _, mid := range refresh {
		s.sessionsChanged(mid)
	}
}

// fleetKeepSnapshot updates Fleet's cache during publication and returns its follow-up work.
func (s *Service) fleetKeepSnapshot(snap Snapshot) func() {
	if !s.fleetOn() {
		return nil
	}
	r := &s.fleet.rep
	r.mu.Lock()
	defer r.mu.Unlock()
	if snap.Seq > 0 {
		if snap.Seq <= r.seq {
			return nil
		}
		r.seq = snap.Seq
	}
	oldWork, oldOn, oldLinks, oldQuiet, oldMarks, oldCompleted, oldOrigins := r.work, r.workOn, r.links, r.quiet, r.marks, r.completed, r.originWork
	oldProfile, oldInbox, oldReady := r.profile, r.inbox, r.got && !r.stalePartial
	r.stalePartial = snap.Partial
	var changed []string
	// An empty cache can use provisional views until the first complete report.
	if !snap.Partial || !r.got && len(r.sessions) == 0 {
		views := make(map[string]SessionView, len(snap.Sessions))
		for _, v := range snap.Sessions {
			views[v.SessionID] = v
		}
		changed = fleetinventory.ChangedMachines(r.sessions, views)
		r.sessions, r.got = views, !snap.Partial
	}
	if w := snap.Work; w != nil {
		r.work = make(map[[2]string]proto.WorkState, len(w.Sessions))
		for _, sw := range w.Sessions {
			r.work[[2]string{sw.MachineID, sw.SessionID}] = sw.Work
		}
		r.workOn = w.On
	}
	if t := snap.Todos; t != nil {
		r.links, r.completed, r.quiet, r.originWork = fleetinventory.IndexTodoSnapshot(t)
	}
	if c := snap.Channels; c != nil {
		r.marks = make(map[[2]string][]string, len(c.Marks))
		for _, m := range c.Marks {
			r.marks[[2]string{m.MachineID, m.SessionID}] = m.Channels
		}
		r.turns = make(map[[2]string]time.Time, len(c.Turns))
		for _, t := range c.Turns {
			r.turns[[2]string{t.MachineID, t.SessionID}] = t.Answered
		}
	}
	if snap.Tasks != nil {
		r.tasks = snap.Tasks
	}
	if snap.Profile != nil {
		r.profile = snap.Profile
	}
	if in := snap.Inbox; in != nil {
		r.inbox = map[string]bool{}
		for _, a := range in.Agents {
			r.inbox[a.SessionID] = true
		}
	}
	add := func(mid string) {
		if !slices.Contains(changed, mid) {
			changed = append(changed, mid)
		}
	}
	for _, mid := range r.unknownTags.Pending(r.got || r.seedComplete) {
		add(mid)
	}
	if oldOn != r.workOn || fleetinventory.UnreadInputsChanged(s.agentPrefs().UnreadQuietPolicy().Any(), oldReady, r.got && !r.stalePartial, oldProfile, r.profile, oldInbox, r.inbox) {
		for _, m := range s.fleetMachines() {
			add(m.ID)
		}
	}
	// A todo changed under an origin conversation: refresh the machine hosting that conversation even when the todo has no linked agent or its agent runs on another computer.
	main, mainMachine, profileMachine := "", "", ""
	if p := r.profile; p != nil {
		main, mainMachine, profileMachine = p.Main, p.MainMachineID, p.MachineID
	}
	for _, mid := range fleetinventory.ChangedOriginMachines(oldOrigins, r.originWork, r.sessions, main, mainMachine, profileMachine) {
		add(mid)
	}
	changed, left := fleetinventory.DiffFleetSnapshotMaps(changed, oldWork, r.work, oldLinks, r.links, oldCompleted, r.completed, oldQuiet, r.quiet, oldMarks, r.marks)
	return func() {
		s.quietTasksLeft(left) // before publishing the affected lists
		s.pubMu.Lock()
		// A newer publication may have superseded these phone cards.
		if snap.Seq == 0 || snap.Seq == s.seq {
			s.askOnPhone(snap.Interactions)
		}
		s.pubMu.Unlock()
		for _, mid := range changed {
			s.sessionsChanged(mid)
		}
		go s.deliverAnswers() // answers its Action could not take yet
	}
}

// quietSession: mid/sid works (or worked) for a quiet task: the main conversation hears about it, nothing else does.
func (s *Service) quietSession(mid, sid string) bool {
	r := &s.fleet.rep
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.quiet[[2]string{mid, sid}]
}

// withTask names, on an interaction sent to clients, the task its agent works for (the watch and the cards show it), and the session its agent is folded under, whose chat shows the card, and why (a tab's worker, a side session), and the side session it belongs to when it folds through one, whose chat the card is in (fleet_fold.go).
func (s *Service) withTask(ix proto.Interaction) proto.Interaction {
	r := &s.fleet.rep
	r.mu.RLock()
	l, ok := r.links[[2]string{ix.MachineID, ix.SessionID}]
	r.mu.RUnlock()
	if ok && l.Task {
		ix.TaskTitle = l.Title
	}
	ix = s.resolveInteractionSessionTitleCached(ix)
	ix.FoldedUnderMachineID, ix.FoldedUnder, ix.FoldedAs, ix.FoldedSide = s.foldedUnderWithMachine(ix.MachineID, ix.SessionID)
	return s.withPreparedStaleness(ix)
}

// isInboxAgent: the conversation is an inbox agent's (no "finished" push for it: the draft in the inbox is the result).
func (s *Service) isInboxAgent(sessionID string) bool {
	r := &s.fleet.rep
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.inbox[sessionID]
}

// channelAnsweredPush: the conversation's turn is (or just was) answered in a channel, so the phone's "finished" push leaves it alone. "Just": within the finished push's delay, which is when it looks — not much longer, or the push of the next turn, asked in the app, would be dropped too.
func (s *Service) channelAnsweredPush(session string) bool {
	window := 30*time.Second + s.notifyTimings().doneDelay()
	r := &s.fleet.rep
	r.mu.RLock()
	defer r.mu.RUnlock()
	for k, at := range r.turns {
		if k[1] == session && (at.IsZero() || time.Since(at) < window) {
			return true
		}
	}
	return false
}
