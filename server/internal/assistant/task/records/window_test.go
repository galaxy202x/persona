package records

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type inventoryStub struct {
	WindowStore
	read func()
	fail error
}

func (s *inventoryStub) TodoGroup(ctx context.Context, id string) ([]string, error) {
	return []string{id}, s.fail
}
func (s *inventoryStub) VisitColdTodos(ctx context.Context, _ time.Time, ids []string, emit func(string, int64, time.Time, time.Time, bool)) error {
	for _, id := range ids {
		emit(id, 1, time.Time{}, time.Time{}, true)
	}
	if s.read != nil {
		s.read()
	}
	return s.fail
}

func TestTodoWindowConcurrentReopen(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	old := now.Add(-ResidentAge - time.Hour)
	st := &inventoryStub{}
	var mu sync.RWMutex
	var writer sync.Mutex
	var gen atomic.Uint64
	var w Window[time.Time]
	rows := map[string]*time.Time{"old": &old}
	w.Bind(st, &mu, &gen, rows, func(context.Context, []string, bool) (map[string]*time.Time, error) {
		return map[string]*time.Time{"old": &old}, nil
	}, func(batch map[string]*time.Time) bool { rows["old"] = batch["old"]; return true })
	sweep := func() error {
		return w.Sweep(ctx, now, func(at *time.Time) *time.Time { return at }, func(*time.Time, int64, time.Time, time.Time) bool { return true }, func(id string, _ *time.Time, _ bool) { delete(rows, id) }, &writer)
	}
	st.fail = errors.New("invalid history")
	if sweep() == nil || rows["old"] == nil {
		t.Fatal("evicted on failed read")
	}
	st.fail = nil
	writer.Lock()
	if sweep() != nil || rows["old"] == nil {
		t.Fatal("evicted during write")
	}
	writer.Unlock()
	release := w.Pin()
	inner := w.Pin()
	finished := make(chan error, 1)
	go func() { finished <- sweep() }()
	select {
	case err := <-finished:
		if err != nil || rows["old"] == nil {
			t.Fatal("evicted a pinned request", err)
		}
	case <-time.After(3 * time.Second):
		inner()
		release()
		t.Fatal("sweep waited for nested pins")
	}
	inner()
	release()
	started, done := make(chan struct{}), make(chan struct{})
	st.read = func() { close(started); <-done }
	go func() {
		<-started
		mu.Lock()
		rows["old"] = &now
		gen.Add(1)
		mu.Unlock()
		close(done)
	}()
	if err := sweep(); err != nil || rows["old"] != &now {
		t.Fatal("lost concurrent reopen", err)
	}
	st.read = nil
	rows["old"] = &old
	if err := sweep(); err != nil || rows["old"] != nil {
		t.Fatal("missed sweep", err)
	}
	if err := w.Ensure(ctx, "old"); err != nil || rows["old"] != &old {
		t.Fatal("missed lookup", err)
	}
}

func (s *inventoryStub) ColdTodoCount(_ context.Context, excluded []string) (int, error) {
	if excluded == nil {
		return 0, errors.New("nil exclusion set")
	}
	return 2 - len(excluded), nil
}

func TestTodoWindowCountDuringPageIn(t *testing.T) {
	st := &inventoryStub{}
	var w Window[int]
	var mu sync.RWMutex
	var gen atomic.Uint64
	hot := map[string]*int{}
	w.Bind(st, &mu, &gen, hot, func(context.Context, []string, bool) (map[string]*int, error) {
		return map[string]*int{"past": new(int)}, nil
	}, func(rows map[string]*int) bool { hot["past"] = rows["past"]; gen.Add(1); return true })
	for round := range 2 {
		mu.RLock()
		live, missing := len(hot), w.ColdCountLocked()
		mu.RUnlock()
		if round == 0 {
			if err := w.Ensure(t.Context(), "past"); err != nil {
				t.Fatal(err)
			}
		}
		n, err := missing(t.Context())
		if err != nil || live+n != 2 {
			t.Fatalf("live %d missing %d error %v", live, n, err)
		}
	}
}

func TestTodoWindowLiveSweepSkipsHistory(t *testing.T) {
	var w Window[int]
	var mu sync.RWMutex
	var gen atomic.Uint64
	w.Bind(&inventoryStub{}, &mu, &gen, map[string]*int{}, nil, nil)
	if rows, err := w.Missing(ForLiveWork(t.Context()), nil); err != nil || len(rows) != 0 {
		t.Fatal("live work requested cold history", err)
	}
}

func TestTodoWindowStoredTime(t *testing.T) {
	at := time.Unix(100, 12_000)
	if !SameStoredTime(at.Add(999*time.Nanosecond), at) || !SameStoredTime(at, at.Add(time.Nanosecond)) || SameStoredTime(at, at.Add(time.Microsecond)) {
		t.Fatal("incorrect page version precision")
	}
}

type historyScanStore struct {
	WindowStore
	ids []string
}

func (s historyScanStore) TodoHistoryPage(_ context.Context, after string, _ []string, limit int) ([]string, error) {
	start, found := slices.BinarySearch(s.ids, after)
	if found {
		start++
	}
	return s.ids[start:min(len(s.ids), start+limit)], nil
}

func TestHistoryScanBatches(t *testing.T) {
	st := historyScanStore{ids: make([]string, 1100)}
	for i := range st.ids {
		st.ids[i] = fmt.Sprintf("task-%04d", i)
	}
	var w Window[int]
	var seen []string
	calls := 0
	w.Bind(st, new(sync.RWMutex), new(atomic.Uint64), map[string]*int{}, func(_ context.Context, ids []string, transient bool) (map[string]*int, error) {
		if !transient || len(ids) > 512 {
			t.Fatalf("unbounded or persistent read: %d, %t", len(ids), transient)
		}
		calls++
		seen = append(seen, ids...)
		rows := map[string]*int{}
		for _, id := range ids {
			rows[id] = new(int)
		}
		return rows, nil
	}, nil)
	rows, err := w.Missing(t.Context(), nil)
	if err != nil || len(rows) != len(st.ids) || !slices.Equal(seen, st.ids) {
		t.Fatalf("history mismatch: %d rows, %v", len(rows), err)
	}
	if calls > 3 {
		t.Fatalf("loaded 1100 historical tasks in %d batches, want at most 3", calls)
	}
}

func TestHistoryHeaderScanAmortizesStageReads(t *testing.T) {
	st := historyScanStore{ids: make([]string, 4101)}
	for i := range st.ids {
		st.ids[i] = fmt.Sprintf("task-%05d", i)
	}
	var w Window[int]
	var mu sync.Mutex
	var sizes []int
	var seen []string
	w.Bind(st, new(sync.RWMutex), new(atomic.Uint64), map[string]*int{}, func(ctx context.Context, ids []string, transient bool) (map[string]*int, error) {
		if !HeaderOnly(ctx) || !transient {
			t.Fatal("header scan loaded persistent details")
		}
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, ids...)
		sizes = append(sizes, len(ids))
		return nil, nil
	}, nil)
	if _, err := w.Missing(WithHeaderOnly(t.Context()), nil); err != nil {
		t.Fatal(err)
	}
	slices.Sort(seen)
	slices.Sort(sizes)
	if !slices.Equal(seen, st.ids) || !slices.Equal(sizes, []int{5, 2048, 2048}) {
		t.Fatalf("unexpected header scan: %v", sizes)
	}
}

func TestHeaderPagesOverlapAndCancelOnFailure(t *testing.T) {
	st := historyScanStore{ids: make([]string, 2*headerScanBatch+1)}
	for i := range st.ids {
		st.ids[i] = fmt.Sprintf("t%06d", i)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var w Window[int]
	failure := errors.New("second page failed")
	var calls atomic.Int32
	first := make(chan struct{})
	stopped := make(chan struct{})
	w.Bind(st, new(sync.RWMutex), new(atomic.Uint64), map[string]*int{}, func(ctx context.Context, ids []string, _ bool) (map[string]*int, error) {
		calls.Add(1)
		if ids[0] == st.ids[0] {
			close(first)
			<-ctx.Done()
			close(stopped)
			return nil, ctx.Err()
		}
		select {
		case <-first:
			return nil, failure
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}, nil)
	rows, err := w.Missing(WithHeaderOnly(ctx), nil)
	if !errors.Is(err, failure) || rows != nil || calls.Load() != 2 {
		t.Fatalf("rows=%d err=%v calls=%d", len(rows), err, calls.Load())
	}
	select {
	case <-stopped:
	default:
		t.Fatal("first page still running after failure")
	}
}
