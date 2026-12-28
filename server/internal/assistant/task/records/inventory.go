package records

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/nwverse/persona/server/internal/db"
)

type inventoryReader interface {
	ListTodos(context.Context) ([]db.TodoRow, error)
	ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error)
	ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error)
	ListTodoThreads(context.Context) (map[string]db.TodoThread, error)
	ListTodoSources(context.Context) (map[string]db.TodoSource, error)
}

// Inventory joins the same scoped set across the projections. Only the
// startup caller retains the two ownership indexes.
func Inventory[T any](ctx context.Context, st inventoryReader, makeRow func(db.TodoRow) *T,
	space func(*T, db.TodoSpaceRow), agent func(*T, db.TodoAgentRow),
	supervision func(*T, db.TodoSupervisionRow) bool,
	provenance func(*T, *db.TodoThread, *db.TodoSource)) (map[string]*T, map[[2]string]string, map[string]string, error) {
	rows, err := st.ListTodos(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	spaces, err := st.ListAllTodoSpaces(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	agents, err := st.ListAllTodoAgents(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	threads, err := st.ListTodoThreads(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	sources, err := st.ListTodoSources(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	out := make(map[string]*T, len(rows))
	open := map[string]bool{}
	for _, r := range rows {
		t := makeRow(r)
		out[r.ID] = t
		open[r.ID] = r.DoneAt == nil
		var th *db.TodoThread
		var src *db.TodoSource
		if v, ok := threads[r.ID]; ok {
			th = &v
		}
		if v, ok := sources[r.ID]; ok {
			src = &v
		}
		provenance(t, th, src)
	}
	owners := map[string]string{}
	for _, r := range spaces {
		if t := out[r.TodoID]; t != nil {
			space(t, r)
			owners[db.TodoSpaceKey(r.MachineID, r.Space)] = r.TodoID
		}
	}
	active := map[[2]string]string{}
	for _, r := range agents {
		if t := out[r.TodoID]; t != nil {
			agent(t, r)
			if r.ReleasedAt == nil && r.DismissedAt == nil && open[r.TodoID] {
				active[[2]string{r.MachineID, r.SessionID}] = r.TodoID
			}
		}
	}
	if ledgers, ok := st.(interface {
		ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error)
	}); ok {
		entries, err := ledgers.ListTodoSupervision(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		for _, r := range entries {
			if t := out[r.TodoID]; t != nil && !supervision(t, r) {
				return nil, nil, nil, errors.New("invalid task supervision")
			}
		}
	}
	return out, active, owners, nil
}

// HistoryRows attaches transient brief and stage data without publishing a
// second copy of the inventory. A promoted row always gets the full record.
func HistoryRows[T, B, S any](ctx context.Context, st WindowStore, transient bool, ids []string, rows map[string]*T, decode func(db.TaskBriefRow) *B, attach func(*T, *B, db.TaskBriefHeader, db.TaskBriefTodoRow, *S)) error {
	var full []db.TaskBriefRow
	var headers map[string]db.TaskBriefHeader
	var links []db.TaskBriefTodoRow
	stages := map[string]*S{}
	if transient && HeaderOnly(ctx) {
		// A cold page reads two independent projections for exactly the
		// same IDs. Join them before touching any caller-owned row.
		g, readCtx := errgroup.WithContext(ctx)
		g.Go(func() error {
			var err error
			full, headers, links, err = st.TaskBriefWindow(readCtx, time.Now().Add(-ResidentAge))
			return err
		})
		g.Go(func() error { return st.TodoStagesByID(readCtx, ids, &stages) })
		if err := g.Wait(); err != nil {
			return err
		}
	} else {
		var err error
		full, headers, links, err = st.TaskBriefWindow(ctx, time.Time{})
		if err != nil {
			return err
		}
	}
	byID := map[string]*B{}
	for _, r := range full {
		v := decode(r)
		if v == nil {
			return errors.New("invalid task brief")
		}
		byID[r.ID] = v
	}
	byTodo := map[string]db.TaskBriefTodoRow{}
	for _, l := range links {
		if _, ok := headers[l.BriefID]; !ok && byID[l.BriefID] == nil {
			return errors.New("missing task brief")
		}
		byTodo[l.TodoID] = l
	}
	if !transient || !HeaderOnly(ctx) {
		if err := st.TodoStagesByID(ctx, ids, &stages); err != nil {
			return err
		}
	}
	for id, t := range rows {
		l := byTodo[id]
		attach(t, byID[l.BriefID], headers[l.BriefID], l, stages[id])
	}
	return nil
}

type settings interface {
	PutSetting(context.Context, string, any) error
	Setting(context.Context, string, any) (bool, error)
}

// LoadStagesLocked drops the book lock during both the read and the wait.
// A partial decode belongs only to the reader. Publish under the book lock
// before releasing waiters, and always return with the caller's lock held.
func LoadStagesLocked[T any](ctx context.Context, gate *InventoryLoad, mu *sync.Mutex, loaded *bool, stages *map[string]T, st settings, logf func(string, ...any)) bool {
	mu.Unlock()
	defer mu.Lock()
	_, err := LoadOnce(ctx, gate, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return *loaded
	}, func(ctx context.Context) error {
		var next map[string]T
		if st != nil {
			if err := ReadStages(ctx, st, &next); err != nil {
				logf("todo stages: read failed")
				return err
			}
		}
		if next == nil {
			next = make(map[string]T)
		}
		mu.Lock()
		*stages, *loaded = next, true
		mu.Unlock()
		return nil
	})
	return err == nil
}

func ReadStages[T any](ctx context.Context, st settings, out *map[string]T) error {
	if w, ok := st.(WindowStore); ok {
		ids := db.SelectedTodoIDs(ctx)
		var err error
		if ids == nil {
			ids, err = w.ResidentTodoIDs(ctx, time.Now().Add(-ResidentAge))
		}
		if err != nil {
			return err
		}
		return w.TodoStagesByID(ctx, ids, out)
	}
	_, err := st.Setting(ctx, db.TodoStagesKey, out)
	return err
}

func SaveStage[T any](ctx context.Context, st settings, id string, values map[string]T, extra map[string]any) error {
	if w, ok := st.(WindowStore); ok {
		var value any
		if v, ok := values[id]; ok {
			value = v
		}
		return w.PutTodoStage(ctx, id, value, extra)
	}
	if len(extra) > 0 {
		extra[db.TodoStagesKey] = values
		return st.(interface {
			PutSettings(context.Context, map[string]any) error
		}).PutSettings(ctx, extra)
	}
	return st.PutSetting(ctx, db.TodoStagesKey, values)
}

func AttachObservations[T, O any](ctx context.Context, rows map[string]*T, needs func(*T) bool, read func(context.Context) (map[string][]O, error), apply func(*T, []O)) error {
	for _, t := range rows {
		if !needs(t) {
			continue
		}
		entries, err := read(ctx)
		if err != nil {
			return err
		}
		for id, r := range entries {
			if task := rows[id]; task != nil {
				apply(task, r)
			}
		}
		break
	}
	return nil
}

// ExtraSteps keeps the same hierarchy when an entire family is cold.
func ExtraSteps[T any](rows []T, parent func(T) string, id func(T) string, mark func(*T)) {
	parents := map[string]bool{}
	for _, r := range rows {
		if p := parent(r); p != "" {
			parents[p] = true
		}
	}
	for i, r := range rows {
		if parents[id(r)] {
			mark(&rows[i])
		}
	}
}

func ForgetLink[L, B any](links map[string]L, briefs map[string]*B, id string, key func(L) string) {
	brief := key(links[id])
	delete(links, id)
	if brief == "" {
		return
	}
	for _, l := range links {
		if key(l) == brief {
			return
		}
	}
	delete(briefs, brief)
}

func SelectedIDs[T any](rows map[string]*T) []string { return slices.Collect(maps.Keys(rows)) }

// DueRounds snapshots the keys and round timestamps while the caller holds
// the book lock. Recheck the timestamps after loading the tasks.
func DueRounds[A any](asks map[string]*A, due func(*A) bool, at func(*A) time.Time) ([]string, map[string]time.Time) {
	seen := map[string]time.Time{}
	for id, a := range asks {
		if due(a) {
			seen[id] = at(a)
		}
	}
	return slices.Sorted(maps.Keys(seen)), seen
}

// SameStoredTime compares both snapshots at PostgreSQL timestamp precision.
func SameStoredTime(a, b time.Time) bool {
	return a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}
