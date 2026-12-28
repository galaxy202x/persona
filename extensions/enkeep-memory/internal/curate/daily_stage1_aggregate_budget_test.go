package curate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type aggPipeFrame struct {
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *ext.Error      `json:"error,omitempty"`
}

type aggFakeKBServer struct {
	day              string
	refuseByObserved bool
	hangMethod       string // "kb.recent" | "kb.recent(by_observed)" | "kb.list:docs:observed_since"
	delayPerRPC      time.Duration
	recentEntries    []wire.KBEntry
	observedEntries  []wire.KBEntry
	listRecordings   []wire.KBEntry
	details          map[string]wire.KBDetail
	dayMessages      map[string][]wire.KBDayMessage
	inListingPhase   atomic.Bool
	listingRecGets   atomic.Int64
	totalRecGets     map[string]int
	mu               sync.Mutex
	releaseHangs     chan struct{}
}

func startAggFakeKBHub(t *testing.T, srv *aggFakeKBServer) *ext.Hub {
	t.Helper()
	if srv.releaseHangs == nil {
		srv.releaseHangs = make(chan struct{})
	}
	if srv.totalRecGets == nil {
		srv.totalRecGets = map[string]int{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	toExt, fromHub := io.Pipe()
	fromExt, toHub := io.Pipe()
	t.Cleanup(func() {
		select {
		case <-srv.releaseHangs:
		default:
			close(srv.releaseHangs)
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
		sc.Buffer(make([]byte, 1<<16), 1<<24)
		for sc.Scan() {
			var fr aggPipeFrame
			if json.Unmarshal(sc.Bytes(), &fr) != nil || fr.Method == "" {
				continue
			}
			go func(fr aggPipeFrame) {
				out := aggPipeFrame{ID: fr.ID}
				if srv.delayPerRPC > 0 && (fr.Method == "kb.recent" || fr.Method == "kb.list") {
					select {
					case <-time.After(srv.delayPerRPC):
					case <-srv.releaseHangs:
						return
					case <-ctx.Done():
						return
					}
				}
				switch fr.Method {
				case "kb.owner":
					out.Result, _ = json.Marshal(wire.KBOwner{Name: "Alex Rivera"})
				case "kb.recent":
					var p wire.KBRecentParams
					_ = json.Unmarshal(fr.Params, &p)
					if p.ByObserved {
						if srv.hangMethod == "kb.recent(by_observed)" {
							<-srv.releaseHangs
							return
						}
						if srv.refuseByObserved {
							out.Error = &ext.Error{Code: wire.KBErrorCodeInvalidParams, Message: "unknown param by_observed"}
						} else {
							out.Result, _ = json.Marshal(wire.KBRecentResult{Items: srv.observedEntries})
						}
					} else {
						if srv.hangMethod == "kb.recent" {
							<-srv.releaseHangs
							return
						}
						out.Result, _ = json.Marshal(wire.KBRecentResult{Items: srv.recentEntries})
					}
				case "kb.list":
					var p wire.KBListParams
					_ = json.Unmarshal(fr.Params, &p)
					if p.ObservedSince != "" && srv.hangMethod == "kb.list:"+p.Kind+":observed_since" {
						<-srv.releaseHangs
						return
					}
					if p.Kind == "recordings" {
						out.Result, _ = json.Marshal(wire.KBListResult{Items: srv.listRecordings})
					} else if p.ObservedSince != "" && p.Kind == "docs" {
						out.Result, _ = json.Marshal(wire.KBListResult{Items: srv.observedEntries})
					} else {
						out.Result, _ = json.Marshal(wire.KBListResult{})
					}
				case "kb.get":
					var p wire.KBGetParams
					_ = json.Unmarshal(fr.Params, &p)
					if p.Kind == "recordings" {
						if srv.inListingPhase.Load() {
							srv.listingRecGets.Add(1)
						}
						srv.mu.Lock()
						srv.totalRecGets[p.ID]++
						srv.mu.Unlock()
					}
					if d, ok := srv.details[p.Kind+"/"+p.ID]; ok {
						out.Result, _ = json.Marshal(wire.KBGetResult{Detail: d})
					} else {
						out.Error = &ext.Error{Code: wire.KBErrorCodeNotFound, Message: "not found"}
					}
				case "kb.day":
					var p wire.KBDayParams
					_ = json.Unmarshal(fr.Params, &p)
					if msgs, ok := srv.dayMessages[p.ID]; ok {
						out.Result, _ = json.Marshal(wire.KBDayResult{Day: p.Day, Messages: msgs})
					} else {
						out.Error = &ext.Error{Code: wire.KBErrorCodeNotFound, Message: "not found"}
					}
				default:
					out.Error = &ext.Error{Code: "unknown_method", Message: fr.Method}
				}
				send(out)
			}(fr)
		}
	}()
	send(aggPipeFrame{ID: "init-1", Method: "initialize", Params: json.RawMessage(`{"protocol":1}`)})
	select {
	case h := <-got:
		return h
	case <-time.After(5 * time.Second):
		t.Fatal("fake kb hub did not initialize")
		return nil
	}
}

type aggFakeConvReader struct {
	delay time.Duration
	hang  bool
}

func (r *aggFakeConvReader) Conversations(ctx context.Context, _, _ time.Time) ([]convsrc.Conversation, error) {
	if r.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if r.delay > 0 {
		select {
		case <-time.After(r.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, nil
}

func (r *aggFakeConvReader) Messages(context.Context, string, time.Time, time.Time) ([]convsrc.Turn, error) {
	return nil, nil
}

type aggFakeHubAPI struct {
	hubapi.None
	delayPerSource time.Duration
	hangSource     string // "todos" | "agents" | "memory" | "ledger"
	onAgents       func()
	todosFn        func(context.Context, time.Time) ([]hubapi.Todo, error)
	mu             sync.Mutex
	called         []string
	hangElapsed    time.Duration
}

func (h *aggFakeHubAPI) record(name string) {
	h.mu.Lock()
	h.called = append(h.called, name)
	h.mu.Unlock()
}

func (h *aggFakeHubAPI) waitOrHang(ctx context.Context, name string) error {
	h.record(name)
	if h.hangSource == name {
		if _, hasDeadline := ctx.Deadline(); hasDeadline {
			t0 := time.Now()
			<-ctx.Done()
			h.mu.Lock()
			h.hangElapsed = time.Since(t0)
			h.mu.Unlock()
			return ctx.Err()
		}
		return nil
	}
	if h.delayPerSource > 0 {
		select {
		case <-time.After(h.delayPerSource):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (h *aggFakeHubAPI) Sessions(ctx context.Context, _ time.Time) ([]hubapi.Session, error) {
	if err := h.waitOrHang(ctx, "agents"); err != nil {
		return nil, err
	}
	if h.onAgents != nil {
		h.onAgents()
	}
	return nil, nil
}

func (h *aggFakeHubAPI) Interactions(ctx context.Context, _ hubapi.InteractionsQuery) ([]hubapi.Interaction, error) {
	if err := h.waitOrHang(ctx, "asks"); err != nil {
		return nil, err
	}
	return nil, nil
}

func (h *aggFakeHubAPI) Todos(ctx context.Context, since time.Time) ([]hubapi.Todo, error) {
	if h.todosFn != nil {
		h.record("todos")
		return h.todosFn(ctx, since)
	}
	if err := h.waitOrHang(ctx, "todos"); err != nil {
		return nil, err
	}
	return nil, nil
}

func (h *aggFakeHubAPI) TodoDecisions(context.Context, string) ([]hubapi.Decision, error) {
	return nil, nil
}

func (h *aggFakeHubAPI) AboutMe(ctx context.Context) (string, error) {
	if err := h.waitOrHang(ctx, "about"); err != nil {
		return "", err
	}
	return "", nil
}

func (h *aggFakeHubAPI) Memories(ctx context.Context, _ bool) ([]hubapi.MemoryFile, error) {
	if err := h.waitOrHang(ctx, "memory"); err != nil {
		return nil, err
	}
	return nil, nil
}

func (h *aggFakeHubAPI) Ledger(ctx context.Context, _ hubapi.LedgerQuery) ([]hubapi.LedgerEntry, error) {
	if err := h.waitOrHang(ctx, "ledger"); err != nil {
		return nil, err
	}
	return nil, nil
}

type aggCaptureModel struct {
	mu       sync.Mutex
	requests []model.Request
}

func (m *aggCaptureModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.mu.Lock()
	m.requests = append(m.requests, r)
	m.mu.Unlock()
	if r.Step == "triage" {
		return model.Response{Text: `{"units":[]}`}, nil
	}
	if r.Step == "daily" {
		return model.Response{Text: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`}, nil
	}
	return model.Response{Text: `{"entries":[]}`}, nil
}

func newAggTestCurator(t *testing.T, day string, srv *aggFakeKBServer, convR convsrc.Reader, hapi *aggFakeHubAPI, perRPC, aggLimit time.Duration) (*Curator, *store.Store, *srcs.Source, *aggCaptureModel, *[]string, *sync.Mutex) {
	t.Helper()
	hub := startAggFakeKBHub(t, srv)
	withConv := convsrc.With(kbsrc.Hub{H: hub, Ext: "enkeep-memory"}, convR, time.UTC)
	withSrc := srcs.With(withConv, hapi, time.UTC)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	var logMu sync.Mutex
	var logs []string
	logf := func(f string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(f, args...))
		logMu.Unlock()
	}
	withConv.Logf = logf
	withSrc.Logf = logf
	cm := &aggCaptureModel{}
	c := &Curator{
		Src:                         withSrc,
		Collect:                     withSrc,
		Hub:                         hapi,
		Model:                       cm,
		St:                          st,
		Cfg:                         Defaults(),
		Loc:                         time.UTC,
		Now:                         func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) },
		Logf:                        logf,
		Stage1ReadTimeout:           perRPC,
		Stage1OptionalSourceTimeout: aggLimit,
	}
	return c, st, withSrc, cm, &logs, &logMu
}

func baseChatServer(day string) *aggFakeKBServer {
	dayStart, _ := time.Parse("2006-01-02", day)
	dmMeta, _ := json.Marshal(map[string]any{
		"id": "dm-garden", "name": "Garden Chat", "kind": "dm", "source": "chat", "mine": true,
	})
	return &aggFakeKBServer{
		day: day,
		recentEntries: []wire.KBEntry{
			{Kind: "chats", ID: "dm-garden", Name: "Garden Chat", Updated: dayStart.Add(10 * time.Hour)},
		},
		details: map[string]wire.KBDetail{
			"chats/dm-garden": {Kind: "chats", ID: "dm-garden", Meta: dmMeta},
		},
		dayMessages: map[string][]wire.KBDayMessage{
			"dm-garden": {{N: 1, Text: "10:00 Alex Rivera: Let us plant basil next spring."}},
		},
	}
}

// TestDailyStage1AggregateRecentSucceedsBeyondSingleRPCTimeout verifies that when
// every source stays within the per-RPC timeout while the sum across all sources
// exceeds the old single-call ceiling, RunDaily completes and logs per-source timings.
func TestDailyStage1AggregateRecentSucceedsBeyondSingleRPCTimeout(t *testing.T) {
	const day = "2026-12-20"
	srv := baseChatServer(day)
	srv.delayPerRPC = 30 * time.Millisecond
	convR := &aggFakeConvReader{delay: 30 * time.Millisecond}
	hapi := &aggFakeHubAPI{delayPerSource: 30 * time.Millisecond}

	// Single-RPC limit is 90ms; 9 timed steps x 30ms = ~270ms >> 90ms old total limit.
	c, _, _, _, logs, logMu := newAggTestCurator(t, day, srv, convR, hapi, 90*time.Millisecond, 3*time.Second)
	start := time.Now()
	if _, err := c.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("RunDaily failed when aggregate exceeded single-RPC timeout: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
		t.Fatalf("elapsed = %v, expected aggregate duration > single-RPC timeout (90ms)", elapsed)
	}

	logMu.Lock()
	joined := strings.Join(*logs, "\n")
	logMu.Unlock()
	for _, want := range []string{
		"source=kb.recent pages=1",
		"source=kb.observed pages=1",
		"source=recordings.filter count=",
		"source=assistant.conversations count=",
		"source=agents count=",
		"source=asks count=",
		"source=todos count=",
		"source=about count=",
		"source=memory count=",
		"source=ledger count=",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing stage-1 per-source log %q in:\n%s", want, joined)
		}
	}
	for _, forbidden := range []string{"Garden Chat", "plant basil", "Alex Rivera", "dm-garden"} {
		for _, line := range strings.Split(joined, "\n") {
			if strings.Contains(line, "stage1 read:") && strings.Contains(line, forbidden) {
				t.Errorf("stage1 read log leaked content %q: %s", forbidden, line)
			}
		}
	}
}

// TestDailyStage1RequiredKBRPCHangReportsExactRPC verifies that when any required
// KB RPC hangs, Stage 1 fails at the per-RPC timeout (not the aggregate ceiling)
// and reports the exact RPC interface and elapsed duration.
func TestDailyStage1RequiredKBRPCHangReportsExactRPC(t *testing.T) {
	const day = "2026-12-20"
	cases := []struct {
		name             string
		refuseByObserved bool
		hangMethod       string
		wantRPC          string
	}{
		{name: "kb_recent", hangMethod: "kb.recent", wantRPC: "kb.recent"},
		{name: "kb_recent_by_observed", hangMethod: "kb.recent(by_observed)", wantRPC: "kb.recent(by_observed)"},
		{name: "kb_list_observed_since", refuseByObserved: true, hangMethod: "kb.list:docs:observed_since", wantRPC: "kb.list:docs:observed_since"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := baseChatServer(day)
			srv.refuseByObserved = tc.refuseByObserved
			srv.hangMethod = tc.hangMethod
			c, _, _, _, _, _ := newAggTestCurator(t, day, srv, &aggFakeConvReader{}, &aggFakeHubAPI{}, 45*time.Millisecond, 2*time.Second)

			start := time.Now()
			_, err := c.RunDaily(context.Background(), day, false)
			elapsed := time.Since(start)
			if !errors.Is(err, ErrDailyStage1ReadTimeout) {
				t.Fatalf("err = %v, want ErrDailyStage1ReadTimeout", err)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err must not wrap context.DeadlineExceeded: %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantRPC) || !strings.Contains(err.Error(), "after ") {
				t.Fatalf("err = %q, want exact RPC %q and elapsed duration", err.Error(), tc.wantRPC)
			}
			if tc.wantRPC != "kb.recent" && strings.Contains(err.Error(), "kb.recent after ") {
				t.Fatalf("err misreported non-base RPC as kb.recent: %q", err.Error())
			}
			if elapsed > 1*time.Second {
				t.Fatalf("hung RPC waited %v (aggregate cap?) instead of per-RPC 45ms timeout", elapsed)
			}
		})
	}
}

// TestDailyStage1SkippableSourceHangSkipsAndRecords verifies that a hanging
// optional source times out at the optional-source fallback ceiling (not the
// per-RPC timeout or the aggregate cap), is skipped and recorded in
// State.Sources, and lets the day finish cleanly.
func TestDailyStage1SkippableSourceHangSkipsAndRecords(t *testing.T) {
	const day = "2026-12-20"
	srv := baseChatServer(day)
	hapi := &aggFakeHubAPI{hangSource: "todos"}
	c, st, _, _, logs, logMu := newAggTestCurator(t, day, srv, &aggFakeConvReader{}, hapi, 40*time.Millisecond, 5*time.Second)
	c.Stage1OptionalSourceTimeout = 100 * time.Millisecond

	if _, err := c.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("RunDaily failed when skippable todos hung: %v", err)
	}
	hapi.mu.Lock()
	hangElapsed := hapi.hangElapsed
	hapi.mu.Unlock()
	if hangElapsed < 80*time.Millisecond || hangElapsed > 1*time.Second {
		t.Fatalf("skippable hang waited %v (want ~100ms optional-source ceiling, > 40ms per-RPC and << 5s aggregate)", hangElapsed)
	}
	st.Lock()
	todoStatus := st.S.Sources["S5/todos"]
	st.Unlock()
	if todoStatus == nil || todoStatus.Available || todoStatus.Missing != "error" || todoStatus.Note == "" {
		t.Fatalf("expected S5/todos failure recorded in State.Sources, got %+v", todoStatus)
	}
	logMu.Lock()
	joined := strings.Join(*logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joined, "kind=todos") || !strings.Contains(joined, "skipped=true") {
		t.Fatalf("expected skipped timeout log for todos, got:\n%s", joined)
	}
}

// TestDailyStage1OptionalMultiRequestSourcePreservesAllEntriesBeyondPerRPCTimeout
// verifies that an optional source issuing multiple short requests whose total
// duration exceeds Stage1ReadTimeout (120s in prod) but stays within
// Stage1OptionalSourceTimeout (10m in prod) preserves every entry without skipping.
func TestDailyStage1OptionalMultiRequestSourcePreservesAllEntriesBeyondPerRPCTimeout(t *testing.T) {
	const day = "2026-12-20"
	dayStart, _ := time.Parse("2006-01-02", day)
	srv := baseChatServer(day)
	titles := []string{
		"Garden watering checklist alpha",
		"Garden watering checklist beta",
		"Garden watering checklist gamma",
		"Garden watering checklist delta",
	}
	hapi := &aggFakeHubAPI{
		todosFn: func(ctx context.Context, _ time.Time) ([]hubapi.Todo, error) {
			out := make([]hubapi.Todo, 0, len(titles))
			for i, title := range titles {
				// Simulate paginated list + serial per-item hydration: 4 x 35ms = 140ms > 60ms per-RPC timeout.
				select {
				case <-time.After(35 * time.Millisecond):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				at := dayStart.Add(time.Duration(9+i) * time.Hour)
				out = append(out, hubapi.Todo{
					ID:      fmt.Sprintf("todo-%d", i+1),
					Title:   title,
					Created: at,
					Updated: at,
				})
			}
			return out, nil
		},
	}
	c, st, _, cm, logs, logMu := newAggTestCurator(t, day, srv, &aggFakeConvReader{}, hapi, 60*time.Millisecond, 3*time.Second)
	c.Stage1OptionalSourceTimeout = 600 * time.Millisecond

	if _, err := c.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("RunDaily failed: %v", err)
	}
	st.Lock()
	todoStatus := st.S.Sources["S5/todos"]
	st.Unlock()
	if todoStatus == nil || !todoStatus.Available || todoStatus.Missing != "" || todoStatus.Units != len(titles) {
		t.Fatalf("S5/todos status = %+v, want Available=true Missing=\"\" Units=%d", todoStatus, len(titles))
	}
	cm.mu.Lock()
	var allModelText strings.Builder
	for _, r := range cm.requests {
		allModelText.WriteString(r.User)
		allModelText.WriteByte('\n')
	}
	cm.mu.Unlock()
	blob := allModelText.String()
	for _, title := range titles {
		if !strings.Contains(blob, title) {
			t.Errorf("todo entry %q missing from model input (dropped by premature timeout?)", title)
		}
	}
	logMu.Lock()
	joined := strings.Join(*logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joined, "source=todos count=4") {
		t.Errorf("missing stage1 read log for all 4 todos:\n%s", joined)
	}
	if strings.Contains(joined, "kind=todos") && strings.Contains(joined, "skipped=true") {
		t.Errorf("todos unexpectedly timed out and skipped:\n%s", joined)
	}
}

// TestDailyStage1AggregateReadPauseStopsPromptly verifies pause_background and
// parent cancellation stop an aggregate Stage-1 read promptly before subsequent sources.
func TestDailyStage1AggregateReadPauseStopsPromptly(t *testing.T) {
	const day = "2026-12-20"
	t.Run("pause_background", func(t *testing.T) {
		srv := baseChatServer(day)
		var c *Curator
		hapi := &aggFakeHubAPI{
			onAgents: func() { c.SetPauseBackground(true) },
		}
		var st *store.Store
		c, st, _, _, _, _ = newAggTestCurator(t, day, srv, &aggFakeConvReader{}, hapi, 200*time.Millisecond, 2*time.Second)

		_, err := c.RunDaily(context.Background(), day, false)
		if !errors.Is(err, ErrBackgroundPaused) {
			t.Fatalf("err = %v, want ErrBackgroundPaused", err)
		}
		hapi.mu.Lock()
		called := slices.Clone(hapi.called)
		hapi.mu.Unlock()
		for _, skipped := range []string{"asks", "todos", "about", "memory", "ledger"} {
			if slices.Contains(called, skipped) {
				t.Fatalf("source %q ran after pause_background during aggregate read: called=%v", skipped, called)
			}
		}
		probe := ReadDailyProbe(st.Dir)
		if len(probe.Days) != 1 || !probe.Days[0].GracefulStop || probe.Days[0].StopReason == "" {
			t.Fatalf("expected graceful stop checkpoint with StopReason, got %+v", probe.Days)
		}
	})

	t.Run("parent_cancel", func(t *testing.T) {
		srv := baseChatServer(day)
		ctx, cancel := context.WithCancel(context.Background())
		hapi := &aggFakeHubAPI{onAgents: cancel}
		c, _, _, _, _, _ := newAggTestCurator(t, day, srv, &aggFakeConvReader{}, hapi, 200*time.Millisecond, 2*time.Second)

		_, err := c.RunDaily(ctx, day, false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("parent cancel must not be classified as ErrDailyStage1ReadTimeout: %v", err)
		}
	})
}

// TestDailyStage1PrivateRecordingZeroListingGetsAndNeverLeaks verifies Requirement 6:
// listing never fetches recording details (0 kb.get calls), and a recording marked
// private only in detail metadata (no private tag on list entry) never enters units,
// never reaches model inputs, and its title never appears.
func TestDailyStage1PrivateRecordingZeroListingGetsAndNeverLeaks(t *testing.T) {
	const day = "2026-12-20"
	dayStart, _ := time.Parse("2006-01-02", day)
	const secretTitle = "Classified Vault Secret"
	const secretBody = "Vault passcode 9999 never disclose"
	const publicTitle = "Public Garden Sync"
	const publicBody = "We watered the basil and mint beds at noon."

	pubMeta, _ := json.Marshal(map[string]any{
		"id": "r-public", "title": publicTitle, "started_at": dayStart.Add(11 * time.Hour).Format(time.RFC3339),
	})
	secMeta, _ := json.Marshal(map[string]any{
		"id": "r-secret", "title": secretTitle, "private": true, "started_at": dayStart.Add(12 * time.Hour).Format(time.RFC3339),
	})
	futMeta, _ := json.Marshal(map[string]any{
		"id": "r-future", "title": "Future Unrelated Recording", "started_at": dayStart.Add(36 * time.Hour).Format(time.RFC3339),
	})

	srv := &aggFakeKBServer{
		day: day,
		recentEntries: []wire.KBEntry{
			{Kind: "recordings", ID: "r-public", Name: publicTitle, Updated: dayStart.Add(11 * time.Hour)},
			{Kind: "recordings", ID: "r-secret", Name: secretTitle, Updated: dayStart.Add(12 * time.Hour)}, // NO private tag in list!
			{Kind: "recordings", ID: "r-future", Name: "Future Unrelated Recording", Updated: dayStart.Add(36 * time.Hour)},
		},
		details: map[string]wire.KBDetail{
			"recordings/r-public": {Kind: "recordings", ID: "r-public", Meta: pubMeta, Summary: publicBody},
			"recordings/r-secret": {Kind: "recordings", ID: "r-secret", Meta: secMeta, Summary: secretBody},
			"recordings/r-future": {Kind: "recordings", ID: "r-future", Meta: futMeta, Summary: "future text"},
		},
	}

	c, st, withSrc, cm, logs, logMu := newAggTestCurator(t, day, srv, &aggFakeConvReader{}, &aggFakeHubAPI{}, 200*time.Millisecond, 2*time.Second)

	// 1. Direct listing stage check: 0 recording kb.get calls during Recent.
	srv.inListingPhase.Store(true)
	listed, err := withSrc.Recent(context.Background(), dayStart, time.Time{})
	srv.inListingPhase.Store(false)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(listed) != 3 {
		t.Fatalf("Recent returned %d entries, want 3", len(listed))
	}
	if gets := srv.listingRecGets.Load(); gets != 0 {
		t.Fatalf("Recent fetched recording detail %d time(s), want 0", gets)
	}

	// 2. Full RunDaily check: r-secret never enters units or model input, title never appears, r-future never fetched.
	if _, err := c.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	srv.mu.Lock()
	futureGets := srv.totalRecGets["r-future"]
	srv.mu.Unlock()
	if futureGets != 0 {
		t.Fatalf("future recording outside day was fetched via kb.get %d time(s), want 0", futureGets)
	}

	cm.mu.Lock()
	reqs := slices.Clone(cm.requests)
	cm.mu.Unlock()
	if len(reqs) == 0 {
		t.Fatalf("expected public recording to reach model, got 0 model requests")
	}
	sawPublic := false
	for _, r := range reqs {
		blob := r.System + "\n" + r.User
		if strings.Contains(blob, secretTitle) || strings.Contains(blob, secretBody) || strings.Contains(blob, "r-secret") {
			t.Fatalf("private recording leaked into model request (%s): %s", r.Step, blob)
		}
		if strings.Contains(blob, publicTitle) || strings.Contains(blob, publicBody) {
			sawPublic = true
		}
	}
	if !sawPublic {
		t.Fatalf("public recording did not reach model input")
	}

	logMu.Lock()
	joinedLogs := strings.Join(*logs, "\n")
	logMu.Unlock()
	if strings.Contains(joinedLogs, secretTitle) || strings.Contains(joinedLogs, secretBody) {
		t.Fatalf("private recording title/body leaked into logs:\n%s", joinedLogs)
	}

	st.Lock()
	rawState, _ := json.Marshal(st.S)
	st.Unlock()
	if strings.Contains(string(rawState), secretTitle) || strings.Contains(string(rawState), secretBody) {
		t.Fatalf("private recording title/body leaked into state.json")
	}
}

// TestDailyStage1TwoOptionalSourcesHitCapStillSucceedsAndRequiredCapFails verifies §3:
// without the 20m aggregate ceiling, two optional sources both hitting their own 10m caps
// still allow the day to complete, while a required source exceeding its own 10m cap still fails the day.
func TestDailyStage1TwoOptionalSourcesHitCapStillSucceedsAndRequiredCapFails(t *testing.T) {
	const day = "2026-12-20"

	t.Run("two optional sources hit their own caps and day completes", func(t *testing.T) {
		srv := baseChatServer(day)
		convR := &aggFakeConvReader{hang: true}
		hapi := &aggFakeHubAPI{hangSource: "todos"}
		c, _, _, _, _, _ := newAggTestCurator(t, day, srv, convR, hapi, 500*time.Millisecond, 100*time.Millisecond)

		start := time.Now()
		if _, err := c.RunDaily(context.Background(), day, false); err != nil {
			t.Fatalf("RunDaily should succeed when two optional sources each hit their own source cap: %v", err)
		}
		if elapsed := time.Since(start); elapsed < 180*time.Millisecond {
			t.Fatalf("elapsed = %v, expected both optional sources to hit ~100ms source caps", elapsed)
		}
	})

	t.Run("required source exceeding its own cap fails the day", func(t *testing.T) {
		srv := baseChatServer(day)
		srv.delayPerRPC = 150 * time.Millisecond
		c, _, _, _, _, _ := newAggTestCurator(t, day, srv, &aggFakeConvReader{}, &aggFakeHubAPI{}, 500*time.Millisecond, 80*time.Millisecond)

		_, err := c.RunDaily(context.Background(), day, false)
		if !errors.Is(err, ErrDailyStage1ReadTimeout) {
			t.Fatalf("expected ErrDailyStage1ReadTimeout when required kb.recent exceeds source cap, got %v", err)
		}
	})
}
