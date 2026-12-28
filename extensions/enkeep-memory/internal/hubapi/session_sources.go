package hubapi

import (
	"context"
	"time"
)

// SessionSource is one items address. Listed distinguishes Hub rows from the
// extension's remembered sessions. Live takes precedence over the history list.
type SessionSource struct {
	Session
	Listed bool
	Live   bool
}

// SessionRootsHub is a Hub that can look up logical roots by session ID.
type SessionRootsHub interface {
	SessionRoots(context.Context, []string) (map[string]string, error)
}

func (s Session) Ref() string { return s.Machine + "/" + s.ID }

func (s SessionSource) ItemsOrigin() ItemsOrigin {
	if !s.Listed {
		return ItemsOrigin{}
	}
	origin := ItemsOrigin{Manager: s.Manager, ExecutionMachine: s.ExecutionMachine, SourceKind: s.SourceKind, Runtime: s.Agent}
	if s.Live && origin.ExecutionMachine == "" {
		origin.ExecutionMachine = s.Machine
	}
	if s.HistoryRuntime != "" {
		origin.Runtime = s.HistoryRuntime
	}
	return origin
}

// SessionSources merges live, historical and remembered rows by the address the
// Hub accepts for items. The live list already projects logical roots. History
// can include their physical segments, so look those up before reading items.
// A bare root ID is usable only with one matching address in the Hub's lists.
// Segments remain at their own address when no listed root can absorb them.
func SessionSources(ctx context.Context, h Hub, live, history, remembered []Session) (rows []SessionSource, aliases map[string]bool) {
	byRef := make(map[string]int, len(live)+len(history))
	for _, s := range live {
		ref := s.Ref()
		if i, ok := byRef[ref]; ok {
			prev := rows[i].Session
			if s.Updated.After(prev.Updated) || s.Updated.Equal(prev.Updated) && s.Rev > prev.Rev {
				rows[i].Session = s
			}
			continue
		}
		byRef[ref] = len(rows)
		rows = append(rows, SessionSource{Session: s, Listed: true, Live: true})
	}
	liveCount := len(rows)
	for _, s := range history {
		ref := s.Ref()
		if i, ok := byRef[ref]; ok {
			// The live row can inherit its start from the active segment.
			rows[i].Started = earlierSessionStart(rows[i].Started, s.Started)
			continue
		}
		byRef[ref] = len(rows)
		rows = append(rows, SessionSource{Session: s, Listed: true})
	}
	listedCount := len(rows)
	for _, s := range remembered {
		if _, ok := byRef[s.Ref()]; !ok {
			byRef[s.Ref()] = len(rows)
			rows = append(rows, SessionSource{Session: s})
		}
	}
	lookup, ok := h.(SessionRootsHub)
	if !ok || liveCount == len(rows) {
		return rows, nil
	}
	ids := make([]string, 0, len(rows)-liveCount)
	for _, s := range rows[liveCount:] {
		ids = append(ids, s.ID)
	}
	roots, err := lookup.SessionRoots(ctx, ids)
	if err != nil || len(roots) == 0 {
		// An older Hub, a missing grant, or a temporary lookup failure
		// leaves the ordinary scoped items route and its refusal handling.
		return rows, nil
	}
	byID := make(map[string]int, listedCount)
	for i, s := range rows[:listedCount] {
		if _, exists := byID[s.ID]; exists {
			byID[s.ID] = -1
		} else {
			byID[s.ID] = i
		}
	}
	aliases = make(map[string]bool, len(roots))
	for _, s := range rows[liveCount:] {
		root := roots[s.ID]
		if root == "" || root == s.ID {
			continue
		}
		if i, ok := byID[root]; ok && i >= 0 && (roots[root] == "" || roots[root] == root) {
			aliases[s.Ref()] = true
			rows[i].Started = earlierSessionStart(rows[i].Started, s.Started)
			if s.Updated.After(rows[i].Updated) {
				rows[i].Updated = s.Updated
			}
		}
	}
	out := rows[:0]
	for _, s := range rows {
		if !aliases[s.Ref()] {
			out = append(out, s)
		}
	}
	return out, aliases
}

func earlierSessionStart(a, b time.Time) time.Time {
	if !b.IsZero() && (a.IsZero() || b.Before(a)) {
		return b
	}
	return a
}
