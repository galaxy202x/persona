package curate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
)

// itemsHub answers a session's items after a seq with the transcript's version, and records what was asked.
type itemsHub struct {
	hubapi.None
	sessions  []hubapi.Session
	items     []hubapi.Item
	history   string
	noHistory bool
	asked     []string // "<machine> <after_seq>"
	onItems   func(session string) error
}

func (h *itemsHub) Sessions(context.Context, time.Time) ([]hubapi.Session, error) {
	return h.sessions, nil
}

func (h *itemsHub) ItemsPaged(_ context.Context, machine, session string, q hubapi.ItemsQuery) (hubapi.ItemsPage, error) {
	h.asked = append(h.asked, fmt.Sprintf("%s %d", machine, q.After))
	if h.onItems != nil {
		if err := h.onItems(session); err != nil {
			return hubapi.ItemsPage{}, err
		}
	}
	hist := h.history
	if hist == "" && !h.noHistory {
		hist = "v1"
	}
	p := hubapi.ItemsPage{History: hist}
	for _, it := range h.items {
		if it.Seq > q.After {
			p.Items = append(p.Items, it)
			p.RawBytes += 100
		}
	}
	return p, nil
}

// withItemsHub is a curator without a model over the sample and h, with its log.
func withItemsHub(t *testing.T, h *itemsHub) (*Curator, *[]string) {
	t.Helper()
	c, fx := newCurator(t, nil, "shadow")
	var mu sync.Mutex
	var log []string
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		log = append(log, fmt.Sprintf(format, args...))
	}
	src := srcs.With(fx, h, time.UTC)
	src.Logf = logf
	c.Src, c.Collect, c.Hub, c.Logf = src, src, h, logf
	return c, &log
}

func itemLogs(log []string) []string {
	return slices.DeleteFunc(slices.Clone(log), func(l string) bool { return !strings.HasPrefix(l, "session items ") })
}

func daySession(machine string, day time.Time) hubapi.Session {
	return hubapi.Session{Machine: machine, ID: "s1", Title: "garden plan", Started: day, Updated: day.Add(time.Hour)}
}

// The signals of a daily pass take the agent sessions the pass has read: one read of the hub for both.
func TestRunDailyReadsSessionItemsOnce(t *testing.T) {
	day := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	h := &itemsHub{sessions: []hubapi.Session{daySession("m1", day)}, items: []hubapi.Item{
		{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "build project-x"},
		{Seq: 2, At: day.Add(time.Minute), Kind: hubapi.KindAgent, Text: "done"},
	}}
	c, log := withItemsHub(t, h)
	if _, err := c.RunDaily(context.Background(), "2026-11-03", false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.asked, []string{"m1 0"}) {
		t.Fatalf("items asked: %v", h.asked)
	}
	if got := itemLogs(*log); !slices.Equal(got, []string{"session items daily 2026-11-03: reads=1 raw_bytes=200"}) {
		t.Fatalf("log: %v", got)
	}
}

func TestAgentSourceSettings(t *testing.T) {
	day := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		raw         string
		daily, fast []string
	}{
		{`{}`, []string{"m1 0", "m2 0"}, []string{"m1 0", "m2 0"}},
		{`{"sources":{}}`, []string{"m1 0", "m2 0"}, []string{"m1 0", "m2 0"}},
		{`{"sources":{"agents":false}}`, nil, nil},
		{`{"fast_include_agents":false}`, []string{"m1 0", "m2 0"}, nil},
		{`{"include_machines":["m1"]}`, []string{"m1 0"}, []string{"m1 0"}},
		{`{"exclude_machines":["m1"]}`, []string{"m2 0"}, []string{"m2 0"}},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			run := func(pass func(*Curator) error) []string {
				h := &itemsHub{sessions: []hubapi.Session{daySession("m1", day), daySession("m2", day)}, items: []hubapi.Item{
					{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "build project-x"},
				}}
				c, _ := withItemsHub(t, h)
				cfg, err := ParseConfig([]byte(tc.raw))
				if err != nil {
					t.Fatal(err)
				}
				cfg.Mode, cfg.AdmitAllBelowTokens = c.Cfg.Mode, c.Cfg.AdmitAllBelowTokens
				c.Cfg = cfg
				if err := pass(c); err != nil {
					t.Fatal(err)
				}
				slices.Sort(h.asked)
				return h.asked
			}
			daily := run(func(c *Curator) error {
				_, err := c.RunDaily(context.Background(), "2026-11-03", false)
				return err
			})
			if !slices.Equal(daily, tc.daily) {
				t.Errorf("daily asked %v, want %v", daily, tc.daily)
			}
			fast := run(func(c *Curator) error {
				c.Model = &stub.Model{}
				c.Now = func() time.Time { return day.Add(2 * time.Hour) }
				_, err := c.RunFast(context.Background())
				return err
			})
			if !slices.Equal(fast, tc.fast) {
				t.Errorf("fast asked %v, want %v", fast, tc.fast)
			}
		})
	}
}

// Under the recording source of a trial the settings hold too, and the signals still take what the pass has read: each
// session is asked for once.
func TestDryRunSourceKeepsAgentSettingsAndSharing(t *testing.T) {
	day := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		raw         string
		daily, fast []string
	}{
		{`{}`, []string{"m1 0", "m2 0"}, []string{"m1 0", "m2 0"}},
		{`{"sources":{"agents":false}}`, nil, nil},
		{`{"fast_include_agents":false}`, []string{"m1 0", "m2 0"}, nil},
		{`{"include_machines":["m1"]}`, []string{"m1 0"}, []string{"m1 0"}},
		{`{"exclude_machines":["m1"]}`, []string{"m2 0"}, []string{"m2 0"}},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			curator := func() (*Curator, *itemsHub, *[]string) {
				h := &itemsHub{sessions: []hubapi.Session{daySession("m1", day), daySession("m2", day)}, items: []hubapi.Item{
					{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "build project-x"},
				}}
				c, log := withItemsHub(t, h)
				cfg, err := ParseConfig([]byte(tc.raw))
				if err != nil {
					t.Fatal(err)
				}
				cfg.Mode, cfg.AdmitAllBelowTokens = c.Cfg.Mode, c.Cfg.AdmitAllBelowTokens
				c.Cfg = cfg
				c.Src = &kbsrc.DryRun{Source: c.Src}
				return c, h, log
			}

			c, h, log := curator()
			if _, err := c.RunDaily(context.Background(), "2026-11-03", false); err != nil {
				t.Fatal(err)
			}
			slices.Sort(h.asked)
			if !slices.Equal(h.asked, tc.daily) {
				t.Errorf("daily asked %v, want %v", h.asked, tc.daily)
			}
			var want []string
			if n := len(tc.daily); n > 0 {
				want = []string{fmt.Sprintf("session items daily 2026-11-03: reads=%d raw_bytes=%d", n, 100*n)}
			}
			if got := itemLogs(*log); !slices.Equal(got, want) {
				t.Errorf("daily log %v, want %v", got, want)
			}

			c, h, _ = curator()
			c.Model = &stub.Model{}
			c.Now = func() time.Time { return day.Add(2 * time.Hour) }
			if _, err := c.RunFast(context.Background()); err != nil {
				t.Fatal(err)
			}
			slices.Sort(h.asked)
			if !slices.Equal(h.asked, tc.fast) {
				t.Errorf("fast asked %v, want %v", h.asked, tc.fast)
			}
		})
	}
}

// The second look of the fast path asks only for what came after the first, and still numbers the day's lines from
// its start: the new correction is seen, and nothing is seen twice.
func TestRunFastReadsOnlyNewItems(t *testing.T) {
	day := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	now := day.Add(time.Hour)
	const correction = "不是说过了吗，以后精装本别再和平装本混放。"
	h := &itemsHub{sessions: []hubapi.Session{daySession("m1", day)}, items: []hubapi.Item{
		{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "把这批旧书按出版年份先排好放到二号书架上。"},
		{Seq: 2, At: day.Add(time.Minute), Kind: hubapi.KindAgent, Text: "请问要先排精装本还是全部一起排？"},
		{Seq: 3, At: day.Add(2 * time.Minute), Kind: hubapi.KindUser, Text: correction},
	}}
	c, log := withItemsHub(t, h)
	c.Model = &stub.Model{}
	c.Now = func() time.Time { return now }
	seen := func() int {
		key := "agents/m1/s1@2026-11-09"
		overlay, _ := c.St.FastSeenOverlay()
		return max(overlay[key], c.St.S.FastSeen[key])
	}
	if n, err := c.RunFast(context.Background()); err != nil || n != 1 || seen() != 3 {
		t.Fatalf("first look: n=%d err=%v seen=%d", n, err, seen())
	}

	now = now.Add(10 * time.Minute)
	h.items = append(h.items,
		hubapi.Item{Seq: 4, At: day.Add(65 * time.Minute), Kind: hubapi.KindAgent, Text: "好的，已经分开放了。"},
		hubapi.Item{Seq: 5, At: day.Add(66 * time.Minute), Kind: hubapi.KindUser, Text: correction},
	)
	h.sessions[0].Updated = day.Add(66 * time.Minute)
	if n, err := c.RunFast(context.Background()); err != nil || n != 1 || seen() != 5 {
		t.Fatalf("second look: n=%d err=%v seen=%d", n, err, seen())
	}
	now = now.Add(10 * time.Minute)
	if n, err := c.RunFast(context.Background()); err != nil || n != 0 || seen() != 5 {
		t.Fatalf("nothing new: n=%d err=%v seen=%d", n, err, seen())
	}
	if !slices.Equal(h.asked, []string{"m1 0", "m1 3", "m1 5"}) {
		t.Fatalf("items asked: %v", h.asked)
	}
	want := []string{
		"session items fast 2026-11-09: reads=1 raw_bytes=300",
		"session items fast 2026-11-09: reads=1 raw_bytes=200",
		"session items fast 2026-11-09: reads=1 raw_bytes=0",
	}
	if got := itemLogs(*log); !slices.Equal(got, want) {
		t.Fatalf("log: %v", got)
	}
}

// When a cached session is rewritten shorter mid-day, RunFast rereads from seq 0, scans the rewritten lines
// instead of skipping them behind the old larger FastSeen cursor, and resets FastSeen to the shorter line count.
func TestRunFastRewriteShortenedResetsFastSeenAndReadsNewItems(t *testing.T) {
	day := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	now := day.Add(time.Hour)
	const correction = "不是说过了吗，以后精装本别再和平装本混放。"
	h := &itemsHub{sessions: []hubapi.Session{daySession("m1", day)}, items: []hubapi.Item{
		{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "把这批旧书按出版年份先排好放到二号书架上。"},
		{Seq: 2, At: day.Add(time.Minute), Kind: hubapi.KindAgent, Text: "请问要先排精装本还是全部一起排？"},
		{Seq: 3, At: day.Add(2 * time.Minute), Kind: hubapi.KindUser, Text: correction},
		{Seq: 4, At: day.Add(3 * time.Minute), Kind: hubapi.KindAgent, Text: "好的，已经分开放了。"},
		{Seq: 5, At: day.Add(4 * time.Minute), Kind: hubapi.KindUser, Text: "确认一下编号。"},
	}, history: "v1"}
	c, _ := withItemsHub(t, h)
	c.Model = &stub.Model{}
	c.Now = func() time.Time { return now }
	const seenKey = "agents/m1/s1@2026-11-09"
	seen := func() (int, int) {
		overlay, _ := c.St.FastSeenOverlay()
		c.St.Lock()
		stateSeen := c.St.S.FastSeen[seenKey]
		c.St.Unlock()
		return overlay[seenKey], stateSeen
	}
	saveState := func() {
		t.Helper()
		c.St.Lock()
		defer c.St.Unlock()
		if err := c.St.Save(); err != nil {
			t.Fatalf("save state: %v", err)
		}
	}
	if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
		t.Fatalf("first look: n=%d err=%v", n, err)
	}
	// stub.Model emits 0 observations, so pure cursor progress stays in fast-seen.json until Save.
	if ov, st := seen(); ov != 5 || st != 0 {
		t.Fatalf("first look seen before save: overlay=%d state=%d, want 5/0", ov, st)
	}
	saveState()
	if ov, st := seen(); ov != 5 || st != 5 {
		t.Fatalf("first look seen after save: overlay=%d state=%d, want 5/5", ov, st)
	}

	// Rewrite the session shorter (2 items < old FastSeen 5) with a new history.
	now = now.Add(10 * time.Minute)
	h.history = "v2"
	h.items = []hubapi.Item{
		{Seq: 1, At: day.Add(65 * time.Minute), Kind: hubapi.KindUser, Text: correction},
		{Seq: 2, At: day.Add(66 * time.Minute), Kind: hubapi.KindAgent, Text: "明白，立刻按要求分放。"},
	}
	h.sessions[0].Updated = day.Add(66 * time.Minute)
	if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
		t.Fatalf("rewritten look: n=%d err=%v", n, err)
	}
	if ov, st := seen(); ov != 2 || st != 5 || !c.St.FastSeenResets()[seenKey] {
		t.Fatalf("rewritten seen before save: overlay=%d state=%d reset=%v, want 2/5/true", ov, st, c.St.FastSeenResets()[seenKey])
	}

	// A subsequent item at line 3 (still < old 5) must be scanned incrementally without being swallowed,
	// even before Store.Save flushes the downward reset into state.json.
	now = now.Add(10 * time.Minute)
	h.items = append(h.items, hubapi.Item{Seq: 3, At: day.Add(75 * time.Minute), Kind: hubapi.KindUser, Text: correction})
	h.sessions[0].Updated = day.Add(75 * time.Minute)
	if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
		t.Fatalf("post-rewrite append: n=%d err=%v", n, err)
	}
	if ov, st := seen(); ov != 3 || st != 5 {
		t.Fatalf("post-rewrite seen before save: overlay=%d state=%d, want 3/5", ov, st)
	}
	saveState()
	if ov, st := seen(); ov != 3 || st != 3 || c.St.FastSeenResets()[seenKey] {
		t.Fatalf("post-rewrite seen after save: overlay=%d state=%d reset=%v, want 3/3/false", ov, st, c.St.FastSeenResets()[seenKey])
	}
	if !slices.Equal(h.asked, []string{"m1 0", "m1 5", "m1 0", "m1 2"}) {
		t.Fatalf("items asked: %v", h.asked)
	}
}

// A concurrent RunFast reading a pre-Publish Live.Snapshot (still holding the old higher FastSeen) right
// after Store.Save cleared fs.reset must still apply the synced downward reset via FastSeenSnapshot instead
// of skipping post-rewrite messages behind the stale snapshot cursor.
func TestRunFastBeforePublishStillSeesSyncedReset(t *testing.T) {
	day := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	now := day.Add(time.Hour)
	const correction = "不是说过了吗，以后精装本别再和平装本混放。"
	h := &itemsHub{sessions: []hubapi.Session{daySession("m1", day)}, items: []hubapi.Item{
		{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "把这批旧书按出版年份先排好放到二号书架上。"},
		{Seq: 2, At: day.Add(time.Minute), Kind: hubapi.KindAgent, Text: "请问要先排精装本还是全部一起排？"},
		{Seq: 3, At: day.Add(2 * time.Minute), Kind: hubapi.KindUser, Text: correction},
		{Seq: 4, At: day.Add(3 * time.Minute), Kind: hubapi.KindAgent, Text: "好的，已经分开放了。"},
		{Seq: 5, At: day.Add(4 * time.Minute), Kind: hubapi.KindUser, Text: "确认一下编号。"},
	}, history: "v1"}
	c, _ := withItemsHub(t, h)
	c.Live = &Live{}
	c.Model = &stub.Model{}
	c.Now = func() time.Time { return now }
	const seenKey = "agents/m1/s1@2026-11-09"

	if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
		t.Fatalf("first look: n=%d err=%v", n, err)
	}
	c.St.Lock()
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatalf("initial save: %v", err)
	}
	c.Publish()
	c.St.Unlock()
	if snap := c.Live.Snapshot(); snap == nil || snap.State == nil || snap.State.FastSeen[seenKey] != 5 {
		t.Fatalf("published snapshot fast_seen = %+v, want 5", snap)
	}

	// Rewrite shorter (2 < 5), let RunFast record the reset, then Save() WITHOUT calling Publish() yet.
	now = now.Add(10 * time.Minute)
	h.history = "v2"
	h.items = []hubapi.Item{
		{Seq: 1, At: day.Add(65 * time.Minute), Kind: hubapi.KindUser, Text: correction},
		{Seq: 2, At: day.Add(66 * time.Minute), Kind: hubapi.KindAgent, Text: "明白，立刻按要求分放。"},
	}
	h.sessions[0].Updated = day.Add(66 * time.Minute)
	if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
		t.Fatalf("rewritten look: n=%d err=%v", n, err)
	}
	c.St.Lock()
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatalf("reset save: %v", err)
	}
	c.St.Unlock()
	if c.St.FastSeenResets()[seenKey] {
		t.Fatalf("FastSeenResets should be cleared after Save")
	}
	if snap := c.Live.Snapshot(); snap == nil || snap.State.FastSeen[seenKey] != 5 {
		t.Fatalf("pre-Publish Live.Snapshot must still hold old 5 to test the window")
	}

	// Append seq 3 (< old 5) while Live.Snapshot is still pre-Publish: RunFast must scan it, not skip it.
	now = now.Add(10 * time.Minute)
	h.items = append(h.items, hubapi.Item{Seq: 3, At: day.Add(75 * time.Minute), Kind: hubapi.KindUser, Text: correction})
	h.sessions[0].Updated = day.Add(75 * time.Minute)
	if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
		t.Fatalf("pre-publish post-rewrite look: n=%d err=%v, want n=1", n, err)
	}
	if ov, _ := c.St.FastSeenOverlay(); ov[seenKey] != 3 {
		t.Fatalf("overlay fast_seen = %d, want 3", ov[seenKey])
	}
}

// When a !hasObserve RunFast observes a downward cursor reset while live-delta.jsonl still has un-drained
// events (e.g. an older LiveDeltaFastSeen raising the cursor to 5), it must append the FastSeenReset event
// to live-delta.jsonl and fire liveDeltaChangeHook so a subsequent non-draining Store.Save()+Publish()
// (which clears fs.reset) cannot let EffectiveState or DrainLiveDelta pull the cursor back to 5.
// Conversely, when live-delta.jsonl has no pending events, !hasObserve must not touch live-delta.jsonl.
func TestRunFastResetAppendsLiveDeltaWhenPendingSurvivesNonDrainingSave(t *testing.T) {
	day := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	const correction = "不是说过了吗，以后精装本别再和平装本混放。"
	const seenKey = "agents/m1/s1@2026-11-09"

	t.Run("pending_live_delta_preserves_reset_across_nondraining_save", func(t *testing.T) {
		now := day.Add(time.Hour)
		h := &itemsHub{sessions: []hubapi.Session{daySession("m1", day)}, items: []hubapi.Item{
			{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "把这批旧书按出版年份先排好放到二号书架上。"},
			{Seq: 2, At: day.Add(time.Minute), Kind: hubapi.KindAgent, Text: "请问要先排精装本还是全部一起排？"},
			{Seq: 3, At: day.Add(2 * time.Minute), Kind: hubapi.KindUser, Text: correction},
			{Seq: 4, At: day.Add(3 * time.Minute), Kind: hubapi.KindAgent, Text: "好的，已经分开放了。"},
			{Seq: 5, At: day.Add(4 * time.Minute), Kind: hubapi.KindUser, Text: "确认一下编号。"},
		}, history: "v1"}
		c, _ := withItemsHub(t, h)
		c.Live = &Live{}
		c.Model = &stub.Model{}
		c.Now = func() time.Time { return now }
		var hookCalls int
		c.SetLiveDeltaHooks(func() { hookCalls++ }, nil, nil)

		if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
			t.Fatalf("first look: n=%d err=%v", n, err)
		}
		if _, _, err := c.St.LiveDelta().Append(store.LiveDeltaEvent{
			Kind:     store.LiveDeltaFastSeen,
			At:       now.UTC().Format(time.RFC3339),
			Day:      "2026-11-09",
			RunID:    "fast-prev",
			FastSeen: map[string]int{seenKey: 5},
		}); err != nil {
			t.Fatalf("append ev1: %v", err)
		}
		c.St.Lock()
		c.Publish()
		c.St.Unlock()
		hookCallsBefore := hookCalls

		// Rewrite shorter (5 -> 2) with !hasObserve (stub.Model emits 0 observations).
		now = now.Add(10 * time.Minute)
		h.history = "v2"
		h.items = []hubapi.Item{
			{Seq: 1, At: day.Add(65 * time.Minute), Kind: hubapi.KindUser, Text: correction},
			{Seq: 2, At: day.Add(66 * time.Minute), Kind: hubapi.KindAgent, Text: "明白，立刻按要求分放。"},
		}
		h.sessions[0].Updated = day.Add(66 * time.Minute)
		if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
			t.Fatalf("rewritten look: n=%d err=%v", n, err)
		}
		if hookCalls <= hookCallsBefore {
			t.Fatalf("liveDeltaChangeHook calls = %d, want > %d after appending reset event", hookCalls, hookCallsBefore)
		}
		pending, _ := c.St.LiveDelta().PendingUpTo()
		if len(pending) != 2 || pending[1].Kind != store.LiveDeltaFastSeen || pending[1].FastSeen[seenKey] != 2 || !slices.Equal(pending[1].FastSeenReset, []string{seenKey}) {
			t.Fatalf("pending live-delta after !hasObserve reset = %+v", pending)
		}

		// Non-draining Save() + Publish() syncs fast-seen.json (2) into state.json and clears fs.reset,
		// leaving ev1(5) + ev2(2, reset) still un-drained in live-delta.jsonl.
		c.St.Lock()
		if err := c.St.Save(); err != nil {
			c.St.Unlock()
			t.Fatalf("non-draining save: %v", err)
		}
		c.Publish()
		c.St.Unlock()
		if c.St.FastSeenResets()[seenKey] {
			t.Fatalf("FastSeenResets[%s] should be cleared after Save", seenKey)
		}

		eff, _, _ := c.EffectiveState(c.Live.Snapshot().State)
		if eff == nil {
			t.Fatalf("EffectiveState returned nil")
		}
		if eff.FastSeen[seenKey] != 2 {
			t.Fatalf("EffectiveState FastSeen[%s] = %d, want 2", seenKey, eff.FastSeen[seenKey])
		}

		committed, err := c.TryDrainLiveDelta()
		if err != nil || !committed {
			t.Fatalf("TryDrainLiveDelta: committed=%v err=%v", committed, err)
		}
		c.St.Lock()
		gotFinal := c.St.S.FastSeen[seenKey]
		c.St.Unlock()
		if gotFinal != 2 {
			t.Fatalf("post-drain state FastSeen[%s] = %d, want 2", seenKey, gotFinal)
		}
		if c.St.LiveDelta().HasPending() {
			t.Fatalf("expected live-delta.jsonl to be empty after drain")
		}
	})

	t.Run("empty_live_delta_not_touched_on_non_observe_reset", func(t *testing.T) {
		now := day.Add(time.Hour)
		h := &itemsHub{sessions: []hubapi.Session{daySession("m1", day)}, items: []hubapi.Item{
			{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "把这批旧书按出版年份先排好放到二号书架上。"},
			{Seq: 2, At: day.Add(time.Minute), Kind: hubapi.KindAgent, Text: "请问要先排精装本还是全部一起排？"},
			{Seq: 3, At: day.Add(2 * time.Minute), Kind: hubapi.KindUser, Text: correction},
			{Seq: 4, At: day.Add(3 * time.Minute), Kind: hubapi.KindAgent, Text: "好的，已经分开放了。"},
			{Seq: 5, At: day.Add(4 * time.Minute), Kind: hubapi.KindUser, Text: "确认一下编号。"},
		}, history: "v1"}
		c, _ := withItemsHub(t, h)
		c.Live = &Live{}
		c.Model = &stub.Model{}
		c.Now = func() time.Time { return now }
		var hookCalls int
		c.SetLiveDeltaHooks(func() { hookCalls++ }, nil, nil)

		if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
			t.Fatalf("first look: n=%d err=%v", n, err)
		}
		now = now.Add(10 * time.Minute)
		h.history = "v2"
		h.items = []hubapi.Item{
			{Seq: 1, At: day.Add(65 * time.Minute), Kind: hubapi.KindUser, Text: correction},
			{Seq: 2, At: day.Add(66 * time.Minute), Kind: hubapi.KindAgent, Text: "明白，立刻按要求分放。"},
		}
		h.sessions[0].Updated = day.Add(66 * time.Minute)
		if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
			t.Fatalf("rewritten look: n=%d err=%v", n, err)
		}
		if c.St.LiveDelta().HasPending() || hookCalls != 0 {
			t.Fatalf("expected empty live-delta and 0 hook calls, got pending=%v hooks=%d", c.St.LiveDelta().HasPending(), hookCalls)
		}
	})
}

// RunFast recovers shortened rewrites even on a cold cache when a session was seen only by FastSeen
// (empty State.Cursors), does not false-positive on normal ended sessions whose line count exceeds max seq,
// and retries a cancelled fast rewrite without losing Rewritten before FastSeen commits.
func TestRunFastColdCacheFastSeenOnlyShortenedAndCancelRetry(t *testing.T) {
	day := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	const correction = "不是说过了吗，以后精装本别再和平装本混放。"
	const seenKey = "agents/m1/s1@2026-11-09"

	t.Run("cold_cache_fast_seen_only_shortened_and_ended_no_false_positive", func(t *testing.T) {
		now := day.Add(time.Hour)
		h := &itemsHub{sessions: []hubapi.Session{daySession("m1", day)}, items: []hubapi.Item{
			{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "把这批旧书按出版年份先排好放到二号书架上。"},
			{Seq: 2, At: day.Add(time.Minute), Kind: hubapi.KindAgent, Text: "请问要先排精装本还是全部一起排？"},
			{Seq: 3, At: day.Add(2 * time.Minute), Kind: hubapi.KindUser, Text: correction},
			{Seq: 4, At: day.Add(3 * time.Minute), Kind: hubapi.KindAgent, Text: "好的，已经分开放了。"},
			{Seq: 5, At: day.Add(4 * time.Minute), Kind: hubapi.KindUser, Text: "确认一下编号。"},
		}, noHistory: true}
		c, _ := withItemsHub(t, h)
		c.Model = &stub.Model{}
		c.Now = func() time.Time { return now }
		if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
			t.Fatalf("first look: n=%d err=%v", n, err)
		}
		if ov, _ := c.St.FastSeenOverlay(); ov[seenKey] != 5 {
			t.Fatalf("initial FastSeen = %d, want 5", ov[seenKey])
		}
		if cur := c.St.S.Cursors["S3/m1/s1"]; cur != "" {
			t.Fatalf("expected empty State.Cursors for fast-only session, got %q", cur)
		}

		// Simulate cold ItemsCache (restart/eviction) and shorten transcript to 2 items (< FastSeen 5).
		now = now.Add(10 * time.Minute)
		h.items = []hubapi.Item{
			{Seq: 1, At: day.Add(65 * time.Minute), Kind: hubapi.KindUser, Text: correction},
			{Seq: 2, At: day.Add(66 * time.Minute), Kind: hubapi.KindAgent, Text: "明白，立刻按要求分放。"},
		}
		h.sessions[0].Updated = day.Add(66 * time.Minute)
		coldSrc := srcs.With(c.Src.(*srcs.Source).Source, h, time.UTC)
		c.Src, c.Collect = coldSrc, coldSrc
		if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
			t.Fatalf("cold shortened look: n=%d err=%v, want n=1", n, err)
		}
		if ov, _ := c.St.FastSeenOverlay(); ov[seenKey] != 2 || !c.St.FastSeenResets()[seenKey] {
			t.Fatalf("cold shortened FastSeen = %d reset=%v, want 2/true", ov[seenKey], c.St.FastSeenResets()[seenKey])
		}

		// Normal ended session with 1 item (Seq=1) + Ended line -> 2 rendered lines (> max seq 1) must NOT false-positive.
		now = now.Add(10 * time.Minute)
		h.items = []hubapi.Item{
			{Seq: 1, At: day.Add(75 * time.Minute), Kind: hubapi.KindUser, Text: correction},
		}
		h.sessions[0].Ended = "done"
		h.sessions[0].Updated = day.Add(76 * time.Minute)
		coldSrc2 := srcs.With(coldSrc.Source, h, time.UTC)
		c.Src, c.Collect = coldSrc2, coldSrc2
		if n, err := c.RunFast(context.Background()); err != nil || n != 0 {
			t.Fatalf("normal 1-item ended session false-positived as rewritten: n=%d err=%v", n, err)
		}
	})

	t.Run("cancelled_fast_rewrite_retries_with_rewritten_until_committed", func(t *testing.T) {
		now := day.Add(time.Hour)
		s1 := daySession("m1", day)
		s2 := hubapi.Session{Machine: "m1", ID: "s2", Title: "second", Started: day.Add(time.Minute), Updated: day.Add(time.Hour)}
		h := &itemsHub{sessions: []hubapi.Session{s1}, items: []hubapi.Item{
			{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "把这批旧书按出版年份先排好放到二号书架上。"},
			{Seq: 2, At: day.Add(time.Minute), Kind: hubapi.KindAgent, Text: "请问要先排精装本还是全部一起排？"},
			{Seq: 3, At: day.Add(2 * time.Minute), Kind: hubapi.KindUser, Text: correction},
			{Seq: 4, At: day.Add(3 * time.Minute), Kind: hubapi.KindAgent, Text: "好的，已经分开放了。"},
			{Seq: 5, At: day.Add(4 * time.Minute), Kind: hubapi.KindUser, Text: "确认一下编号。"},
		}, history: "v1"}
		c, _ := withItemsHub(t, h)
		c.Model = &stub.Model{}
		c.Now = func() time.Time { return now }
		if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
			t.Fatalf("first look: n=%d err=%v", n, err)
		}
		c.St.Lock()
		if c.St.S.Cursors == nil {
			c.St.S.Cursors = map[string]string{}
		}
		c.St.S.Cursors["S3/m1/s1"] = "100|2026-11-08"
		c.St.Unlock()

		// Rewrite s1 with 5 items (same line count as FastSeen=5, so only Rewritten=true can reset scanLast=0),
		// and cancel RunFast while reading s2 before FastSeen commits.
		now = now.Add(10 * time.Minute)
		h.history = "v2"
		h.sessions = []hubapi.Session{
			{Machine: "m1", ID: "s1", Title: "garden plan", Started: day, Updated: day.Add(66 * time.Minute)},
			s2,
		}
		h.items = []hubapi.Item{
			{Seq: 1, At: day.Add(61 * time.Minute), Kind: hubapi.KindUser, Text: correction},
			{Seq: 2, At: day.Add(62 * time.Minute), Kind: hubapi.KindAgent, Text: "明白，立刻按要求分放。"},
			{Seq: 3, At: day.Add(63 * time.Minute), Kind: hubapi.KindUser, Text: "顺便核对目录。"},
			{Seq: 4, At: day.Add(64 * time.Minute), Kind: hubapi.KindAgent, Text: "好的，目录已核对。"},
			{Seq: 5, At: day.Add(65 * time.Minute), Kind: hubapi.KindUser, Text: "确认完成。"},
		}
		ctx1, cancel := context.WithCancel(context.Background())
		h.onItems = func(session string) error {
			if session == "s2" {
				cancel()
				return context.Canceled
			}
			return nil
		}
		if _, err := c.RunFast(ctx1); err == nil {
			t.Fatalf("expected cancelled RunFast to return error")
		}

		// Retry with a live context: s1 must still see Rewritten=true and scan the rewritten line 1 correction.
		h.onItems = nil
		h.sessions = h.sessions[:1]
		if n, err := c.RunFast(context.Background()); err != nil || n != 1 {
			t.Fatalf("retried RunFast after cancellation: n=%d err=%v, want n=1", n, err)
		}

		// Once committed, a follow-up RunFast with the same old daily cursor must NOT re-trigger Rewritten.
		now = now.Add(10 * time.Minute)
		if n, err := c.RunFast(context.Background()); err != nil || n != 0 {
			t.Fatalf("post-commit RunFast re-triggered rewrite: n=%d err=%v, want n=0", n, err)
		}
	})
}
