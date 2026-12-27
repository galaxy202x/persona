package records

import (
	"context"
	"maps"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/spacework"
)

// RefuseTake considers all associations, including past owners that are no
// longer resident. Restore the group before judging its brief and steps.
func (w *Window[T]) RefuseTake(ctx context.Context, machine, session string, mu *sync.RWMutex, live *map[string]*T, linked func(*T) bool, hidden func([]string) bool) bool {
	defer w.Pin()()
	holders := map[string]bool{}
	if s := w.state.Load(); s != nil {
		ids, err := s.store.TodoSessionHolders(ctx, machine, session)
		if err != nil {
			return true
		}
		for _, id := range ids {
			if err := w.Ensure(ctx, id); err != nil {
				return true
			}
			holders[id] = true
		}
	}
	mu.RLock()
	for id, t := range *live {
		if linked(t) {
			holders[id] = true
		}
	}
	mu.RUnlock()
	return len(holders) > 0 && hidden(slices.Sorted(maps.Keys(holders)))
}

// SessionRuns reads only the requested sessions, without the book lock.
// Keep both directories if the live and stored associations disagree.
func (w *Window[T]) SessionRuns(ctx context.Context, sessions map[string]bool, mu *sync.RWMutex, live *map[string]*T, agents func(*T, func(string, string, string))) (spacework.Runs, error) {
	var runs spacework.Runs
	if len(sessions) == 0 {
		return runs, nil
	}
	seen := map[[4]string]bool{}
	add := func(session, todo, machine, cwd string) {
		k := [4]string{session, todo, machine, cwd}
		if sessions[session] && !seen[k] {
			seen[k] = true
			runs.Add(session, todo, machine, cwd)
		}
	}
	if s := w.state.Load(); s != nil {
		if err := s.store.VisitTodoSessionDirs(ctx, slices.Collect(maps.Keys(sessions)), add); err != nil {
			return spacework.Runs{}, err
		}
	}
	mu.RLock()
	defer mu.RUnlock()
	for id, t := range *live {
		agents(t, func(session, machine, cwd string) { add(session, id, machine, cwd) })
	}
	return runs, nil
}
