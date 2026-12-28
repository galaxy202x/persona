package curate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/pressure"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type pagedKBServer struct {
	pages         int
	pageDelay     time.Duration
	hangPage      int // 1-based page index that blocks until release; 0 = none
	peopleHang    bool
	peopleEntries []wire.KBEntry
	recentEntries []wire.KBEntry
	details       map[string]wire.KBDetail
	dayMsgs       map[string][]wire.KBDayMessage
	convs         []map[string]any
	convMsgs      map[string][]wire.AssistantMessage
	convMsgPages  int
	convMsgDelay  time.Duration
	convHangPage  int
	failProjects  atomic.Bool
	onPeopleList  func()
	recentCalls   atomic.Int32
	listPeopleCnt atomic.Int32
	convListCalls atomic.Int32
	convMsgCalls  map[string]int
	mu            sync.Mutex
	release       chan struct{}
}

func startPagedKBHub(t *testing.T, srv *pagedKBServer) *ext.Hub {
	t.Helper()
	if srv.release == nil {
		srv.release = make(chan struct{})
	}
	if srv.convMsgCalls == nil {
		srv.convMsgCalls = map[string]int{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	toExt, fromHub := io.Pipe()
	fromExt, toHub := io.Pipe()
	t.Cleanup(func() {
		select {
		case <-srv.release:
		default:
			close(srv.release)
		}
		cancel()
		_ = fromHub.Close()
		_ = toHub.Close()
		_ = toExt.Close()
		_ = fromExt.Close()
	})
	got := make(chan *ext.Hub, 1)
	prog := ext.Program{ID: "enkeep-memory", Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
		got <- h
		return nil, nil
	}}
	go func() { _ = ext.Serve(ctx, toExt, toHub, prog) }()

	var wmu sync.Mutex
	send := func(fr aggPipeFrame) {
		b, _ := json.Marshal(fr)
		wmu.Lock()
		defer wmu.Unlock()
		_, _ = fromHub.Write(append(b, '\n'))
	}
	go func() {
		sc := bufio.NewScanner(fromExt)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var f aggPipeFrame
			if json.Unmarshal(sc.Bytes(), &f) != nil || f.Method == "" {
				continue
			}
			go func(f aggPipeFrame) {
				out := aggPipeFrame{ID: f.ID}
				switch f.Method {
				case "kb.owner":
					out.Result, _ = json.Marshal(wire.KBOwner{Name: "Alex"})
				case "kb.recent":
					srv.recentCalls.Add(1)
					var p wire.KBRecentParams
					_ = json.Unmarshal(f.Params, &p)
					srv.mu.Lock()
					pages := srv.pages
					hangPage := srv.hangPage
					pageDelay := srv.pageDelay
					recentEntries := slices.Clone(srv.recentEntries)
					srv.mu.Unlock()
					if p.ByObserved {
						out.Result, _ = json.Marshal(wire.KBRecentResult{})
					} else if pages > 1 {
						page := p.Offset + 1
						if hangPage == page {
							select {
							case <-srv.release:
								return
							case <-ctx.Done():
								return
							}
						}
						if pageDelay > 0 {
							time.Sleep(pageDelay)
						}
						var next *int
						if page < pages {
							n := page
							next = &n
						}
						var items []wire.KBEntry
						if page == 1 {
							items = recentEntries
						}
						out.Result, _ = json.Marshal(wire.KBRecentResult{Items: items, NextOffset: next})
					} else {
						out.Result, _ = json.Marshal(wire.KBRecentResult{Items: recentEntries})
					}
				case "kb.list":
					var p wire.KBListParams
					_ = json.Unmarshal(f.Params, &p)
					switch p.Kind {
					case "people":
						srv.listPeopleCnt.Add(1)
						srv.mu.Lock()
						onPeopleList := srv.onPeopleList
						peopleHang := srv.peopleHang
						pages := srv.pages
						hangPage := srv.hangPage
						pageDelay := srv.pageDelay
						peopleEntries := slices.Clone(srv.peopleEntries)
						srv.mu.Unlock()
						if onPeopleList != nil {
							onPeopleList()
						}
						if peopleHang {
							select {
							case <-srv.release:
								return
							case <-ctx.Done():
								return
							}
						}
						if pages > 1 {
							page := p.Offset + 1
							if hangPage == page {
								select {
								case <-srv.release:
									return
								case <-ctx.Done():
									return
								}
							}
							if pageDelay > 0 {
								time.Sleep(pageDelay)
							}
							var next *int
							if page < pages {
								n := page
								next = &n
							}
							var items []wire.KBEntry
							if page == 1 {
								items = peopleEntries
							}
							out.Result, _ = json.Marshal(wire.KBListResult{Items: items, NextOffset: next})
						} else {
							out.Result, _ = json.Marshal(wire.KBListResult{Items: peopleEntries})
						}
					case "projects":
						if srv.failProjects.Load() {
							select {
							case <-srv.release:
								return
							case <-ctx.Done():
								return
							}
						}
						out.Result, _ = json.Marshal(wire.KBListResult{})
					default:
						out.Result, _ = json.Marshal(wire.KBListResult{})
					}
				case "kb.get":
					var p wire.KBGetParams
					_ = json.Unmarshal(f.Params, &p)
					srv.mu.Lock()
					d, ok := srv.details[p.Kind+"/"+p.ID]
					srv.mu.Unlock()
					if !ok {
						out.Error = &ext.Error{Code: wire.KBErrorCodeNotFound, Message: "missing"}
					} else {
						out.Result, _ = json.Marshal(wire.KBGetResult{Detail: d})
					}
				case "kb.day":
					var p wire.KBDayParams
					_ = json.Unmarshal(f.Params, &p)
					srv.mu.Lock()
					ms := srv.dayMsgs[p.ID]
					srv.mu.Unlock()
					out.Result, _ = json.Marshal(wire.KBDayResult{Day: p.Day, Messages: ms})
				case "assistant.conversations":
					srv.convListCalls.Add(1)
					srv.mu.Lock()
					items := slices.Clone(srv.convs)
					srv.mu.Unlock()
					out.Result, _ = json.Marshal(map[string]any{"items": items})
				case "assistant.messages":
					var p wire.AssistantMessagesParams
					_ = json.Unmarshal(f.Params, &p)
					srv.mu.Lock()
					srv.convMsgCalls[p.ID]++
					all := srv.convMsgs[p.ID]
					msgPages := srv.convMsgPages
					msgDelay := srv.convMsgDelay
					hangPage := srv.convHangPage
					srv.mu.Unlock()
					if msgPages > 1 {
						page := 1
						if p.AfterSeq != nil {
							page = *p.AfterSeq + 1
						}
						if hangPage == page {
							select {
							case <-srv.release:
								return
							case <-ctx.Done():
								return
							}
						}
						if msgDelay > 0 {
							time.Sleep(msgDelay)
						}
						var next *int
						if page < msgPages {
							n := page
							next = &n
						}
						var items []wire.AssistantMessage
						if page == 1 {
							items = all
						}
						out.Result, _ = json.Marshal(wire.AssistantMessagesResult{Messages: items, NextSeq: next})
					} else {
						var sinceT, untilT time.Time
						if p.Since != "" {
							sinceT, _ = time.Parse(time.RFC3339, p.Since)
						}
						if p.Until != "" {
							untilT, _ = time.Parse(time.RFC3339, p.Until)
						}
						var filtered []wire.AssistantMessage
						for _, m := range all {
							if !sinceT.IsZero() && m.At.Before(sinceT) {
								continue
							}
							if !untilT.IsZero() && !m.At.Before(untilT) {
								continue
							}
							filtered = append(filtered, m)
						}
						out.Result, _ = json.Marshal(wire.AssistantMessagesResult{Messages: filtered})
					}
				default:
					out.Result = json.RawMessage(`{}`)
				}
				send(out)
			}(f)
		}
	}()
	send(aggPipeFrame{ID: "init-1", Method: "initialize", Params: json.RawMessage(`{"protocol":1}`)})
	select {
	case h := <-got:
		return h
	case <-time.After(5 * time.Second):
		t.Fatal("fake paged kb hub did not initialize")
		return nil
	}
}

// TestStage1PerPageTimeoutAllowsTenSlowPagesAndFailsHungPage verifies per-page 120s
// bounding across Recent, List(people), and Day() (§6.8), plus 3-consecutive-unit-timeout abort.
func TestStage1PerPageTimeoutAllowsTenSlowPagesAndFailsHungPage(t *testing.T) {
	day := "2026-12-23"
	dayStart, _ := time.ParseInLocation("2006-01-02", day, time.UTC)

	t.Run("ten slow Recent and List pages succeed over per-page budget", func(t *testing.T) {
		srv := &pagedKBServer{
			pages:     10,
			pageDelay: 25 * time.Millisecond,
			recentEntries: []wire.KBEntry{
				{Kind: "chats", ID: "chat-1", Name: "Team Chat", Updated: dayStart.Add(time.Hour)},
			},
			peopleEntries: []wire.KBEntry{
				{Kind: "people", ID: "p1", Name: "Jordan"},
			},
		}
		hub := startPagedKBHub(t, srv)
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		c := &Curator{
			St:                          st,
			Src:                         convsrc.With(kbsrc.Hub{H: hub}, convsrc.Hub{H: hub}, time.UTC),
			Loc:                         time.UTC,
			Stage1ReadTimeout:           120 * time.Millisecond,
			Stage1OptionalSourceTimeout: 2 * time.Second,
		}
		ctx := withStage1ReadBudget(context.Background(), day, c.Stage1ReadTimeout)
		entries, err := c.src(ctx).Recent(ctx, dayStart, time.Time{})
		if err != nil || len(entries) < 1 {
			t.Fatalf("expected 10 slow recent pages to succeed, got len=%d err=%v", len(entries), err)
		}
		people, err := c.src(ctx).List(ctx, "people")
		if err != nil || len(people) != 1 {
			t.Fatalf("expected 10 slow people pages to succeed, got len=%d err=%v", len(people), err)
		}
	})

	t.Run("ten slow Day pages succeed over per-page budget", func(t *testing.T) {
		srv := &pagedKBServer{
			convs: []map[string]any{
				{"id": "c-slow", "title": "Slow Chat", "updated": dayStart.Add(2 * time.Hour), "origin": "user"},
			},
			convMsgs: map[string][]wire.AssistantMessage{
				"c-slow": {{Seq: 1, At: dayStart.Add(2 * time.Hour), Role: wire.AssistantRoleUser, Text: "Ten slow pages test."}},
			},
			convMsgPages: 10,
			convMsgDelay: 25 * time.Millisecond,
		}
		hub := startPagedKBHub(t, srv)
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		c := &Curator{
			St:                          st,
			Src:                         convsrc.With(kbsrc.Hub{H: hub}, convsrc.Hub{H: hub}, time.UTC),
			Loc:                         time.UTC,
			Stage1ReadTimeout:           120 * time.Millisecond,
			Stage1OptionalSourceTimeout: 2 * time.Second,
		}
		ctx := withStage1ReadBudget(context.Background(), day, c.Stage1ReadTimeout)
		t0 := time.Now()
		dayRes, err := c.src(ctx).Day(withStage1UnitScope(ctx, "chats/persona-c-slow"), "persona-c-slow", day)
		if err != nil || len(dayRes.Messages) != 1 {
			t.Fatalf("expected 10 slow Day() pages to succeed, got res=%+v err=%v", dayRes, err)
		}
		if time.Since(t0) < 200*time.Millisecond {
			t.Fatalf("expected 10 slow Day() pages to take >= 200ms, got %v", time.Since(t0))
		}
	})

	t.Run("single hung page in Recent and Day times out on schedule and records unit timeout", func(t *testing.T) {
		srv := &pagedKBServer{
			pages:        4,
			hangPage:     2,
			convMsgPages: 4,
			convHangPage: 2,
			convs: []map[string]any{
				{"id": "c-hang-1", "title": "Hang 1", "updated": dayStart.Add(time.Hour), "origin": "user"},
				{"id": "c-hang-2", "title": "Hang 2", "updated": dayStart.Add(2 * time.Hour), "origin": "user"},
				{"id": "c-hang-3", "title": "Hang 3", "updated": dayStart.Add(3 * time.Hour), "origin": "user"},
			},
		}
		hub := startPagedKBHub(t, srv)
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		c := &Curator{
			St:                          st,
			Src:                         convsrc.With(kbsrc.Hub{H: hub}, convsrc.Hub{H: hub}, time.UTC),
			Loc:                         time.UTC,
			Stage1ReadTimeout:           100 * time.Millisecond,
			Stage1OptionalSourceTimeout: 2 * time.Second,
		}
		ctx := withStage1ReadBudget(context.Background(), day, c.Stage1ReadTimeout)
		t0 := time.Now()
		_, err = c.src(ctx).Recent(ctx, dayStart, time.Time{})
		if !errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("expected ErrDailyStage1ReadTimeout on hung Recent page, got %v", err)
		}
		if time.Since(t0) > time.Second {
			t.Fatalf("hung Recent page timed out too slowly: %v", time.Since(t0))
		}

		// Day() on hung page times out on schedule and records a unit timeout (not silent skip).
		dayCtx := withStage1ReadBudget(context.Background(), day, c.Stage1ReadTimeout)
		unitCtx := withStage1UnitScope(dayCtx, "chats/persona-c-hang-1")
		t1 := time.Now()
		_, derr := c.src(unitCtx).Day(unitCtx, "persona-c-hang-1", day)
		if !errors.Is(derr, ErrDailyStage1ReadTimeout) {
			t.Fatalf("expected ErrDailyStage1ReadTimeout on hung Day() page, got %v", derr)
		}
		if time.Since(t1) > time.Second {
			t.Fatalf("hung Day() page timed out too slowly: %v", time.Since(t1))
		}
		if !stage1TrackerOf(dayCtx).hasUnitTimeout("chats/persona-c-hang-1") {
			t.Fatalf("hung Day() page must record unit timeout in stage1ReadTracker")
		}

		// 3 consecutive hung Day() units trigger the consecutive-timeout abort in units().
		srv.mu.Lock()
		srv.pages = 1
		srv.hangPage = 0
		srv.mu.Unlock()
		unitsCtx := withStage1ReadBudget(context.Background(), day, c.Stage1ReadTimeout)
		_, _, _, uerr := c.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(unitsCtx, day, nil)
		if !errors.Is(uerr, ErrDailyStage1ReadTimeout) {
			t.Fatalf("expected 3 consecutive hung Day() units to abort with ErrDailyStage1ReadTimeout, got %v", uerr)
		}
	})
}

type errListSource struct {
	kbsrc.Source
	listErr error
}

func (e errListSource) List(context.Context, string) ([]wire.KBEntry, error) {
	return nil, e.listErr
}

// TestPeopleListSingleReadPerDayDegradesOnTimeoutAndPropagatesPauseBeforeUnits verifies §2 & §6.4:
// - kb.list(people) is read once per day and shared across members, resolveAttendeePeople, and fetchKnownEntitiesWithBudget;
// - timeout logs once and degrades without retrying that day;
// - pause/suspend at the people list read returns verbatim before any unit is produced.
func TestPeopleListSingleReadPerDayDegradesOnTimeoutAndPropagatesPauseBeforeUnits(t *testing.T) {
	day := "2026-12-23"
	dayStart, _ := time.ParseInLocation("2006-01-02", day, time.UTC)

	runOnce := func(hangPeople bool) ([]Unit, *known, string, int32) {
		srv := &pagedKBServer{
			peopleHang: hangPeople,
			peopleEntries: []wire.KBEntry{
				{Kind: "people", ID: "p1", Name: "Jordan"},
				{Kind: "people", ID: "p2", Name: "Taylor"},
			},
			recentEntries: []wire.KBEntry{
				{Kind: "chats", ID: "chat-1", Name: "Design Sync", Updated: dayStart.Add(2 * time.Hour)},
			},
			details: map[string]wire.KBDetail{
				"chats/chat-1": {Kind: "chats", ID: "chat-1", Meta: json.RawMessage(`{"id":"chat-1","name":"Design Sync","kind":"group","members":["p1"]}`)},
				"people/p1":    {Kind: "people", ID: "p1", Meta: json.RawMessage(`{"id":"p1","name":"Jordan","aliases":["JD"]}`)},
			},
			dayMsgs: map[string][]wire.KBDayMessage{
				"chat-1": {{N: 1, Text: "09:00 p1: Let us ship the patch today."}},
			},
		}
		hub := startPagedKBHub(t, srv)
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		var logs []string
		c := &Curator{
			St:                          st,
			Src:                         kbsrc.Hub{H: hub},
			Loc:                         time.UTC,
			Stage1ReadTimeout:           100 * time.Millisecond,
			Stage1OptionalSourceTimeout: 500 * time.Millisecond,
			Logf:                        func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) },
		}
		ctx := withStage1ReadBudget(context.Background(), day, c.Stage1ReadTimeout)
		units, _, _, err := c.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(ctx, day, nil)
		if err != nil {
			t.Fatalf("units read failed (hangPeople=%v): %v", hangPeople, err)
		}
		k, err := c.fetchKnownEntitiesWithBudget(ctx, false, false, nil)
		if err != nil {
			t.Fatalf("fetchKnownEntitiesWithBudget failed (hangPeople=%v): %v", hangPeople, err)
		}
		_ = c.resolveAttendeePeople(ctx, []string{"Jordan"}, nil)
		_ = c.members(ctx, []string{"p2"}, false)
		return units, k, strings.Join(logs, "\n"), srv.listPeopleCnt.Load()
	}

	normalUnits, normalKnown, _, normalCalls := runOnce(false)
	degradedUnits, degradedKnown, degradedLogs, degradedCalls := runOnce(true)
	if normalCalls != 1 {
		t.Fatalf("expected kb.list(people) called once per day normally, got %d", normalCalls)
	}
	if degradedCalls != 1 {
		t.Fatalf("expected kb.list(people) called once per day on timeout (no retry), got %d", degradedCalls)
	}
	if len(normalUnits) != len(degradedUnits) || len(normalUnits) != 1 || normalUnits[0].Ref != degradedUnits[0].Ref || len(normalUnits[0].Lines) != len(degradedUnits[0].Lines) {
		t.Fatalf("units differ on people timeout: normal=%+v degraded=%+v", normalUnits, degradedUnits)
	}
	if normalKnown.people["p2"] != "Taylor" || degradedKnown.people["p2"] != "" {
		t.Fatalf("expected p2 name mapping to differ on degradation: normal=%q degraded=%q", normalKnown.people["p2"], degradedKnown.people["p2"])
	}
	if strings.Count(degradedLogs, "people list degraded") != 1 {
		t.Fatalf("expected exactly 1 degradation log line, got:\n%s", degradedLogs)
	}

	// §6.4: pause during people list returns verbatim before processing units, producing 0 units with missing names.
	t.Run("pause at people list stops before units", func(t *testing.T) {
		var c *Curator
		srv := &pagedKBServer{
			pages:     2,
			pageDelay: 10 * time.Millisecond,
			recentEntries: []wire.KBEntry{
				{Kind: "chats", ID: "chat-1", Name: "Design Sync", Updated: dayStart.Add(2 * time.Hour)},
			},
			details: map[string]wire.KBDetail{
				"chats/chat-1": {Kind: "chats", ID: "chat-1", Meta: json.RawMessage(`{"id":"chat-1","name":"Design Sync","kind":"group","members":["p1"]}`)},
			},
			dayMsgs: map[string][]wire.KBDayMessage{
				"chat-1": {{N: 1, Text: "09:00 p1: Should never be produced when paused."}},
			},
			onPeopleList: func() {
				c.SetPauseBackground(true)
			},
		}
		hub := startPagedKBHub(t, srv)
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		c = &Curator{
			St:                          st,
			Src:                         kbsrc.Hub{H: hub},
			Loc:                         time.UTC,
			Stage1ReadTimeout:           500 * time.Millisecond,
			Stage1OptionalSourceTimeout: 2 * time.Second,
		}
		ctx := withStage1ReadBudget(context.Background(), day, c.Stage1ReadTimeout)
		units, _, _, err := c.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(ctx, day, nil)
		if !errors.Is(err, ErrBackgroundPaused) {
			t.Fatalf("expected ErrBackgroundPaused from people list before units, got %v", err)
		}
		if len(units) != 0 {
			t.Fatalf("expected 0 units produced when paused at people list, got %+v", units)
		}
	})

	// Non-daily entry points: pause and suspend still propagate from fetchKnownEntitiesWithBudget.
	for _, wantErr := range []error{ErrBackgroundPaused, pressure.ErrSuspended} {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		c := &Curator{St: st, Src: errListSource{listErr: wantErr}, Loc: time.UTC}
		_, gotErr := c.fetchKnownEntitiesWithBudget(context.Background(), false, false, nil)
		if !errors.Is(gotErr, wantErr) {
			t.Fatalf("expected %v propagated from fetchKnownEntitiesWithBudget, got %v", wantErr, gotErr)
		}
	}
}

// TestStage1SourceCheckpointEndToEndRunDailyReuseAndExactMatch verifies §6.1 & §6.5:
// running full RunDaily with real convsrc.Hub + real hubapi.HTTP fails after reading
// conversations and to-dos, then retries:
//   - 0 spawned probes, 0 todo detail calls, 1 conversation list call, 1 todo list call;
//   - unit bodies, titles, and completion reasons match a single-pass baseline verbatim;
//   - stage1-sources.json is removed once Stage 1 completes.
func TestStage1SourceCheckpointEndToEndRunDailyReuseAndExactMatch(t *testing.T) {
	const day = "2026-12-23"
	dayStart := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

	var (
		todoListCnt atomic.Int32
		todoDetCnt  atomic.Int32
	)
	todoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/tasks":
			todoListCnt.Add(1)
			w.Header().Set(ext.TaskOwnerRowsHeader, "1")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tasks": []map[string]any{
					{
						"id":         "td1",
						"title":      "Release audit checklist",
						"status":     "done",
						"created_at": dayStart.Add(3 * time.Hour),
						"updated_at": dayStart.Add(4 * time.Hour),
					},
				},
			})
		case r.URL.Path == "/api/v1/modules/personal-todos/items":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		case strings.HasPrefix(r.URL.Path, "/api/v1/tasks/") && !strings.HasSuffix(r.URL.Path, "/decisions"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/tasks/")
			todoDetCnt.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"task": map[string]any{
					"id":          id,
					"title":       "Release audit checklist",
					"done_at":     dayStart.Add(4 * time.Hour),
					"done_reason": "verified on staging with zero regressions",
					"created_at":  dayStart.Add(3 * time.Hour),
					"updated_at":  dayStart.Add(4 * time.Hour),
				},
			})
		case strings.HasSuffix(r.URL.Path, "/decisions"):
			_ = json.NewEncoder(w).Encode(map[string]any{"decisions": []any{}})
		case r.URL.Path == "/api/v1/sessions" || r.URL.Path == "/api/v1/interactions/history" || r.URL.Path == "/api/v1/assistant":
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer todoSrv.Close()

	makeServer := func() *pagedKBServer {
		return &pagedKBServer{
			convs: []map[string]any{
				{"id": "spawn-keep", "title": "Supervisor Launch", "updated": dayStart.Add(2 * time.Hour), "origin": "spawned"},
				{"id": "spawn-drop", "title": "Bot Heartbeat", "updated": dayStart.Add(2*time.Hour + time.Minute), "origin": "spawned"},
			},
			convMsgs: map[string][]wire.AssistantMessage{
				"spawn-keep": {
					{Seq: 1, At: dayStart.Add(2 * time.Hour), Role: wire.AssistantRoleUser, Text: "Approve launch window for Thursday."},
					{Seq: 2, At: dayStart.Add(2*time.Hour + time.Minute), Role: wire.AssistantRoleAssistant, Text: "Launch window approved."},
				},
				"spawn-drop": {
					{Seq: 1, At: dayStart.Add(2*time.Hour + time.Minute), Role: wire.AssistantRoleAssistant, Text: "Automated cron tick."},
				},
			},
		}
	}

	makeCurator := func(dir string, srv *pagedKBServer) (*Curator, *aggCaptureModel) {
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Lock()
		if st.S.Cursors == nil {
			st.S.Cursors = map[string]string{}
		}
		if st.S.Cursors[contactsCursor] == "" {
			st.S.Cursors[contactsCursor] = "2026-12-22"
			if err := st.Save(); err != nil {
				st.Unlock()
				t.Fatal(err)
			}
		}
		st.Unlock()
		hub := startPagedKBHub(t, srv)
		cs := convsrc.With(kbsrc.Hub{H: hub}, convsrc.Hub{H: hub}, time.UTC)
		hh := &hubapi.HTTP{Base: todoSrv.URL, Token: "tok", Client: todoSrv.Client()}
		ss := srcs.With(cs, hh, time.UTC)
		cm := &aggCaptureModel{}
		return &Curator{
			St:                          st,
			Src:                         ss,
			Collect:                     ss,
			Hub:                         hh,
			Model:                       cm,
			Cfg:                         Defaults(),
			Loc:                         time.UTC,
			Now:                         func() time.Time { return dayStart.Add(12 * time.Hour) },
			Stage1ReadTimeout:           150 * time.Millisecond,
			Stage1OptionalSourceTimeout: 2 * time.Second,
			Logf:                        func(string, ...any) {},
		}, cm
	}

	collectDigestUsers := func(cm *aggCaptureModel) []string {
		cm.mu.Lock()
		defer cm.mu.Unlock()
		var out []string
		for _, r := range cm.requests {
			if r.Step == "daily" {
				out = append(out, r.User)
			}
		}
		sort.Strings(out)
		return out
	}

	// 1. Single-pass baseline.
	baseDir := t.TempDir()
	baseCur, baseModel := makeCurator(baseDir, makeServer())
	var baseS1SourcesRemoved bool
	baseCur.DailyStageHook = func(stage string) {
		if stage == DailyStageS1 {
			_, err := os.Stat(filepath.Join(DailyCheckpointDir(baseDir, day), dailyStage1Sources))
			baseS1SourcesRemoved = errors.Is(err, os.ErrNotExist)
		}
	}
	if _, err := baseCur.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("baseline RunDaily failed: %v", err)
	}
	if !baseS1SourcesRemoved {
		t.Fatalf("expected stage1-sources.json removed right after Stage 1 (before Stage 2) in baseline")
	}
	baseUsers := collectDigestUsers(baseModel)
	if len(baseUsers) == 0 {
		t.Fatalf("expected non-empty digest model inputs in baseline")
	}
	joinedBase := strings.Join(baseUsers, "\n")
	for _, want := range []string{
		"Approve launch window for Thursday.",
		"Supervisor Launch",
		"Release audit checklist",
		"verified on staging with zero regressions",
	} {
		if !strings.Contains(joinedBase, want) {
			t.Fatalf("baseline model input missing %q:\n%s", want, joinedBase)
		}
	}
	if _, err := os.Stat(filepath.Join(DailyCheckpointDir(baseDir, day), dailyStage1Sources)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stage1-sources.json removed after Stage 1 completion, stat err=%v", err)
	}

	// 2. Interrupted attempt 1 (fails at kb.list:projects AFTER conversations and to-dos were read).
	retryDir := t.TempDir()
	srv := makeServer()
	srv.failProjects.Store(true)
	c1, _ := makeCurator(retryDir, srv)
	if _, err := c1.RunDaily(context.Background(), day, false); !errors.Is(err, ErrDailyStage1ReadTimeout) {
		t.Fatalf("attempt 1 expected ErrDailyStage1ReadTimeout at projects list, got %v", err)
	}
	ckptPath := filepath.Join(DailyCheckpointDir(retryDir, day), dailyStage1Sources)
	fi, err := os.Stat(ckptPath)
	if err != nil {
		t.Fatalf("expected stage1-sources.json persisted on attempt 1 failure: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions on stage1-sources.json, got %o", fi.Mode().Perm())
	}

	// 3. Retry attempt 2 on same data dir with projects failure cleared.
	srv.failProjects.Store(false)
	srv.convListCalls.Store(0)
	srv.mu.Lock()
	srv.convMsgCalls = map[string]int{}
	srv.mu.Unlock()
	todoListCnt.Store(0)
	todoDetCnt.Store(0)

	c2, retryModel := makeCurator(retryDir, srv)
	var (
		s1HookFired      bool
		s1SourcesRemoved bool
		s1ConvListCnt    int32
		s1TodoListCnt    int32
		s1TodoDetCnt     int32
		s1DropCalls      int
		s1KeepCalls      int
	)
	c2.DailyStageHook = func(stage string) {
		if stage == DailyStageS1 {
			s1HookFired = true
			_, err := os.Stat(ckptPath)
			s1SourcesRemoved = errors.Is(err, os.ErrNotExist)
			s1ConvListCnt = srv.convListCalls.Load()
			s1TodoListCnt = todoListCnt.Load()
			s1TodoDetCnt = todoDetCnt.Load()
			srv.mu.Lock()
			s1DropCalls = srv.convMsgCalls["spawn-drop"]
			s1KeepCalls = srv.convMsgCalls["spawn-keep"]
			srv.mu.Unlock()
		}
	}
	if _, err := c2.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("retry RunDaily failed: %v", err)
	}
	if !s1HookFired {
		t.Fatalf("expected DailyStageS1 hook to fire during retry")
	}
	if !s1SourcesRemoved {
		t.Fatalf("expected stage1-sources.json removed right after Stage 1 (before Stage 2) on retry")
	}
	if s1ConvListCnt != 1 {
		t.Fatalf("expected 1 conversation list call in Stage 1 on retry, got %d", s1ConvListCnt)
	}
	if s1TodoListCnt != 1 {
		t.Fatalf("expected 1 todo list call in Stage 1 on retry, got %d", s1TodoListCnt)
	}
	if s1TodoDetCnt != 0 {
		t.Fatalf("expected 0 todo detail calls in Stage 1 on retry, got %d", s1TodoDetCnt)
	}
	if s1DropCalls != 0 {
		t.Fatalf("expected 0 probe calls for excluded spawn-drop on retry, got %d", s1DropCalls)
	}
	if s1KeepCalls != 1 {
		// 0 probe calls + 1 Day() read call for spawn-keep.
		t.Fatalf("expected 1 total message call for spawn-keep (0 probe + 1 Day), got %d", s1KeepCalls)
	}

	retryUsers := collectDigestUsers(retryModel)
	if !slices.Equal(baseUsers, retryUsers) {
		t.Fatalf("retry model inputs differ from single-pass baseline:\n--- BASE ---\n%s\n--- RETRY ---\n%s",
			strings.Join(baseUsers, "\n---\n"), strings.Join(retryUsers, "\n---\n"))
	}
	if _, err := os.Stat(ckptPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stage1-sources.json removed after retry Stage 1 completion, stat err=%v", err)
	}
}

// TestStage1ConversationDeletionBeforeRetryDoesNotTriggerRefusalRetry verifies §6.2:
// deleting 3 of 4 conversations before retry lets the day finish cleanly without
// triggering ErrDailyReadRefusedRetry or the proportional refusal guard.
func TestStage1ConversationDeletionBeforeRetryDoesNotTriggerRefusalRetry(t *testing.T) {
	const day = "2026-12-23"
	dayStart := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

	srv := &pagedKBServer{
		convs: []map[string]any{
			{"id": "c1", "title": "Conv 1", "updated": dayStart.Add(1 * time.Hour), "origin": "spawned"},
			{"id": "c2", "title": "Conv 2", "updated": dayStart.Add(2 * time.Hour), "origin": "spawned"},
			{"id": "c3", "title": "Conv 3", "updated": dayStart.Add(3 * time.Hour), "origin": "spawned"},
			{"id": "c4", "title": "Conv 4", "updated": dayStart.Add(4 * time.Hour), "origin": "spawned"},
		},
		convMsgs: map[string][]wire.AssistantMessage{
			"c1": {{Seq: 1, At: dayStart.Add(1 * time.Hour), Role: wire.AssistantRoleUser, Text: "Message 1."}},
			"c2": {{Seq: 1, At: dayStart.Add(2 * time.Hour), Role: wire.AssistantRoleUser, Text: "Message 2."}},
			"c3": {{Seq: 1, At: dayStart.Add(3 * time.Hour), Role: wire.AssistantRoleUser, Text: "Message 3."}},
			"c4": {{Seq: 1, At: dayStart.Add(4 * time.Hour), Role: wire.AssistantRoleUser, Text: "Message 4."}},
		},
	}
	srv.failProjects.Store(true)

	dir := t.TempDir()
	makeC := func() *Curator {
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		hub := startPagedKBHub(t, srv)
		cs := convsrc.With(kbsrc.Hub{H: hub}, convsrc.Hub{H: hub}, time.UTC)
		return &Curator{
			St:                          st,
			Src:                         cs,
			Model:                       &aggCaptureModel{},
			Cfg:                         Defaults(),
			Loc:                         time.UTC,
			Now:                         func() time.Time { return dayStart.Add(12 * time.Hour) },
			Stage1ReadTimeout:           150 * time.Millisecond,
			Stage1OptionalSourceTimeout: 2 * time.Second,
			Logf:                        func(string, ...any) {},
		}
	}

	if _, err := makeC().RunDaily(context.Background(), day, false); !errors.Is(err, ErrDailyStage1ReadTimeout) {
		t.Fatalf("attempt 1 expected timeout at projects, got %v", err)
	}

	// Delete 3 conversations before retry, leaving only c4.
	srv.failProjects.Store(false)
	srv.mu.Lock()
	srv.convs = srv.convs[3:4]
	delete(srv.convMsgs, "c1")
	delete(srv.convMsgs, "c2")
	delete(srv.convMsgs, "c3")
	srv.mu.Unlock()

	if _, err := makeC().RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("retry after deleting 3 of 4 conversations must succeed without ErrDailyReadRefusedRetry, got %v", err)
	}
}

// TestStage1SourceCheckpointInvalidation verifies §6.5: changing any of Day, Since,
// Until, PromptVersion, or Ruleset invalidates and removes stage1-sources.json.
func TestStage1SourceCheckpointInvalidation(t *testing.T) {
	const day = "2026-12-23"
	dayStart := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.AddDate(0, 0, 1)

	cases := []struct {
		name      string
		day       string
		since     time.Time
		until     time.Time
		promptVer string
		ruleset   string
	}{
		{"day mismatch", "2026-12-24", dayStart, dayEnd, schema.DailyPrompt, schema.Ruleset},
		{"since mismatch", day, dayStart.Add(time.Hour), dayEnd, schema.DailyPrompt, schema.Ruleset},
		{"until mismatch", day, dayStart, dayEnd.Add(time.Hour), schema.DailyPrompt, schema.Ruleset},
		{"prompt_version mismatch", day, dayStart, dayEnd, schema.DailyPrompt + "-v2", schema.Ruleset},
		{"ruleset mismatch", day, dayStart, dayEnd, schema.DailyPrompt, schema.Ruleset + "-v2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cp, err := openDailyCheckpoint(dir, day, false, time.Now, func(string, ...any) {})
			if err != nil {
				t.Fatal(err)
			}
			sc := cp.openStage1Sources(dayStart, dayEnd, schema.DailyPrompt, schema.Ruleset)
			sc.save("assistant.conversations.probe", map[string]bool{"c1": true})

			ckptPath := filepath.Join(cp.dir, dailyStage1Sources)
			if tc.day != day {
				// Simulate a stale file carrying another day inside this checkpoint dir.
				b, _ := os.ReadFile(ckptPath)
				b = []byte(strings.Replace(string(b), day, tc.day, 1))
				if err := os.WriteFile(ckptPath, b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			sc2 := cp.openStage1Sources(tc.since, tc.until, tc.promptVer, tc.ruleset)
			var got map[string]bool
			if sc2.load("assistant.conversations.probe", &got) {
				t.Fatalf("expected checkpoint invalidated on %s, but load succeeded: %v", tc.name, got)
			}
			if _, err := os.Stat(ckptPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected invalidated stage1-sources.json removed on %s, stat err=%v", tc.name, err)
			}
		})
	}

	// Corrupt checkpoint file is discarded and removed so sources are re-read cleanly.
	t.Run("corrupt checkpoint discarded and re-read", func(t *testing.T) {
		dir := t.TempDir()
		cp, err := openDailyCheckpoint(dir, day, false, time.Now, func(string, ...any) {})
		if err != nil {
			t.Fatal(err)
		}
		ckptPath := filepath.Join(cp.dir, dailyStage1Sources)
		if err := os.WriteFile(ckptPath, []byte("{corrupt json"), 0o600); err != nil {
			t.Fatal(err)
		}
		sc := cp.openStage1Sources(dayStart, dayEnd, schema.DailyPrompt, schema.Ruleset)
		var got map[string]bool
		if sc.load("assistant.conversations.probe", &got) {
			t.Fatalf("corrupt checkpoint must not load")
		}
		if _, err := os.Stat(ckptPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("corrupt stage1-sources.json must be removed, stat err=%v", err)
		}
	})

	// Dry-run pass must never write stage1-sources.json.
	t.Run("dry-run does not write checkpoint", func(t *testing.T) {
		dir := t.TempDir()
		srv := &pagedKBServer{
			convs: []map[string]any{
				{"id": "s1", "title": "Dry Sup", "updated": dayStart.Add(time.Hour), "origin": "spawned"},
			},
			convMsgs: map[string][]wire.AssistantMessage{
				"s1": {{Seq: 1, At: dayStart.Add(time.Hour), Role: wire.AssistantRoleUser, Text: "Dry run message."}},
			},
		}
		hub := startPagedKBHub(t, srv)
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		cs := convsrc.With(kbsrc.Hub{H: hub}, convsrc.Hub{H: hub}, time.UTC)
		c := &Curator{
			St:                          st,
			Src:                         cs,
			Loc:                         time.UTC,
			Stage1ReadTimeout:           500 * time.Millisecond,
			Stage1OptionalSourceTimeout: 2 * time.Second,
			Logf:                        func(string, ...any) {},
		}
		cp, err := openDailyCheckpoint(dir, day, false, c.now, c.logf)
		if err != nil {
			t.Fatal(err)
		}
		ctx := withDryRunContext(withStage1SourceCache(
			withStage1ReadBudget(context.Background(), day, c.Stage1ReadTimeout),
			cp.openStage1Sources(dayStart, dayEnd, schema.DailyPrompt, schema.Ruleset),
		))
		if _, _, _, err := c.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(ctx, day, nil); err != nil {
			t.Fatalf("dry-run read failed: %v", err)
		}
		ckptPath := filepath.Join(cp.dir, dailyStage1Sources)
		if _, err := os.Stat(ckptPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dry-run must not write stage1-sources.json, stat err=%v", err)
		}
	})

	// Private recording marked private after checkpoint is saved is filtered out on retry.
	t.Run("recording marked private after checkpoint is not read on retry", func(t *testing.T) {
		dir := t.TempDir()
		srv := &pagedKBServer{
			recentEntries: []wire.KBEntry{
				{Kind: "recordings", ID: "rec-1", Name: "Morning Sync", Updated: dayStart.Add(time.Hour)},
			},
			details: map[string]wire.KBDetail{
				"recordings/rec-1": {
					Kind:    "recordings",
					ID:      "rec-1",
					Meta:    json.RawMessage(`{"id":"rec-1","name":"Morning Sync","started_at":"2026-12-23T01:00:00Z"}`),
					Summary: "01:00 Alex: Public notes.",
				},
			},
			convs: []map[string]any{
				{"id": "s1", "title": "Sup", "updated": dayStart.Add(2 * time.Hour), "origin": "spawned"},
			},
			convMsgs: map[string][]wire.AssistantMessage{
				"s1": {{Seq: 1, At: dayStart.Add(2 * time.Hour), Role: wire.AssistantRoleUser, Text: "Check agenda."}},
			},
		}
		srv.failProjects.Store(true)
		makeC := func() (*Curator, *aggCaptureModel) {
			st, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			hub := startPagedKBHub(t, srv)
			cs := convsrc.With(kbsrc.Hub{H: hub}, convsrc.Hub{H: hub}, time.UTC)
			cm := &aggCaptureModel{}
			return &Curator{
				St:                          st,
				Src:                         cs,
				Model:                       cm,
				Cfg:                         Defaults(),
				Loc:                         time.UTC,
				Now:                         func() time.Time { return dayStart.Add(12 * time.Hour) },
				Stage1ReadTimeout:           150 * time.Millisecond,
				Stage1OptionalSourceTimeout: 2 * time.Second,
				Logf:                        func(string, ...any) {},
			}, cm
		}
		c1, _ := makeC()
		if _, err := c1.RunDaily(context.Background(), day, false); !errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("attempt 1 expected timeout at projects, got %v", err)
		}
		// Mark rec-1 private before retry.
		srv.failProjects.Store(false)
		srv.mu.Lock()
		srv.details["recordings/rec-1"] = wire.KBDetail{
			Kind:    "recordings",
			ID:      "rec-1",
			Meta:    json.RawMessage(`{"id":"rec-1","name":"Morning Sync","private":true,"started_at":"2026-12-23T01:00:00Z"}`),
			Summary: "01:00 Alex: Secret private notes.",
		}
		srv.mu.Unlock()

		c2, cm2 := makeC()
		if _, err := c2.RunDaily(context.Background(), day, false); err != nil {
			t.Fatalf("retry RunDaily failed: %v", err)
		}
		cm2.mu.Lock()
		defer cm2.mu.Unlock()
		for _, r := range cm2.requests {
			if strings.Contains(r.User, "Secret private notes.") || strings.Contains(r.User, "rec-1") {
				t.Fatalf("private recording leaked on retry: %s", r.User)
			}
		}
	})
}

// TestStage1UnverifiedConversationsAllTimeoutStillCompletesDay verifies that when
// 4 unverified conversations all time out in Day() (including end-of-S1 retry),
// they do not trigger the 3-consecutive-unit-timeout abort: the day completes,
// other units remain intact, and the log records unverified_skipped=4.
func TestStage1UnverifiedConversationsAllTimeoutStillCompletesDay(t *testing.T) {
	const day = "2026-12-23"
	dayStart := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

	srv := &pagedKBServer{
		recentEntries: []wire.KBEntry{
			{Kind: "chats", ID: "dm-ok", Name: "Healthy Chat", Updated: dayStart.Add(time.Hour)},
		},
		details: map[string]wire.KBDetail{
			"chats/dm-ok": {Kind: "chats", ID: "dm-ok", Meta: json.RawMessage(`{"id":"dm-ok","name":"Healthy Chat","kind":"dm","mine":true}`)},
		},
		dayMsgs: map[string][]wire.KBDayMessage{
			"dm-ok": {{N: 1, Text: "09:00 Alex: Healthy chat unit stays intact."}},
		},
		convs: []map[string]any{
			{"id": "u1", "title": "Unverified 1", "updated": dayStart.Add(1 * time.Hour), "origin": "spawned"},
			{"id": "u2", "title": "Unverified 2", "updated": dayStart.Add(2 * time.Hour), "origin": "spawned"},
			{"id": "u3", "title": "Unverified 3", "updated": dayStart.Add(3 * time.Hour), "origin": "spawned"},
			{"id": "u4", "title": "Unverified 4", "updated": dayStart.Add(4 * time.Hour), "origin": "spawned"},
		},
		convMsgPages: 2,
		convHangPage: 1, // every probe and every Day() call for u1..u4 hangs and times out
	}
	hub := startPagedKBHub(t, srv)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var logMu sync.Mutex
	var logs []string
	cs := convsrc.With(kbsrc.Hub{H: hub}, convsrc.Hub{H: hub}, time.UTC)
	cm := &aggCaptureModel{}
	c := &Curator{
		St:                          st,
		Src:                         cs,
		Model:                       cm,
		Cfg:                         Defaults(),
		Loc:                         time.UTC,
		Now:                         func() time.Time { return dayStart.Add(12 * time.Hour) },
		Stage1ReadTimeout:           60 * time.Millisecond,
		Stage1OptionalSourceTimeout: 2 * time.Second,
		Logf: func(format string, args ...any) {
			logMu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			logMu.Unlock()
		},
	}

	if _, err := c.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("RunDaily should complete when 4 unverified conversations time out, got %v", err)
	}
	cm.mu.Lock()
	var blob strings.Builder
	for _, r := range cm.requests {
		blob.WriteString(r.User)
		blob.WriteByte('\n')
	}
	cm.mu.Unlock()
	if !strings.Contains(blob.String(), "Healthy chat unit stays intact.") {
		t.Fatalf("expected healthy chat unit in model inputs, got:\n%s", blob.String())
	}
	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joined, "unverified_skipped=4") {
		t.Fatalf("expected unverified_skipped=4 in logs, got:\n%s", joined)
	}
}
