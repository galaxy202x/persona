package conversationhistory

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type propBookStore struct {
	mu            sync.Mutex
	origins       map[string]db.ConversationOrigin
	titles        map[string]string
	spaces        map[string]string
	last          map[string]time.Time
	failAt        string
	originsReads  int
	spaceCalls    [][]string
	titlesReads   int
	lastReads     int
	originCallErr error
}

func (s *propBookStore) ConversationOrigins(context.Context) (map[string]db.ConversationOrigin, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.originsReads++
	if s.failAt == "origins" {
		return nil, s.originCallErr
	}
	return s.origins, nil
}

func (s *propBookStore) ConversationTitles(context.Context) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.titlesReads++
	if s.failAt == "titles" {
		return nil, errors.New("titles down")
	}
	return s.titles, nil
}

func (s *propBookStore) ConversationSpaces(_ context.Context, ids []string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.spaceCalls = append(s.spaceCalls, slices.Clone(ids))
	if s.failAt == "spaces" {
		return nil, errors.New("spaces down")
	}
	out := map[string]string{}
	for _, id := range ids {
		if sp, ok := s.spaces[id]; ok {
			out[id] = sp
		}
	}
	return out, nil
}

func (s *propBookStore) SearchLastActivity(context.Context) (map[string]time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastReads++
	if s.failAt == "last" {
		return nil, errors.New("activity down")
	}
	return s.last, nil
}

// Book.Sessions appends exactly the manager's own, undeleted, space-less conversations in sorted id order after
// the live rows, reads the store only once per refresh window, never mutates live, and keeps the cached rows when a
// store read fails.
func TestBookSessionsProperties(t *testing.T) {
	base := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	errDeleted := errors.New("ledger down")
	sawBooked, sawDuplicate, sawSubagent, sawSpace, sawGone, sawErr, sawNoMachine := false, false, false, false, false, false, false

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(7, 12).Draw(rt, "origins")
		origins := map[string]db.ConversationOrigin{}
		titles := map[string]string{}
		spaces := map[string]string{}
		last := map[string]time.Time{}
		outcome := map[string]int{}
		ids := make([]string, n)
		for i := range ids {
			id := fmt.Sprintf("c-%02d", i)
			ids[i] = id
			o := db.ConversationOrigin{
				MachineID: rapid.SampledFrom([]string{"m1", "m2"}).Draw(rt, "machine"),
				Origin:    rapid.SampledFrom([]string{"user", "task", "lark_agent", "subagent", ""}).Draw(rt, "origin"),
				Ext:       rapid.SampledFrom([]string{"", "example-lark"}).Draw(rt, "ext"),
			}
			sp := rapid.SampledFrom([]string{"", "", "health", "work"}).Draw(rt, "space")
			oc := rapid.IntRange(0, 2).Draw(rt, "deleted")
			if rapid.Bool().Draw(rt, "has_title") {
				titles[id] = "Title " + id
			}
			if rapid.Bool().Draw(rt, "has_last") {
				last[id] = base.Add(time.Duration(rapid.IntRange(-10, 10).Draw(rt, "last_offset")) * time.Minute)
			}
			// Fixed sessions guarantee every filter branch appears in each run.
			switch i {
			case 0:
				o = db.ConversationOrigin{MachineID: "m1", Origin: "user"}
				sp, oc = "", 0
				titles[id] = "Live duplicate"
				sawDuplicate = true
			case 1:
				o = db.ConversationOrigin{MachineID: "m1", Origin: "user"}
				sp, oc = "", 0
				titles[id] = "Booked"
				last[id] = base
			case 2:
				o.Origin = "subagent"
				sp, oc = "", 0
				sawSubagent = true
			case 3:
				o.Origin = "user"
				sp, oc = "health", 0
				sawSpace = true
			case 4:
				o.Origin = "user"
				sp, oc = "", 1
				sawGone = true
			case 5:
				o.Origin = "user"
				sp, oc = "", 2
				sawErr = true
			case 6:
				o.MachineID = ""
				sp, oc = "", 0
				sawNoMachine = true
			}
			origins[id] = o
			spaces[id] = sp
			outcome[id] = oc
		}
		st := &propBookStore{origins: origins, titles: titles, spaces: spaces, last: last, originCallErr: errors.New("origins down")}
		deleted := func(_ context.Context, machine, id string) (struct{}, bool, error) {
			switch outcome[id] {
			case 1:
				return struct{}{}, true, nil
			case 2:
				return struct{}{}, false, errDeleted
			default:
				return struct{}{}, false, nil
			}
		}
		live := []proto.Session{
			{MachineID: "m1", SessionID: "c-00", Title: "Live wins", Assistant: true, UpdatedAt: base.Add(time.Hour)},
			{MachineID: "m1", SessionID: "live-only", Title: "Live only", Assistant: true, UpdatedAt: base.Add(2 * time.Hour)},
		}
		liveSnapshot := slices.Clone(live)
		var b Book[struct{}]
		got := b.Sessions(context.Background(), st, live, deleted)

		var spaceIDs, wantIDs []string
		for _, id := range ids {
			o := origins[id]
			if o.MachineID == "" {
				continue
			}
			spaceIDs = append(spaceIDs, id)
			if o.Origin == "subagent" || spaces[id] != "" {
				continue
			}
			wantIDs = append(wantIDs, id)
		}
		slices.Sort(spaceIDs)
		slices.Sort(wantIDs)
		if len(st.spaceCalls) != 1 || !slices.Equal(st.spaceCalls[0], spaceIDs) {
			rt.Fatalf("ConversationSpaces calls = %v, want one sorted call %v", st.spaceCalls, spaceIDs)
		}
		want := slices.Clone(live)
		for _, id := range wantIDs {
			if outcome[id] != 0 || id == "c-00" {
				continue
			}
			o := origins[id]
			want = append(want, proto.Session{
				MachineID: o.MachineID,
				SessionID: id,
				Assistant: true,
				Title:     titles[id],
				Origin:    o.Origin,
				OpenedBy:  o.Ext,
				Status:    proto.StatusOffline,
				UpdatedAt: last[id],
			})
		}
		if len(got) != len(want) {
			rt.Fatalf("Sessions = %d rows, want %d", len(got), len(want))
		}
		for i := range want {
			if !reflect.DeepEqual(got[i], want[i]) {
				rt.Fatalf("row %d = %+v, want %+v", i, got[i], want[i])
			}
		}
		if !reflect.DeepEqual(liveSnapshot, live) {
			rt.Fatalf("Sessions mutated live")
		}
		if len(want) > len(live) {
			sawBooked = true
		}
		if st.originsReads != 1 || st.titlesReads != 1 || st.lastReads != 1 {
			rt.Fatalf("store reads = origins %d titles %d last %d, want 1 each", st.originsReads, st.titlesReads, st.lastReads)
		}
		again := b.Sessions(context.Background(), st, live, deleted)
		if !reflect.DeepEqual(again, got) || st.originsReads != 1 {
			rt.Fatalf("cached Sessions = %+v (reads %d), want %+v", again, st.originsReads, got)
		}

		// A failed refresh keeps the cached rows and does not advance the store calls beyond the failed read.
		b.at = b.at.Add(-BookRefresh)
		for _, failAt := range []string{"origins", "spaces", "titles", "last"} {
			st.failAt = failAt
			if got := b.Sessions(context.Background(), st, live, deleted); !reflect.DeepEqual(got, want) {
				rt.Fatalf("failed refresh at %s returned %+v, want cached rows", failAt, got)
			}
		}
		st.failAt = ""
		var wantBookedOnly []proto.Session
		for _, id := range wantIDs {
			if outcome[id] != 0 {
				continue
			}
			o := origins[id]
			wantBookedOnly = append(wantBookedOnly, proto.Session{
				MachineID: o.MachineID,
				SessionID: id,
				Assistant: true,
				Title:     titles[id],
				Origin:    o.Origin,
				OpenedBy:  o.Ext,
				Status:    proto.StatusOffline,
				UpdatedAt: last[id],
			})
		}
		if got := b.Sessions(context.Background(), st, nil, deleted); !reflect.DeepEqual(got, wantBookedOnly) {
			rt.Fatalf("nil live returned %+v, want booked rows only %+v", got, wantBookedOnly)
		}
	})
	if !sawBooked || !sawDuplicate || !sawSubagent || !sawSpace || !sawGone || !sawErr || !sawNoMachine {
		t.Fatalf("coverage missing: booked=%v duplicate=%v subagent=%v space=%v gone=%v err=%v noMachine=%v",
			sawBooked, sawDuplicate, sawSubagent, sawSpace, sawGone, sawErr, sawNoMachine)
	}
}

func TestBookFirstReadFailureRetriesAndNilStoreKeepsCache(t *testing.T) {
	base := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	st := &propBookStore{
		origins:       map[string]db.ConversationOrigin{"c1": {MachineID: "m1", Origin: "user", At: base}},
		titles:        map[string]string{"c1": "One"},
		last:          map[string]time.Time{"c1": base},
		failAt:        "origins",
		originCallErr: errors.New("db down"),
	}
	deleted := func(context.Context, string, string) (struct{}, bool, error) { return struct{}{}, false, nil }
	var b Book[struct{}]
	live := []proto.Session{{MachineID: "m1", SessionID: "live", Assistant: true}}
	if got := b.Sessions(context.Background(), st, live, deleted); len(got) != 1 || got[0].SessionID != "live" {
		t.Fatalf("failed first read = %+v, want live only", got)
	}
	st.failAt = ""
	got := b.Sessions(context.Background(), st, live, deleted)
	if len(got) != 2 || got[1].SessionID != "c1" || got[1].Title != "One" {
		t.Fatalf("retry after failure = %+v, want live + c1", got)
	}
	if got := b.Sessions(context.Background(), nil, live, deleted); len(got) != 2 || got[1].SessionID != "c1" {
		t.Fatalf("nil store dropped cached rows: %+v", got)
	}
	var empty Book[struct{}]
	if got := empty.Sessions(context.Background(), nil, live, deleted); len(got) != 1 || got[0].SessionID != "live" {
		t.Fatalf("zero Book with nil store = %+v", got)
	}
}

func TestBookConcurrentSessionsReadOnceAndRaceFree(t *testing.T) {
	base := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	origins := map[string]db.ConversationOrigin{}
	titles := map[string]string{}
	last := map[string]time.Time{}
	for i := range 6 {
		id := fmt.Sprintf("c-%d", i)
		origins[id] = db.ConversationOrigin{MachineID: "m1", Origin: "user", At: base}
		titles[id] = "Title " + id
		last[id] = base.Add(time.Duration(i) * time.Minute)
	}
	st := &propBookStore{origins: origins, titles: titles, spaces: map[string]string{}, last: last}
	deleted := func(context.Context, string, string) (struct{}, bool, error) { return struct{}{}, false, nil }
	var b Book[struct{}]
	live := []proto.Session{{MachineID: "m1", SessionID: "live", Title: "Live", Assistant: true}}
	want := b.Sessions(context.Background(), st, live, deleted)
	if len(want) != 7 {
		t.Fatalf("baseline = %d rows, want 7", len(want))
	}

	const workers = 8
	const iterations = 10
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan string, workers*iterations)
	for w := range workers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			<-start
			for i := range iterations {
				got := b.Sessions(context.Background(), st, live, deleted)
				if !reflect.DeepEqual(got, want) {
					errs <- fmt.Sprintf("worker %d iter %d mismatch: %+v", w, i, got)
					return
				}
				// Mutating the returned slice must not leak into the cache or other readers.
				got[0].Title = fmt.Sprintf("mutated-%d-%d", w, i)
				if got[0].SessionID != "live" {
					errs <- "unexpected first row"
					return
				}
			}
		}(w)
	}
	close(start)
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
	if st.originsReads != 1 {
		t.Fatalf("concurrent readers read the store %d times, want 1", st.originsReads)
	}
	after := b.Sessions(context.Background(), st, live, deleted)
	if !reflect.DeepEqual(after, want) {
		t.Fatalf("cache was modified by readers: %+v", after)
	}
}
