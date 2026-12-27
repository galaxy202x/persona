package records

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Membership indexes are only populated for resident rows.
func Membership(m *map[string]map[string]struct{}, key, id string, add bool) {
	if !add {
		delete((*m)[key], id)
		if len((*m)[key]) == 0 {
			delete(*m, key)
		}
		return
	}
	if *m == nil {
		*m = map[string]map[string]struct{}{}
	}
	if (*m)[key] == nil {
		(*m)[key] = map[string]struct{}{}
	}
	(*m)[key][id] = struct{}{}
}

func Neighbors[T any](rows map[string]*T, id, parent string, children map[string]struct{}) map[string]bool {
	ids := map[string]bool{id: true}
	for child := range children {
		ids[child] = true
	}
	if parent != "" && rows[parent] != nil {
		ids[parent] = true
	}
	return ids
}

func Related[T any](rows map[string]*T, idx map[string]map[string]struct{}, id string, t *T, keysOf func(*T) []string, added map[string]bool, visit func(*T)) {
	seen, visited := map[string]bool{}, map[string]bool{id: true}
	for keys := keysOf(t); len(keys) > 0; {
		key := keys[len(keys)-1]
		keys = keys[:len(keys)-1]
		if seen[key] {
			continue
		}
		seen[key] = true
		for next := range idx[key] {
			if visited[next] {
				continue
			}
			visited[next] = true
			if rel := rows[next]; rel != nil {
				if !added[next] {
					added[next] = true
					visit(rel)
				}
				keys = append(keys, keysOf(rel)...)
			}
		}
	}
}

// Continuations stops on missing, cyclic or cross-brief references.
func Continuations[L any](id string, links map[string]L, ref func(L) (string, string)) []string {
	out := []string{id}
	brief, parent := ref(links[id])
	seen := map[string]bool{id: true}
	for brief != "" && parent != "" && !seen[parent] {
		other, next := ref(links[parent])
		if other != brief {
			break
		}
		out = append(out, parent)
		seen[parent] = true
		parent = next
	}
	slices.Reverse(out)
	return out
}

func BriefMembers[L any](id string, links map[string]L, key func(L) string) map[string]L {
	out := map[string]L{}
	for todo, l := range links {
		if id != "" && key(l) == id {
			out[todo] = l
		}
	}
	return out
}

// IndexBriefs includes request-local links for permission checks and lineage.
// A newer resident link wins if a write promoted the row during the read.
func IndexBriefs[L any](of map[string]string, on map[string]map[string]L, convs map[string][]string, id, key string, l L, refs func() []string) {
	if key == "" || of[id] != "" {
		return
	}
	of[id] = key
	if on[key] == nil {
		on[key] = map[string]L{}
		if cs := refs(); len(cs) > 0 {
			convs[key] = cs
		}
	}
	on[key][id] = l
}

func Conversations[R, E any](conversation string, request *R, events []E, via func(*R) (string, []string), source func(E) (string, *R)) []string {
	var out []string
	add := func(c string) {
		if c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	include := func(r *R) {
		if r == nil {
			return
		}
		c, path := via(r)
		add(c)
		for _, v := range path {
			add(v)
		}
	}
	add(conversation)
	include(request)
	for _, ev := range events {
		by, r := source(ev)
		add(by)
		include(r)
	}
	return out
}

func Lineage[L, S any](id string, links map[string]L, sort func([]string, map[string]L), prev func(L) (string, string), step func(string) (S, bool), join func(*S, string, bool, string, string)) []S {
	if len(links) == 0 {
		return nil
	}
	ids := slices.Collect(maps.Keys(links))
	sort(ids, links)
	by, reason := map[string]string{}, map[string]string{}
	for _, todo := range ids {
		parent, why := prev(links[todo])
		if parent != "" && by[parent] == "" {
			by[parent], reason[parent] = todo, why
		}
	}
	out := make([]S, 0, len(ids))
	for _, todo := range ids {
		s, ok := step(todo)
		if !ok {
			continue
		}
		parent, _ := prev(links[todo])
		join(&s, parent, todo == id, by[todo], reason[todo])
		out = append(out, s)
	}
	return out
}

func LatestWorker[A any](agents []A, facts func(A) (string, time.Time)) *A {
	var latest *A
	var at time.Time
	for i, a := range agents {
		source, linked := facts(a)
		if source != "review" && (latest == nil || linked.After(at)) {
			latest, at = &agents[i], linked
		}
	}
	return latest
}

// InventoryLoad serializes publication without holding the book lock during I/O.
type InventoryLoad struct {
	mu          sync.Mutex
	active      *attempt
	retryAt     time.Time
	slowFailure error
}

type attempt struct {
	done chan struct{}
	err  error
}

type optionalInventoryKey struct{}

// OptionalInventory allows read-only enrichment to yield to a concurrent cold
// load. Never use it for visibility checks or mutations.
func OptionalInventory(ctx context.Context) context.Context {
	return context.WithValue(ctx, optionalInventoryKey{}, true)
}

var ErrInventoryBusy = errors.New("inventory is loading")

const loadRetryDelay = 250 * time.Millisecond

// LoadOnce shares one result, including a database failure, with all callers
// waiting on that attempt. Only the publisher runs post-load recovery. A fresh
// caller can retry after a short pause. The retry itself is shared, including
// the pause, so concurrent callers cannot queue independent scans.
func LoadOnce(ctx context.Context, g *InventoryLoad, loaded func() bool, load func(context.Context) error) (bool, error) {
	if loaded() {
		return false, nil
	}
	g.mu.Lock()
	if a := g.active; a != nil {
		g.mu.Unlock()
		if ctx.Value(optionalInventoryKey{}) == true {
			return false, ErrInventoryBusy
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-a.done:
			return false, a.err
		}
	}
	if loaded() {
		g.mu.Unlock()
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		g.mu.Unlock()
		return false, err
	}
	delay := time.Until(g.retryAt)
	// A timed-out scan can be reached repeatedly during a single request.
	// Return its failure immediately instead of starting another long wait.
	if delay > 0 && g.slowFailure != nil {
		err := g.slowFailure
		g.mu.Unlock()
		return false, err
	}
	a := &attempt{done: make(chan struct{}), err: context.Canceled}
	g.active = a
	var started time.Time
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.active = nil
		if !started.IsZero() {
			g.slowFailure = nil
			if a.err != nil && !errors.Is(a.err, context.Canceled) {
				g.retryAt = time.Now().Add(loadRetryDelay)
				if time.Since(started) >= loadRetryDelay || errors.Is(a.err, context.DeadlineExceeded) {
					g.slowFailure = a.err
				}
			}
		}
		close(a.done)
		g.mu.Unlock()
	}()
	if delay > 0 {
		select {
		case <-ctx.Done():
			a.err = ctx.Err()
			return false, a.err
		case <-time.After(delay):
		}
	}
	started = time.Now()
	a.err = load(ctx)
	return loaded(), a.err
}

func LinkRows[L, B any](links []db.TaskBriefTodoRow, history *BriefHistory[B], hot map[string]*B, convert func(db.TaskBriefTodoRow) L) map[string]L {
	out := make(map[string]L, len(links))
	for _, l := range links {
		if _, cold := history.Header(l.BriefID); cold || hot[l.BriefID] != nil {
			out[l.TodoID] = convert(l)
		}
	}
	return out
}

// Evidence follows every link before disclosing a member. Temporary rows
// and committed rows use the same permission propagation rules.
func Evidence[T, E, L any](ids []string, live map[string]*T, extra, copied map[string]T, steps map[string][]string,
	of map[string]string, on map[string]map[string]L, refs map[string][]string,
	evidence func(*T) *E, merge func(*E, *T), include func(*E, []string)) (map[string]*E, func(string, func(string))) {
	ev := map[string]*E{}
	kin := func(id string, each func(string)) {
		if ev[id] == nil {
			return
		}
		for _, c := range steps[id] {
			each(c)
		}
		for mate := range on[of[id]] {
			each(mate)
		}
	}
	for queue := slices.Clone(ids); len(queue) > 0; queue = queue[1:] {
		id := queue[0]
		if _, ok := ev[id]; ok {
			continue
		}
		t := live[id]
		if t == nil {
			row, ok := extra[id]
			if !ok {
				ev[id] = nil
				continue
			}
			t = &row
		}
		e := evidence(t)
		ev[id] = e
		if cp, ok := copied[id]; ok {
			merge(e, &cp)
		}
		include(e, refs[of[id]])
		kin(id, func(k string) { queue = append(queue, k) })
	}
	return ev, kin
}
