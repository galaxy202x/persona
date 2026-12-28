package todoids

import (
	"cmp"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// MergeSharedBlockers merges per-manager shared_blockers arrays into one sorted JSON array.
func MergeSharedBlockers(all []json.RawMessage) (json.RawMessage, bool) {
	if len(all) == 0 {
		return nil, false
	}
	var valid [][]assistantwire.TodoSharedBlocker
	var first json.RawMessage
	for _, raw := range all {
		var list []assistantwire.TodoSharedBlocker
		if json.Unmarshal(raw, &list) != nil || len(list) == 0 {
			continue
		}
		if first == nil {
			first = raw
		}
		valid = append(valid, list)
	}
	switch len(valid) {
	case 0:
		return nil, false
	case 1:
		return first, true
	}
	type group struct {
		entry assistantwire.TodoSharedBlocker
		todos map[wireids.TodoID]bool
	}
	groups := map[string]*group{}
	for _, list := range valid {
		for _, item := range list {
			if item.Key == "" {
				continue
			}
			g := groups[item.Key]
			if g == nil {
				g = &group{entry: item, todos: map[wireids.TodoID]bool{}}
				groups[item.Key] = g
			} else if item.TargetTodoID != "" && g.entry.TargetTodoID == "" {
				g.entry = item
			} else if (item.TargetTodoID != "") == (g.entry.TargetTodoID != "") &&
				item.Label != "" && (g.entry.Label == "" || item.Label < g.entry.Label) {
				g.entry.Label, g.entry.TargetStatus = item.Label, item.TargetStatus
			}
			for _, id := range item.TodoIds {
				if id != "" {
					g.todos[id] = true
				}
			}
		}
	}
	var merged []assistantwire.TodoSharedBlocker
	for _, g := range groups {
		if len(g.todos) < 2 {
			continue
		}
		ids := make([]wireids.TodoID, 0, len(g.todos))
		for id := range g.todos {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		g.entry.TodoIds = ids
		g.entry.Count = len(ids)
		merged = append(merged, g.entry)
	}
	if len(merged) == 0 {
		return nil, false
	}
	slices.SortFunc(merged, func(a, b assistantwire.TodoSharedBlocker) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Key, b.Key))
	})
	b, err := json.Marshal(merged)
	return b, err == nil
}
