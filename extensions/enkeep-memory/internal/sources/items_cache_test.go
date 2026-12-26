package sources

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// versionedHub is the placeholder hub answering pages as the hub's node does: with the transcript's version.
type versionedHub struct {
	*hub
	mu      sync.Mutex
	history string
	fail    error
}

func (h *versionedHub) ItemsPaged(_ context.Context, _, _ string, q hubapi.ItemsQuery) (hubapi.ItemsPage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.queries = append(h.queries, q)
	if h.fail != nil {
		return hubapi.ItemsPage{}, h.fail
	}
	var before, after []hubapi.Item
	for _, it := range h.items {
		switch {
		case it.Seq <= q.After:
		case it.Seq <= q.Split:
			before = append(before, it)
		default:
			after = append(after, it)
		}
	}
	return hubapi.ItemsPage{
		Items:    append(hubapi.FoldWork(before, true), hubapi.FoldWork(after, true)...),
		RawBytes: 100 * (len(before) + len(after)),
		History:  h.history,
	}, nil
}

func (h *versionedHub) afters() []int {
	var out []int
	for _, q := range h.queries {
		out = append(out, q.After)
	}
	return out
}

func readCache(t *testing.T, c *ItemsCache, h hubapi.Hub, q ItemsRead) ItemsView {
	t.Helper()
	q.Machine, q.Session = "m1", "s1"
	v, err := c.Read(context.Background(), h, q)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// A later read asks only for what came after the last one, and gives what one read of the whole session would: the
// work it was in the middle of is one stretch. What a caller does to its items stays with it.
func TestItemsCacheReadsOnlyWhatIsNew(t *testing.T) {
	h := &versionedHub{hub: &hub{items: sessionItems()[:3]}, history: "v1"}
	c := NewItemsCache()
	first := readCache(t, c, h, ItemsRead{By: ReadFast})
	if len(first.Items) != 2 || first.Base != 0 || first.Stats.Reads != 1 || first.Stats.RawBytes != 300 {
		t.Fatalf("first read: %+v", first)
	}
	first.Items[0].Text = "changed by the caller"
	h.items = sessionItems()
	second := readCache(t, c, h, ItemsRead{By: ReadFast})
	if want := hubapi.FoldWork(sessionItems(), true); !reflect.DeepEqual(second.Items, want) {
		t.Fatalf("grown view:\n%+v\nwant\n%+v", second.Items, want)
	}
	if second.Stats.RawBytes != 600 || !reflect.DeepEqual(h.afters(), []int{0, 3}) {
		t.Fatalf("second read: %+v, after_seq %v", second.Stats, h.afters())
	}
}

// Another transcript version, or none, is read from the start again.
func TestItemsCacheHistoryChangeReadsAgain(t *testing.T) {
	for _, next := range []string{"v2", ""} {
		h := &versionedHub{hub: &hub{items: sessionItems()}, history: "v1"}
		c := NewItemsCache()
		readCache(t, c, h, ItemsRead{By: ReadFast})
		h.history = next
		h.items = []hubapi.Item{{Seq: 1, At: at(3, 9), Kind: hubapi.KindUser, Text: "rewritten"}}
		v := readCache(t, c, h, ItemsRead{By: ReadFast})
		if len(v.Items) != 1 || v.Items[0].Text != "rewritten" || !reflect.DeepEqual(h.afters(), []int{0, 9, 0}) {
			t.Fatalf("history %q: items %+v, after_seq %v", next, v.Items, h.afters())
		}
	}
}

// The signals after a daily pass take what it read, far enough before the cursor; with activity since, only that is
// asked for.
func TestItemsCacheSharedWithSignals(t *testing.T) {
	var rows []hubapi.Item
	for i := 1; i <= 205; i++ {
		rows = append(rows, hubapi.Item{Seq: i, At: at(3, 9), Kind: hubapi.KindAgent, Text: "x"})
	}
	h := &versionedHub{hub: &hub{items: rows}, history: "v1"}
	c := NewItemsCache()
	daily := readCache(t, c, h, ItemsRead{By: ReadDaily, Updated: at(3, 10), After: 200})
	if daily.Base != 200 || len(daily.Items) != 5 {
		t.Fatalf("the daily pass gets what is after its cursor: base %d, %d items", daily.Base, len(daily.Items))
	}
	sig := ItemsRead{By: ReadSignals, Updated: at(3, 10), After: 200 - LeadSeqs}
	v := readCache(t, c, h, sig)
	if len(v.Items) != LeadSeqs+5 || v.Items[0].Seq != 201-LeadSeqs || v.Stats.Reads != 0 || len(h.queries) != 1 {
		t.Fatalf("signals: %d items, %+v, after_seq %v", len(v.Items), v.Stats, h.afters())
	}
	h.items = append(h.items, hubapi.Item{Seq: 206, At: at(3, 11), Kind: hubapi.KindAgent, Text: "y"})
	sig.Updated = at(3, 11)
	if v = readCache(t, c, h, sig); len(v.Items) != LeadSeqs+6 || !reflect.DeepEqual(h.afters(), []int{140, 205}) {
		t.Fatalf("signals after activity: %d items, after_seq %v", len(v.Items), h.afters())
	}
	// The fast path's read does not stand for the signals' own.
	c = NewItemsCache()
	readCache(t, c, h, ItemsRead{By: ReadFast, Updated: at(3, 11)})
	if v = readCache(t, c, h, sig); v.Stats.Reads != 1 {
		t.Fatalf("signals after the fast path: %+v", v.Stats)
	}
}

func TestItemsCacheLetsGo(t *testing.T) {
	h := &versionedHub{hub: &hub{items: []hubapi.Item{{Seq: 1, At: at(3, 9), Kind: hubapi.KindUser,
		Text: strings.Repeat("x", maxItemsCacheBytes/3*2)}}}, history: "v1"}
	c := NewItemsCache()
	for _, id := range []string{"s1", "s2"} {
		if _, err := c.Read(context.Background(), h, ItemsRead{By: ReadFast, Machine: "m1", Session: id}); err != nil {
			t.Fatal(err)
		}
	}
	if c.sessions["m1/s1"] != nil || c.sessions["m1/s2"] == nil || c.size > maxItemsCacheBytes {
		t.Fatalf("kept %d sessions, %d bytes", len(c.sessions), c.size)
	}
	h.fail = hubapi.ErrNoScope
	if _, err := c.Read(context.Background(), h, ItemsRead{By: ReadFast, Machine: "m1", Session: "s2"}); !errors.Is(err, hubapi.ErrNoScope) {
		t.Fatalf("err %v", err)
	}
	if len(c.sessions) != 0 || c.size != 0 {
		t.Fatalf("a session no longer readable is kept: %d sessions, %d bytes", len(c.sessions), c.size)
	}
}

func TestItemsCacheConcurrentReaders(t *testing.T) {
	h := &versionedHub{hub: &hub{items: sessionItems()}, history: "v1"}
	c := NewItemsCache()
	want := len(hubapi.FoldWork(sessionItems(), true))
	var wg sync.WaitGroup
	for _, by := range []ItemsReader{ReadFast, ReadDaily, ReadSignals} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				v, err := c.Read(context.Background(), h, ItemsRead{By: by, Machine: "m1", Session: "s1", Updated: at(4, 12)})
				if err != nil || len(v.Items) != want {
					t.Errorf("%s: %d items, %v", by, len(v.Items), err)
				}
			}
		}()
	}
	wg.Wait()
}

func passDay(t *testing.T, s *Source, st *store.State, day string) []string {
	t.Helper()
	s.Begin(st, day)
	since, err := time.ParseInLocation("2006-01-02", day, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Recent(context.Background(), since, time.Time{}); err != nil {
		t.Fatal(err)
	}
	lines := dayLines(t, s, "agents/m1/s1", day)
	s.End(st, day, 1)
	return lines
}

// Work going on after the day the cursor stands at is the next day's, read on from the cache or, after a restart,
// from the hub: the lines, and so their numbers, are the same.
func TestCachedWorkAfterTheCursorIsTheNextDays(t *testing.T) {
	h := &versionedHub{hub: &hub{items: []hubapi.Item{
		{Seq: 1, At: at(3, 8), Kind: hubapi.KindUser, Text: "start"},
		{Seq: 2, At: at(3, 9), Kind: hubapi.KindToolUse, Tool: "Bash", Text: "first", Call: "a"},
		{Seq: 3, At: at(3, 10), Kind: hubapi.KindToolResult, Tool: "Bash", Text: "ok", Call: "a"},
	}}, history: "v1"}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	passDay(t, s, st, "2026-11-03")
	if got := st.Cursors["S3/m1/s1"]; got != "3|2026-11-03" {
		t.Fatalf("cursor: %q", got)
	}
	h.items = append(h.items,
		hubapi.Item{Seq: 4, At: at(4, 8), Kind: hubapi.KindToolUse, Tool: "Bash", Text: "second", Call: "b"},
		hubapi.Item{Seq: 5, At: at(4, 9), Kind: hubapi.KindToolResult, Tool: "Bash", Text: "ok", Call: "b"},
		hubapi.Item{Seq: 6, At: at(4, 10), Kind: hubapi.KindAgent, Text: "done"},
	)
	cold := passDay(t, With(&kb{}, h, time.UTC), &store.State{Cursors: map[string]string{"S3/m1/s1": "3|2026-11-03"}}, "2026-11-04")
	warm := passDay(t, s, st, "2026-11-04")
	if len(warm) != 2 || !strings.Contains(warm[0], "[seq 4-5]") || !strings.Contains(warm[1], "Agent: done") {
		t.Fatalf("day 4: %v", warm)
	}
	if !reflect.DeepEqual(cold, warm) {
		t.Fatalf("after a restart: %v, want %v", cold, warm)
	}
	if got := st.Cursors["S3/m1/s1"]; got != "6|2026-11-04" || !reflect.DeepEqual(h.afters(), []int{0, 0, 3}) {
		t.Fatalf("cursor %q, after_seq %v", got, h.afters())
	}
}

// A day read again has the same lines, and asks the hub only for what is new.
func TestRerunDayFromTheCache(t *testing.T) {
	h := &versionedHub{hub: &hub{items: sessionItems()}, history: "v1"}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	first := passDay(t, s, st, "2026-11-03")
	passDay(t, s, st, "2026-11-04")
	again := passDay(t, s, st, "2026-11-03")
	if len(first) == 0 || !reflect.DeepEqual(first, again) {
		t.Fatalf("rerun: %v, want %v", again, first)
	}
	if !reflect.DeepEqual(h.afters(), []int{0, 9, 9}) || st.Cursors["S3/m1/s1"] != "9|2026-11-04" {
		t.Fatalf("after_seq %v, cursors %v", h.afters(), st.Cursors)
	}
}

// A day without items moves the cursor to the last item before its end, not over the next day's.
func TestEmptyDayCursorStopsAtTheDaysEnd(t *testing.T) {
	h := &versionedHub{hub: &hub{
		sessions: []hubapi.Session{{Machine: "m1", ID: "s1", Started: at(3, 8), Updated: at(5, 12)}},
		items: []hubapi.Item{
			{Seq: 1, At: at(3, 9), Kind: hubapi.KindUser, Text: "before"},
			{Seq: 2, At: at(5, 0), Kind: hubapi.KindUser, Text: "after midnight"},
		},
	}, history: "v1"}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	if lines := passDay(t, s, st, "2026-11-04"); len(lines) != 0 {
		t.Fatalf("day 4: %v", lines)
	}
	if got := st.Cursors["S3/m1/s1"]; got != "1|2026-11-04" {
		t.Fatalf("cursor: %q", got)
	}
	if lines := passDay(t, s, st, "2026-11-05"); len(lines) != 1 || !strings.Contains(lines[0], "after midnight") {
		t.Fatalf("day 5: %v", lines)
	}
}

// A pass that looks back at an earlier day after its own keeps its own cursor.
func TestLookingBackKeepsTheCursor(t *testing.T) {
	s := With(&kb{}, &versionedHub{hub: &hub{items: sessionItems()}, history: "v1"}, time.UTC)
	st := &store.State{}
	s.Begin(st, "2026-11-04")
	if _, err := s.Recent(context.Background(), at(4, 0), time.Time{}); err != nil {
		t.Fatal(err)
	}
	dayLines(t, s, "agents/m1/s1", "2026-11-04")
	dayLines(t, s, "agents/m1/s1", "2026-11-03")
	s.End(st, "2026-11-04", 1)
	if got := st.Cursors["S3/m1/s1"]; got != "9|2026-11-04" {
		t.Fatalf("cursor: %q", got)
	}
}

// A session that could not be read is not a day without items: the next try in the same pass reads it.
func TestFailedReadIsNotAnEmptyDay(t *testing.T) {
	h := &versionedHub{hub: &hub{items: sessionItems()}, history: "v1", fail: errors.New("hub 504: timeout")}
	s := With(&kb{}, h, time.UTC)
	st := &store.State{}
	s.Begin(st, "2026-11-03")
	if _, err := s.Recent(context.Background(), day3, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if lines := dayLines(t, s, "agents/m1/s1", "2026-11-03"); len(lines) != 0 {
		t.Fatalf("unreadable: %v", lines)
	}
	h.fail = nil
	if lines := dayLines(t, s, "agents/m1/s1", "2026-11-03"); len(lines) == 0 {
		t.Fatal("the failed read was kept as an empty day")
	}
}

func TestAgentFilter(t *testing.T) {
	var sessions []hubapi.Session
	for _, m := range []string{"m1", "m2", "m3"} {
		sessions = append(sessions, hubapi.Session{Machine: m, ID: "s1", Started: at(3, 8), Updated: at(3, 12)})
	}
	s := With(&kb{}, &hub{items: sessionItems(), sessions: sessions}, time.UTC)
	for _, tc := range []struct {
		filter AgentFilter
		want   string
	}{
		{AgentFilter{}, "m1 m2 m3 m4"},
		{AgentFilter{Include: []string{"m1", "m2"}}, "m1 m2"},
		{AgentFilter{Exclude: []string{"m2", "m4"}}, "m1 m3"},
		{AgentFilter{Include: []string{"m1", "m2"}, Exclude: []string{"m2"}}, "m1"},
		{AgentFilter{Off: true}, ""},
	} {
		s.SetAgents(tc.filter)
		st := &store.State{Cursors: map[string]string{"S3/m4/s1": "1|2026-11-03"}} // known, no longer listed
		got := agentRefs(t, s, st, "2026-11-03")
		var machines []string
		for _, m := range []string{"m1", "m2", "m3", "m4"} {
			if got["agents/"+m+"/s1"] {
				machines = append(machines, m)
			}
		}
		if strings.Join(machines, " ") != tc.want {
			t.Errorf("%+v: %v, want %s", tc.filter, machines, tc.want)
		}
		if missing := s.Status()["S3/agents"].Missing; (missing == "off") != tc.filter.Off {
			t.Errorf("%+v: missing %q", tc.filter, missing)
		}
	}
}
