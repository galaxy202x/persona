package assistant

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/managedworkspace"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// newStartSessionID is the id the hub asks a node to start its next Claude session under, so a start whose answer
// never comes back can be reconciled by this exact id instead of a launcher/cwd guess. It is a version-4 UUID, the
// shape Claude Code's --session-id takes (the node generates the same shape itself, node newUUID).
func newStartSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing is not a recoverable runtime condition; the start cannot carry a trustworthy id.
		panic(fmt.Sprintf("assistant: cannot make a start session id: %v", err))
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// knownTodoSessionIDs is every session on machine linked to any todo (open,
// closed, cancelled, released, or dismissed). Recovery and retry adoption must
// never steal a session that belongs to another todo, even after that todo closed.
// Returns false when the todo book could not be read so callers fail closed.
func (s *Service) knownTodoSessionIDs(ctx context.Context, machine string) (map[string]bool, bool) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, false
	}
	eff := s.effectiveBoardMachine(machine)
	var pairs [][2]string
	s.todos.mu.RLock()
	for key := range s.todos.activeBySession {
		pairs = append(pairs, key)
	}
	for _, td := range s.todos.todos {
		for _, a := range td.Agents {
			if a.SessionID != "" {
				pairs = append(pairs, [2]string{a.MachineID, a.SessionID})
			}
		}
	}
	s.todos.mu.RUnlock()
	out := make(map[string]bool)
	for _, p := range pairs {
		if p[0] == machine || s.effectiveBoardMachine(p[0]) == eff {
			out[p[1]] = true
		}
	}
	return out, true
}

// knownBefore supplies the manager's snapshots to both visitor attestation and answer checks.
func (s *Service) knownBefore(ctx context.Context, machine, prebound string) (func(string) (bool, error), error) {
	m, at, cfg := s.canonical(machine), time.Now(), s.settings(ctx)
	todos, read := s.knownTodoSessionIDs(ctx, m)
	origins, noted := s.conversationOrigins()
	return larkxComponent(s).KnownBefore(todos, read, noted, func() ([]proto.Session, bool, bool) {
		return nodeSessionsSnapshot(s, m, nil, false)
	}, func(id string) (bool, error) {
		_, known := origins[id]
		known = known && !(prebound == id && s.origins.holds.Fresh(id))
		known = known || id == cfg.Main || id == cfg.BackgroundSupervisor || s.isRoom(id)
		if st := s.custodyStore(); st != nil {
			r, err := st.Custody(ctx, m, id)
			return known || r != nil && r.UpdatedAt.Before(at), err
		}
		return known, nil
	})
}

// adoptStartedSession finds the session an unanswered start created.
//
// Match the assigned id first. A visitor's session can only be adopted this way.
// For an owner on a node that assigns its own id, try two listings for one new,
// unlinked Persona Agent matching the launcher and directory. Both snapshots
// must be complete. An owner starting the same launcher in that directory by
// hand is indistinguishable from a lost answer on older nodes (#7772).
func (s *Service) adoptStartedSession(ctx context.Context, m Device, launcher, cwd, expectID string, knownIDs map[string]bool, todoID ...string) (proto.Session, bool) {
	wantTodo := ""
	if len(todoID) > 0 {
		wantTodo = todoID[0]
	}
	if larkxComponent(s).AdoptsOnlyByID(ctx, expectID) || s.visitorTodo(ctx, wantTodo) != "" {
		knownIDs = nil // never guess a visitor's thread from a directory, even if the answer was lost
	}
	if knownIDs == nil && expectID == "" {
		return proto.Session{}, false
	}
	// The open-todo exclusion is read once and shared by both list attempts: the reconciliation is one decision
	// about one start, so it must see one consistent set of linked sessions. Failing to read the book fails closed:
	// no heuristic adoption without knowing what the open todos already own.
	var linked map[string]bool
	if expectID == "" {
		var ok bool
		linked, ok = s.knownTodoSessionIDs(ctx, m.ID)
		if !ok {
			return proto.Session{}, false
		}
	}
	// Use m's home directly without extra devices.list RPCs, and only resolve
	// wantAgent lazily when matching a managed Antigravity launcher whose
	// companion row reports launcher="agy".
	dirKey := func(dir string) string { return managedworkspace.HomeDirKey(dir, m.Home, m.HomeReal) }
	wantAgentResolved := false
	wantAgent := ""
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return proto.Session{}, false
			case <-time.After(agentStartAdoptRetry):
			}
		}
		lctx, cancel := context.WithTimeout(ctx, agentStartListTimeout)
		list, err := s.sessions(lctx, m.ID)
		cancel()
		if err != nil {
			return proto.Session{}, false
		}
		if expectID != "" {
			for _, sess := range list {
				if sess.SessionID == expectID {
					return sess, true
				}
			}
			if knownIDs == nil {
				// Without the pre-start snapshot there is no safe heuristic; the next attempt remains exact-only.
				continue
			}
			// The node did not list the expected id (an older node ignores session_id, or its list still lags): load
			// the open-todo book now, lazily, so a new-node exact match never pays for it, then keep the old
			// heuristic without taking a session another open todo already links.
			if linked == nil {
				var ok bool
				linked, ok = s.knownTodoSessionIDs(ctx, m.ID)
				if !ok {
					return proto.Session{}, false
				}
			}
		}
		var best proto.Session
		found := false
		for _, sess := range list {
			launcherMatch := sess.Launcher == launcher
			if !launcherMatch && launcher != "" && sess.Agent == "agy" && (sess.Launcher == "" || sess.Launcher == "agy") {
				if !wantAgentResolved {
					wantAgentResolved = true
					wantAgent = s.models().LauncherAgent(ctx, m.ID, launcher)
				}
				launcherMatch = wantAgent == "agy"
			}
			if knownIDs[sess.SessionID] || !sess.StartedByPersona || sess.Assistant || !launcherMatch ||
				!taskapp.SessionInDir(dirKey, sess, cwd) || sess.UpdatedAt.IsZero() || startfailure.SessionBelongsToOtherTodo(sess, wantTodo, linked) {
				continue
			}
			if time.Since(sess.UpdatedAt) > agentStartAdoptWindow || found && !sess.UpdatedAt.After(best.UpdatedAt) {
				continue
			}
			best, found = sess, true
		}
		if found {
			return best, true
		}
	}
	return proto.Session{}, false
}
