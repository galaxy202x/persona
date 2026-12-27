package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func mustCheckView(t *testing.T, v *wire.View) []byte {
	t.Helper()
	if v == nil {
		t.Fatal("nil view")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	if err := wire.CheckViewJSON(raw); err != nil {
		t.Fatalf("wire.CheckViewJSON failed: %v\nview: %s", err, raw)
	}
	return raw
}

func TestAggregateGapOverflowAndMalformedRecords(t *testing.T) {
	largeGap := int64(10_000_000_000_000) // overflows time.Duration(gap)*time.Millisecond
	maxGap := int64(math.MaxInt64)
	negGap := int64(-1)
	validGap := int64(60_000)

	entries := []wire.MachineUsageEntry{
		{Engine: "codex", Model: "gpt-5", AgeMs: 1000, GapMs: &largeGap, Input: coldInput},
		{Engine: "codex", Model: "gpt-5", AgeMs: 2000, GapMs: &maxGap, Input: coldInput},
		// Malformed records that must be ignored rather than corrupting aggregates.
		{Engine: "codex", Model: "gpt-5", AgeMs: -1000, Input: 100, CacheRead: 900},
		{Engine: "codex", Model: "gpt-5", AgeMs: 1000, GapMs: &negGap, Input: coldInput},
		{Engine: "codex", Model: "gpt-5", AgeMs: 1000, Input: -50, CacheRead: 100},
		{Engine: "codex", Model: "gpt-5", AgeMs: 1000, Input: 200, CacheRead: -10},
		{Engine: "codex", Model: "gpt-5", AgeMs: 1000, Input: 100, CacheWrite: -5},
		{Engine: "codex", Model: "gpt-5", AgeMs: 1000, Input: 100, Output: -1},
		{Engine: "agy", Model: "gemini-2.5-pro", AgeMs: 3000, GapMs: &validGap, Input: 100, CacheRead: 900},
	}

	s := aggregate(entries, time.Hour)
	if s.total.steps != 3 {
		t.Fatalf("expected 3 valid steps, got %d (%+v)", s.total.steps, s.total)
	}
	if s.gaps[5].steps != 2 || s.gaps[5].cold != 2 {
		t.Fatalf("large/max gaps should land in >60m bucket 5, got bucket1=%+v bucket5=%+v", s.gaps[1], s.gaps[5])
	}
	if s.gaps[1].steps != 1 || s.gaps[1].cold != 0 {
		t.Fatalf("expected only valid 60s gap in bucket 1, got %+v", s.gaps[1])
	}

	// Verify addCount never underflows or signed-overflows on negative or max operands.
	if got := addCount(-10, math.MaxInt64); got != math.MaxInt64 {
		t.Fatalf("addCount(-10, MaxInt64) = %d, want %d", got, int64(math.MaxInt64))
	}
	if got := addCount(100, -50); got != 100 {
		t.Fatalf("addCount(100, -50) = %d, want 100", got)
	}
	if got := addCount(math.MaxInt64-5, 100); got != math.MaxInt64 {
		t.Fatalf("addCount(MaxInt64-5, 100) = %d, want MaxInt64", got)
	}

	// Verify directly constructed metrics with negative or zero-total counters reject hit computation.
	for _, m := range []metrics{
		{},
		{input: -50, read: 100},
		{write: -1, read: 100},
		{input: 200, read: -10},
	} {
		if ratio, ok := m.hit(); ok || ratio != 0 {
			t.Fatalf("metrics%+v.hit() = (%v, %v), want (0, false)", m, ratio, ok)
		}
	}
	// Verify extreme non-negative counters (including MaxInt64) yield finite ratios in [0, 1].
	for _, tc := range []struct {
		m       metrics
		wantMin float64
		wantMax float64
	}{
		{metrics{input: math.MaxInt64}, 0, 0},
		{metrics{read: math.MaxInt64}, 1, 1},
		{metrics{input: math.MaxInt64, write: math.MaxInt64, read: math.MaxInt64}, 0.33, 0.34},
	} {
		ratio, ok := tc.m.hit()
		if !ok || math.IsNaN(ratio) || math.IsInf(ratio, 0) || ratio < tc.wantMin || ratio > tc.wantMax {
			t.Fatalf("metrics%+v.hit() = (%v, %v), want finite in [%v, %v]", tc.m, ratio, ok, tc.wantMin, tc.wantMax)
		}
	}

	// Negative-only entries must produce a valid empty view, never an invalid Progress ratio.
	badOnly := &wire.MachineUsageSnapshot{Entries: []wire.MachineUsageEntry{
		{Engine: "codex", Model: "gpt-5", AgeMs: 1000, Input: -50, CacheRead: 100},
		{Engine: "codex", Model: "gpt-5", AgeMs: 1000, Input: 200, CacheRead: -10},
	}}
	for _, params := range []wire.UIParams{
		{Locale: "en", Contribution: OverviewID},
		{Locale: "en", Contribution: PageID},
		{Locale: "en", Contribution: PageID, State: "24h:detail"},
	} {
		v := view(params, badOnly, "")
		mustCheckView(t, v)
		if v.Sections[0].Items[0].Text != messages["en"]["empty"] {
			t.Fatalf("expected empty view for negative-only snapshot, got %+v", v.Sections)
		}
	}
}

func TestViewProtocolBoundsAndFallbacks(t *testing.T) {
	t.Run("detail matrix chunks more than 7 engines", func(t *testing.T) {
		entries := make([]wire.MachineUsageEntry, 0, 10)
		for i := range 10 {
			entries = append(entries, wire.MachineUsageEntry{
				Engine:    wire.MachineUsageEngine(fmt.Sprintf("engine-%02d", i)),
				Model:     "gpt-5",
				AgeMs:     1000,
				Input:     100,
				CacheRead: 900,
			})
		}
		v := view(wire.UIParams{Locale: "en", Contribution: PageID, State: "24h:detail"}, &wire.MachineUsageSnapshot{Entries: entries}, "")
		mustCheckView(t, v)
		// 1 summary-by-gap table + 2 engine matrix tables (7 + 3 engines).
		if got := len(v.Sections[0].Items); got != 3 {
			t.Fatalf("expected 3 tables in intervals section (all + 2 matrix chunks), got %d", got)
		}
		if len(v.Sections[0].Items[1].Columns) != 8 || len(v.Sections[0].Items[2].Columns) != 4 {
			t.Fatalf("unexpected matrix column counts: %d and %d",
				len(v.Sections[0].Items[1].Columns), len(v.Sections[0].Items[2].Columns))
		}
	})

	t.Run("empty and whitespace engine or model produce valid labels", func(t *testing.T) {
		gap := int64(60_000)
		snapshot := &wire.MachineUsageSnapshot{Entries: []wire.MachineUsageEntry{
			{Engine: "", Model: "", AgeMs: 1000, GapMs: &gap, Input: coldInput},
			{Engine: "   ", Model: "   ", AgeMs: 2000, Input: 100, CacheRead: 900},
			{Engine: "codex", Model: "", AgeMs: 3000, Input: 100, CacheRead: 900},
			{Engine: "codex", Model: wire.MachineUsageModelOther, AgeMs: 4000, Input: 100, CacheRead: 900},
		}}
		for _, params := range []wire.UIParams{
			{Locale: "en", Contribution: OverviewID},
			{Locale: "en", Contribution: PageID},
			{Locale: "en", Contribution: PageID, State: "24h:detail"},
		} {
			mustCheckView(t, view(params, snapshot, ""))
		}
		// Empty model and explicit "other" under codex should merge into a single group.
		s := aggregate(snapshot.Entries, 24*time.Hour)
		codexGroups := 0
		for g := range s.groups {
			if g.engine == "codex" {
				codexGroups++
			}
		}
		if codexGroups != 1 {
			t.Fatalf("expected empty model and other to merge under codex, got %d groups", codexGroups)
		}
	})

	t.Run("overlong UTF-8 engine and model names are safely truncated", func(t *testing.T) {
		longEngine := wire.MachineUsageEngine(strings.Repeat("引擎", 120)) // 240 runes > 40 and > 200
		longModel := wire.MachineUsageModel(strings.Repeat("模型", 1200))  // 2400 runes > 2000
		gap := int64(120_000)
		snapshot := &wire.MachineUsageSnapshot{Entries: []wire.MachineUsageEntry{
			{Engine: longEngine, Model: longModel, AgeMs: 1000, GapMs: &gap, Input: coldInput},
		}}
		for _, params := range []wire.UIParams{
			{Locale: "zh-Hans", Contribution: PageID},
			{Locale: "zh-Hans", Contribution: PageID, State: "24h:detail"},
		} {
			raw := mustCheckView(t, view(params, snapshot, ""))
			if !utf8.Valid(raw) {
				t.Fatal("truncated view JSON is not valid UTF-8")
			}
		}
	})

	t.Run("high cardinality respects chart PointsMost and view ItemsMost", func(t *testing.T) {
		entries := make([]wire.MachineUsageEntry, 0, 400)
		gap := int64(60_000)
		// 130 engines (> 120 PointsMost) and 390 distinct (engine, model) pairs (> 300 ItemsMost).
		for e := range 130 {
			for m := range 3 {
				entries = append(entries, wire.MachineUsageEntry{
					Engine:    wire.MachineUsageEngine(fmt.Sprintf("eng-%03d", e)),
					Model:     wire.MachineUsageModel(fmt.Sprintf("mod-%03d", m)),
					AgeMs:     1000,
					GapMs:     &gap,
					Input:     coldInput,
					CacheRead: 0,
				})
			}
		}
		snapshot := &wire.MachineUsageSnapshot{Entries: entries}
		mainView := view(wire.UIParams{Locale: "en", Contribution: PageID}, snapshot, "")
		mustCheckView(t, mainView)
		if mainView.Sections[0].Footer != messages["en"]["truncated"] {
			t.Fatalf("clipped main view must set truncated footer, got %q", mainView.Sections[0].Footer)
		}
		detailView := view(wire.UIParams{Locale: "en", Contribution: PageID, State: "24h:detail"}, snapshot, "")
		mustCheckView(t, detailView)

		// Extreme engine cardinality in details (> 300 tables if unclipped).
		manyEngines := make([]wire.MachineUsageEntry, 0, 2200)
		for e := range 2200 {
			manyEngines = append(manyEngines, wire.MachineUsageEntry{
				Engine:    wire.MachineUsageEngine(fmt.Sprintf("e-%04d", e)),
				Model:     "gpt-5",
				AgeMs:     1000,
				GapMs:     &gap,
				Input:     coldInput,
				CacheRead: 0,
			})
		}
		extremeDetail := view(wire.UIParams{Locale: "en", Contribution: PageID, State: "24h:detail"}, &wire.MachineUsageSnapshot{Entries: manyEngines}, "")
		mustCheckView(t, extremeDetail)
		if extremeDetail.Sections[0].Footer != messages["en"]["truncated"] {
			t.Fatalf("clipped detail view must set truncated footer, got %q", extremeDetail.Sections[0].Footer)
		}
	})

	t.Run("detail budget split handles all clipping regimes without overflowing ItemsMost", func(t *testing.T) {
		budget := wire.ItemsMost - 2
		for _, tc := range []struct {
			name        string
			matrixNeed  int
			coldNeed    int
			wantMatrix  int
			wantCold    int
			wantClipped bool
		}{
			{"fits", 10, 20, 10, 20, false},
			{"exact_fit", 149, 149, 149, 149, false},
			{"matrix_heavy", 315, 22, budget - 22, 22, true},
			{"cold_heavy_exceeds_budget", 1, 300, 1, budget - 1, true},
			{"cold_heavy_moderate_matrix", 10, 295, 10, budget - 10, true},
			{"both_heavy", 200, 200, budget / 2, budget - budget/2, true},
		} {
			gotM, gotC, gotClipped := splitDetailBudget(tc.matrixNeed, tc.coldNeed, budget)
			if gotM != tc.wantMatrix || gotC != tc.wantCold || gotClipped != tc.wantClipped {
				t.Fatalf("%s: splitDetailBudget(%d, %d, %d) = (%d, %d, %v), want (%d, %d, %v)",
					tc.name, tc.matrixNeed, tc.coldNeed, budget, gotM, gotC, gotClipped,
					tc.wantMatrix, tc.wantCold, tc.wantClipped)
			}
			if gotM < 0 || gotC < 0 || gotM+gotC > budget {
				t.Fatalf("%s: invalid allocation (%d, %d) for budget %d", tc.name, gotM, gotC, budget)
			}
		}

		// End-to-end detail render when cold groups alone exceed wire.ItemsMost tables:
		// matrix table must still be preserved and total view items must stay <= wire.ItemsMost.
		gap := int64(60_000)
		manyCold := make([]wire.MachineUsageEntry, 0, 30_000)
		for i := range 30_000 {
			manyCold = append(manyCold, wire.MachineUsageEntry{
				Engine: "codex",
				Model:  wire.MachineUsageModel(fmt.Sprintf("cold-%05d", i)),
				AgeMs:  1000,
				GapMs:  &gap,
				Input:  coldInput,
			})
		}
		coldDetail := view(wire.UIParams{Locale: "en", Contribution: PageID, State: "24h:detail"}, &wire.MachineUsageSnapshot{Entries: manyCold}, "")
		totalItems := 0
		for _, sec := range coldDetail.Sections {
			totalItems += len(sec.Items)
		}
		if totalItems != wire.ItemsMost {
			t.Fatalf("expected clipped cold-heavy detail view to have %d items, got %d", wire.ItemsMost, totalItems)
		}
		if len(coldDetail.Sections[0].Items) != 2 {
			t.Fatalf("expected overall + 1 engine matrix table in intervals section, got %d", len(coldDetail.Sections[0].Items))
		}
		if len(coldDetail.Sections[1].Items) != wire.ItemsMost-3 {
			t.Fatalf("expected %d clipped cold tables, got %d", wire.ItemsMost-3, len(coldDetail.Sections[1].Items))
		}
		if coldDetail.Sections[0].Footer != messages["en"]["truncated"] {
			t.Fatalf("cold-clipped detail view must set truncated footer, got %q", coldDetail.Sections[0].Footer)
		}
		if err := wire.CheckView(coldDetail); err != nil {
			t.Fatalf("cold-heavy detail view failed wire.CheckView: %v", err)
		}
	})

	t.Run("detail view keeps back button on empty window and unavailable state", func(t *testing.T) {
		oldOnly := &wire.MachineUsageSnapshot{Entries: []wire.MachineUsageEntry{
			{Engine: "codex", Model: "gpt-5", AgeMs: (2 * time.Hour).Milliseconds(), Input: 100, CacheRead: 900},
		}}
		emptyDetail := view(wire.UIParams{
			Locale:       "en",
			Contribution: PageID,
			State:        "7d:detail",
			Action:       "window",
			Values:       map[string]string{"window": "1h"},
		}, oldOnly, "")
		mustCheckView(t, emptyDetail)
		if emptyDetail.State != "1h:detail" {
			t.Fatalf("expected state 1h:detail, got %q", emptyDetail.State)
		}
		if !hasAction(emptyDetail, "back") {
			t.Fatalf("empty detail view trapped user without back button: %+v", emptyDetail.Sections)
		}

		unavailDetail := view(wire.UIParams{Locale: "en", Contribution: PageID, State: "24h:detail"}, nil, "unavailable")
		mustCheckView(t, unavailDetail)
		if !hasAction(unavailDetail, "back") {
			t.Fatalf("unavailable detail view trapped user without back button: %+v", unavailDetail.Sections)
		}
	})

	t.Run("nil data with empty problem key falls back safely and card keeps overview title", func(t *testing.T) {
		v := view(wire.UIParams{Locale: "en", Contribution: PageID}, nil, "")
		mustCheckView(t, v)
		if v.Sections[0].Items[0].Text != messages["en"]["unavailable"] {
			t.Fatalf("expected unavailable fallback, got %q", v.Sections[0].Items[0].Text)
		}
		cardEmpty := view(wire.UIParams{Locale: "en", Contribution: OverviewID}, &wire.MachineUsageSnapshot{}, "")
		mustCheckView(t, cardEmpty)
		if cardEmpty.Title != messages["en"]["overview"] {
			t.Fatalf("expected overview title on empty card, got %q", cardEmpty.Title)
		}
		cardUnavail := view(wire.UIParams{Locale: "en", Contribution: OverviewID}, nil, "unavailable")
		mustCheckView(t, cardUnavail)
		if cardUnavail.Title != messages["en"]["overview"] {
			t.Fatalf("expected overview title on unavailable card, got %q", cardUnavail.Title)
		}
	})
}

func hasAction(v *wire.View, id string) bool {
	for _, s := range v.Sections {
		for _, item := range s.Items {
			if item.Action != nil && item.Action.ID == id {
				return true
			}
		}
	}
	return false
}

func TestProgramNilSafetyAndCancellationPropagation(t *testing.T) {
	prog := Program()

	if _, err := prog.Init(t.Context(), nil, nil); err == nil {
		t.Fatal("expected error for nil init")
	}
	if _, err := prog.UI[PageID].Render(t.Context(), nil); err == nil {
		t.Fatal("expected error for nil render request")
	}
	if res, err := prog.UI[PageID].Action(t.Context(), nil); err == nil || res != nil {
		t.Fatalf("expected (nil, err) for nil action request, got (%+v, %v)", res, err)
	}

	// Configure a valid machine and permission, then call Render with Hub == nil.
	init := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{"usage_machine":"here"}`),
		Granted: wire.Permissions{Hub: []string{"machines.usage.read"}},
	}}
	if _, err := prog.Init(t.Context(), init, nil); err != nil {
		t.Fatalf("init: %v", err)
	}
	req := &ext.UIRequest{UIParams: wire.UIParams{Contribution: PageID, Locale: "en"}}
	v, err := prog.UI[PageID].Render(t.Context(), req)
	if err != nil {
		t.Fatalf("nil hub should degrade to unavailable view, got error: %v", err)
	}
	mustCheckView(t, v)
	if v.Sections[0].Items[0].Text != messages["en"]["unavailable"] {
		t.Fatalf("expected unavailable message for nil hub, got %q", v.Sections[0].Items[0].Text)
	}

	// Nil context defaults cleanly instead of panicking.
	//nolint:staticcheck // intentionally exercising nil-ctx defensive path
	if v, err := prog.UI[PageID].Render(nil, req); err != nil || v == nil {
		t.Fatalf("nil context should not fail or panic: (%+v, %v)", v, err)
	}

	// Pre-cancelled context must propagate context.Canceled instead of returning an unavailable view.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if v, err := prog.UI[PageID].Render(canceledCtx, req); !errors.Is(err, context.Canceled) || v != nil {
		t.Fatalf("expected (nil, context.Canceled), got (%+v, %v)", v, err)
	}
	if res, err := prog.UI[PageID].Action(canceledCtx, req); !errors.Is(err, context.Canceled) || res != nil {
		t.Fatalf("expected (nil, context.Canceled) from action, got (%+v, %v)", res, err)
	}

	// Expired deadline context must propagate context.DeadlineExceeded instead of swallowing into unavailable view.
	expiredCtx, expireCancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer expireCancel()
	if v, err := prog.UI[PageID].Render(expiredCtx, req); !errors.Is(err, context.DeadlineExceeded) || v != nil {
		t.Fatalf("expected (nil, context.DeadlineExceeded), got (%+v, %v)", v, err)
	}

	// In-flight cancellation over real stdio RPC must propagate error, never swallow into unavailable view.
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	serveCtx, stopServe := context.WithCancel(t.Context())
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- ext.Serve(serveCtx, inR, outW, Program())
	}()
	defer func() {
		stopServe()
		_ = inW.Close()
		_ = outR.Close()
		<-serveDone
	}()

	writeFrame := func(payload string) {
		t.Helper()
		if _, err := io.WriteString(inW, payload+"\n"); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}
	dec := json.NewDecoder(outR)
	type rpcFrame struct {
		ID     string          `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
		Error  *ext.Error      `json:"error"`
	}
	readFrame := func() rpcFrame {
		t.Helper()
		var f rpcFrame
		if err := dec.Decode(&f); err != nil {
			t.Fatalf("decode frame: %v", err)
		}
		return f
	}

	writeFrame(`{"id":"1","method":"initialize","params":{"protocol":1,"config":{"usage_machine":"here"},"granted":{"hub":["machines.usage.read"]}}}`)
	if f := readFrame(); f.ID != "1" || f.Error != nil {
		t.Fatalf("initialize failed: %+v", f)
	}

	// Issue ui.render; wait for program to call machines.usage_snapshot, then send rpc.cancel.
	writeFrame(`{"id":"2","method":"ui.render","params":{"contribution":"cache","locale":"en"}}`)
	hubCall := readFrame()
	if hubCall.Method != "machines.usage_snapshot" {
		t.Fatalf("expected machines.usage_snapshot call, got %+v", hubCall)
	}
	writeFrame(`{"event":"rpc.cancel","params":{"id":"2"}}`)
	reply := readFrame()
	if reply.ID != "2" || reply.Error == nil {
		t.Fatalf("expected cancelled ui.render to return RPC error instead of view, got %+v", reply)
	}

	// Normal hub RPC error while context is live still renders the unavailable view.
	host := exttest.StartWith(t, manifest, exttest.Serve(t, Program()), func(p *wire.InitializeParams) {
		p.Config = json.RawMessage(`{"usage_machine":"here"}`)
	})
	host.Answer("machines.usage_snapshot", func(json.RawMessage) (any, error) {
		return nil, &ext.Error{Code: "usage_unavailable", Message: "usage unavailable"}
	})
	var rendered wire.View
	if err := host.Call("ui.render", wire.UIParams{Contribution: PageID, Locale: "en"}, &rendered); err != nil {
		t.Fatalf("expected unavailable view on hub RPC error, got error: %v", err)
	}
	mustCheckView(t, &rendered)
	if rendered.Sections[0].Items[0].Text != messages["en"]["unavailable"] {
		t.Fatalf("expected unavailable view text, got %q", rendered.Sections[0].Items[0].Text)
	}

	// Valid hub snapshot renders cleanly across ui.render and ui.action transitions.
	gap := int64(60_000)
	host.Answer("machines.usage_snapshot", func(json.RawMessage) (any, error) {
		return wire.MachineUsageSnapshot{
			AsOf: time.Now().UTC(),
			Entries: []wire.MachineUsageEntry{
				{Engine: wire.MachineUsageEngineCodex, Model: wire.MachineUsageModelGpt5, AgeMs: 1000, GapMs: &gap, Input: 100, CacheRead: 900},
			},
		}, nil
	})
	var okView wire.View
	if err := host.Call("ui.render", wire.UIParams{Contribution: PageID, Locale: "en"}, &okView); err != nil {
		t.Fatalf("ui.render with valid snapshot: %v", err)
	}
	mustCheckView(t, &okView)
	if okView.Sections[0].Items[0].Value != "90.0%" {
		t.Fatalf("expected 90.0%% hit rate, got %q", okView.Sections[0].Items[0].Value)
	}
	var actionRes wire.ActionResult
	if err := host.Call("ui.action", wire.UIParams{Contribution: PageID, Locale: "en", Action: "detail"}, &actionRes); err != nil {
		t.Fatalf("ui.action detail: %v", err)
	}
	mustCheckView(t, actionRes.View)
	if actionRes.View.State != "24h:detail" {
		t.Fatalf("expected 24h:detail state after detail action, got %q", actionRes.View.State)
	}
}

// TestProgramConcurrentInitAndRenderProperty is a bounded seeded property test
// verifying race-free atomic config visibility (zero torn (granted, machine)
// reads) and cancellation handling under concurrent Init, Render, and Action
// calls, with anti-vacuity assertions.
func TestProgramConcurrentInitAndRenderProperty(t *testing.T) {
	// Phase 1: Torn-read impossibility oracle.
	// Publish only (granted=false, machine="ungranted-host") and (granted=true, machine="").
	// Under atomic snapshots, render may ONLY observe review_access or choose_machine —
	// observing unavailable (or touching a hub) would prove a torn read combining
	// granted=true with machine="ungranted-host".
	t.Run("no torn config snapshots", func(t *testing.T) {
		const (
			workers = 6
			rounds  = 80
		)
		prog := Program()
		pairA := &ext.Init{InitializeParams: wire.InitializeParams{
			Config: json.RawMessage(`{"usage_machine":"ungranted-host"}`),
		}}
		pairB := &ext.Init{InitializeParams: wire.InitializeParams{
			Config:  json.RawMessage(`{}`),
			Granted: wire.Permissions{Hub: []string{"machines.usage.read"}},
		}}
		if _, err := prog.Init(t.Context(), pairA, nil); err != nil {
			t.Fatalf("seed init: %v", err)
		}

		var reviewHits, chooseHits atomic.Int64
		errCh := make(chan error, workers*rounds)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for w := range workers {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				<-start
				req := &ext.UIRequest{UIParams: wire.UIParams{Contribution: PageID, Locale: "en"}}
				for i := range rounds {
					if id%2 == 0 {
						target := pairA
						if (id+i)%2 == 1 {
							target = pairB
						}
						if _, err := prog.Init(t.Context(), target, nil); err != nil {
							errCh <- fmt.Errorf("init: %w", err)
							return
						}
					} else {
						v, err := prog.UI[PageID].Render(t.Context(), req)
						if err != nil {
							errCh <- fmt.Errorf("render: %w", err)
							return
						}
						text := v.Sections[0].Items[0].Text
						switch text {
						case messages["en"]["review_access"]:
							reviewHits.Add(1)
						case messages["en"]["choose_machine"]:
							chooseHits.Add(1)
						default:
							errCh <- fmt.Errorf("torn config snapshot observed: %q", text)
							return
						}
					}
				}
			}(w)
		}
		close(start)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
		if reviewHits.Load()+chooseHits.Load() == 0 {
			t.Fatal("vacuous torn-read test: no renders completed")
		}
	})

	// Phase 2: Bounded seeded concurrent schedule across all config states,
	// invalid JSON (must not corrupt state), Render, Action, and cancellation.
	const (
		seed       = 20261227
		workers    = 6
		iterations = 40
	)
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	prog := Program()

	type configCase struct {
		raw     json.RawMessage
		granted bool
		invalid bool
	}
	cases := []configCase{
		{raw: json.RawMessage(`{}`), granted: false},
		{raw: json.RawMessage(`{}`), granted: true},
		{raw: json.RawMessage(`{"usage_machine":"   "}`), granted: true},
		{raw: json.RawMessage(`{"usage_machine":"here"}`), granted: true},
		{raw: json.RawMessage(`{"usage_machine":123}`), granted: true, invalid: true},
	}

	// Pre-generate deterministic operation schedules per worker.
	type op struct {
		kind         int // 0=init, 1=render, 2=action
		cfgIdx       int
		cancel       bool
		contribution string
		locale       string
		state        string
	}
	locales := []string{"en", "zh-Hans", "ja"}
	contribs := []string{PageID, OverviewID}
	states := []string{"1h", "24h", "7d", "7d:detail"}
	schedules := make([][]op, workers)
	for w := range workers {
		schedules[w] = make([]op, iterations)
		for i := range iterations {
			schedules[w][i] = op{
				kind:         rng.IntN(3),
				cfgIdx:       rng.IntN(len(cases)),
				cancel:       rng.IntN(5) == 0,
				contribution: contribs[rng.IntN(len(contribs))],
				locale:       locales[rng.IntN(len(locales))],
				state:        states[rng.IntN(len(states))],
			}
		}
	}
	// Guarantee at least one of each config case and cancellation occurs.
	for i := range cases {
		schedules[0][i] = op{kind: 0, cfgIdx: i}
	}
	schedules[1][0] = op{kind: 1, cancel: true, contribution: PageID, locale: "en", state: "24h"}
	schedules[1][1] = op{kind: 2, cancel: false, contribution: PageID, locale: "ja", state: "7d:detail"}

	var (
		initSuccesses     atomic.Int64
		initErrors        atomic.Int64
		reviewAccessHits  atomic.Int64
		chooseMachineHits atomic.Int64
		unavailableHits   atomic.Int64
		canceledHits      atomic.Int64
		actionHits        atomic.Int64
		errCh             = make(chan error, workers*iterations)
	)

	start := make(chan struct{})
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(ops []op) {
			defer wg.Done()
			<-start
			for _, o := range ops {
				switch o.kind {
				case 0:
					c := cases[o.cfgIdx]
					init := &ext.Init{InitializeParams: wire.InitializeParams{Config: c.raw}}
					if c.granted {
						init.Granted = wire.Permissions{Hub: []string{"machines.usage.read"}}
					}
					_, err := prog.Init(t.Context(), init, nil)
					if c.invalid {
						if err == nil {
							errCh <- errors.New("expected error for invalid config JSON")
							return
						}
						initErrors.Add(1)
					} else {
						if err != nil {
							errCh <- fmt.Errorf("unexpected init error: %w", err)
							return
						}
						initSuccesses.Add(1)
					}
				case 1, 2:
					ctx := t.Context()
					if o.cancel {
						var stop context.CancelFunc
						ctx, stop = context.WithCancel(ctx)
						stop()
					}
					req := &ext.UIRequest{UIParams: wire.UIParams{
						Contribution: o.contribution,
						Locale:       o.locale,
						State:        o.state,
					}}
					var v *wire.View
					var err error
					if o.kind == 1 || o.contribution == OverviewID {
						v, err = prog.UI[o.contribution].Render(ctx, req)
					} else {
						actionHits.Add(1)
						res, aerr := prog.UI[PageID].Action(ctx, req)
						err = aerr
						if res != nil {
							v = res.View
						}
					}
					if o.cancel {
						if !errors.Is(err, context.Canceled) || v != nil {
							errCh <- fmt.Errorf("expected (nil, context.Canceled), got (%+v, %v)", v, err)
							return
						}
						canceledHits.Add(1)
						continue
					}
					if err != nil {
						errCh <- fmt.Errorf("unexpected render/action error: %w", err)
						return
					}
					raw, merr := json.Marshal(v)
					if merr != nil {
						errCh <- fmt.Errorf("marshal view: %w", merr)
						return
					}
					if cerr := wire.CheckViewJSON(raw); cerr != nil {
						errCh <- fmt.Errorf("invalid view under concurrency: %w", cerr)
						return
					}
					words := messages[language(o.locale)]
					text := v.Sections[0].Items[0].Text
					switch text {
					case words["review_access"]:
						reviewAccessHits.Add(1)
					case words["choose_machine"]:
						chooseMachineHits.Add(1)
					case words["unavailable"]:
						unavailableHits.Add(1)
					default:
						errCh <- fmt.Errorf("unexpected view text %q for nil hub", text)
						return
					}
				}
			}
		}(schedules[w])
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	// Anti-vacuity assertions: verify every branch and outcome was actually exercised.
	if initSuccesses.Load() == 0 || initErrors.Load() == 0 {
		t.Fatalf("vacuous init coverage: successes=%d errors=%d", initSuccesses.Load(), initErrors.Load())
	}
	if canceledHits.Load() == 0 || actionHits.Load() == 0 {
		t.Fatalf("vacuous concurrency coverage: canceled=%d actions=%d", canceledHits.Load(), actionHits.Load())
	}
	if reviewAccessHits.Load()+chooseMachineHits.Load()+unavailableHits.Load() == 0 {
		t.Fatal("vacuous render coverage: no views observed")
	}
	// Deterministic sequential post-check guarantees all three rendered branches are reachable.
	for _, tc := range []struct {
		raw     string
		granted bool
		wantKey string
	}{
		{`{}`, false, "review_access"},
		{`{"usage_machine":"   "}`, true, "choose_machine"},
		{`{"usage_machine":"here"}`, true, "unavailable"},
	} {
		init := &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(tc.raw)}}
		if tc.granted {
			init.Granted = wire.Permissions{Hub: []string{"machines.usage.read"}}
		}
		if _, err := prog.Init(t.Context(), init, nil); err != nil {
			t.Fatalf("post-check init %s: %v", tc.wantKey, err)
		}
		v, err := prog.UI[PageID].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: PageID, Locale: "en"}})
		if err != nil {
			t.Fatalf("post-check render %s: %v", tc.wantKey, err)
		}
		mustCheckView(t, v)
		if v.Sections[0].Items[0].Text != messages["en"][tc.wantKey] {
			t.Fatalf("post-check %s: got %q, want %q", tc.wantKey, v.Sections[0].Items[0].Text, messages["en"][tc.wantKey])
		}
	}
}

// TestAggregateAndViewSeededProperty verifies protocol validity, bounded ratios,
// and determinism across randomized valid, extreme, and malformed snapshots.
func TestAggregateAndViewSeededProperty(t *testing.T) {
	const (
		seed   = 20261228
		trials = 60
	)
	rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
	locales := []string{"en", "zh-Hans", "ja"}
	windowIDs := []string{"1h", "24h", "7d"}

	var (
		malformedGenerated int
		multiMatrixViews   int
		clippedViews       int
		emptyViews         int
		coldWakeViews      int
	)

	for trial := range trials {
		nEntries := rng.IntN(420)
		if trial == 0 {
			nEntries = 0 // guarantee empty snapshot
		}
		if trial == 1 {
			nEntries = 420 // guarantee high cardinality inside the active window
		}
		entries := make([]wire.MachineUsageEntry, 0, nEntries)
		for i := range nEntries {
			var engine wire.MachineUsageEngine
			switch rng.IntN(6) {
			case 0:
				engine = ""
			case 1:
				engine = wire.MachineUsageEngine(strings.Repeat("x", 45+rng.IntN(20)))
			case 2:
				engine = wire.MachineUsageEngine(fmt.Sprintf("eng-%03d", i%140))
			default:
				engine = wire.MachineUsageEngine(fmt.Sprintf("e-%02d", rng.IntN(12)))
			}
			var model wire.MachineUsageModel
			switch rng.IntN(5) {
			case 0:
				model = ""
			case 1:
				model = wire.MachineUsageModelOther
			case 2:
				model = wire.MachineUsageModel(fmt.Sprintf("m-%03d", i%40))
			default:
				model = "gpt-5"
			}
			age := rng.Int64N((8 * 24 * time.Hour).Milliseconds())
			if trial == 1 {
				// Dense active-window burst exercising >120 engines and >300 groups.
				engine = wire.MachineUsageEngine(fmt.Sprintf("burst-%03d", i%135))
				model = wire.MachineUsageModel(fmt.Sprintf("model-%03d", i))
				age = rng.Int64N((30 * time.Minute).Milliseconds())
			} else if rng.IntN(12) == 0 {
				age = -rng.Int64N(10000) - 1
				malformedGenerated++
			}
			var gap *int64
			switch rng.IntN(5) {
			case 0:
				// first step: nil gap
			case 1:
				g := int64(math.MaxInt64 - rng.Int64N(1000))
				gap = &g
			case 2:
				if trial != 1 {
					g := -rng.Int64N(1000) - 1
					gap = &g
					malformedGenerated++
				}
			default:
				g := rng.Int64N((2 * time.Hour).Milliseconds())
				gap = &g
			}
			input := rng.Int64N(120_000)
			read := rng.Int64N(200_000)
			write := rng.Int64N(50_000)
			if trial != 1 && rng.IntN(15) == 0 {
				input = -rng.Int64N(1000) - 1
				malformedGenerated++
			}
			if rng.IntN(6) == 0 {
				read = 0
				input = coldInput + rng.Int64N(50_000)
			}
			entries = append(entries, wire.MachineUsageEntry{
				Engine:     engine,
				Model:      model,
				AgeMs:      age,
				GapMs:      gap,
				Input:      input,
				CacheRead:  read,
				CacheWrite: write,
			})
		}

		snap := &wire.MachineUsageSnapshot{Entries: entries, Truncated: trial%7 == 0}
		locale := locales[trial%len(locales)]
		winID := windowIDs[trial%len(windowIDs)]

		for _, params := range []wire.UIParams{
			{Locale: locale, Contribution: OverviewID},
			{Locale: locale, Contribution: PageID, State: winID},
			{Locale: locale, Contribution: PageID, State: winID + ":detail"},
		} {
			v1 := view(params, snap, "")
			raw1 := mustCheckView(t, v1)
			v2 := view(params, snap, "")
			raw2 := mustCheckView(t, v2)
			if !bytes.Equal(raw1, raw2) {
				t.Fatalf("trial %d %s non-deterministic rendering", trial, params.State)
			}
			if v1.Sections[0].Items[0].Text == messages[language(locale)]["empty"] {
				emptyViews++
			}
			if v1.Sections[0].Footer == messages[language(locale)]["truncated"] && !snap.Truncated {
				clippedViews++
			}
			if strings.HasSuffix(params.State, ":detail") && len(v1.Sections) >= 2 {
				if len(v1.Sections[0].Items) > 2 {
					multiMatrixViews++
				}
				if v1.Sections[1].Items[0].Type == wire.ComponentTable {
					coldWakeViews++
				}
			}
		}
	}

	// Anti-vacuity assertions.
	if malformedGenerated == 0 || multiMatrixViews == 0 || clippedViews == 0 || emptyViews == 0 || coldWakeViews == 0 {
		t.Fatalf("vacuous property run: malformed=%d multiMatrix=%d clipped=%d empty=%d coldWake=%d",
			malformedGenerated, multiMatrixViews, clippedViews, emptyViews, coldWakeViews)
	}
}

func TestLocaleAlignmentAndManifestMetadata(t *testing.T) {
	placeholderRe := regexp.MustCompile(`\{[a-z_]+\}`)
	enMsgs := messages["en"]
	if len(enMsgs) == 0 {
		t.Fatal("missing en messages")
	}
	enKeys := slices.Sorted(maps.Keys(enMsgs))
	for _, lang := range []string{"zh-Hans", "ja"} {
		other := messages[lang]
		if !slices.Equal(enKeys, slices.Sorted(maps.Keys(other))) {
			t.Fatalf("locale %s message keys do not match en", lang)
		}
		for _, key := range enKeys {
			if strings.TrimSpace(other[key]) == "" {
				t.Fatalf("locale %s message %q is empty", lang, key)
			}
			enPh := placeholderRe.FindAllString(enMsgs[key], -1)
			otherPh := placeholderRe.FindAllString(other[key], -1)
			slices.Sort(enPh)
			slices.Sort(otherPh)
			if !slices.Equal(enPh, otherPh) {
				t.Fatalf("locale %s message %q placeholders %v != en %v", lang, key, otherPh, enPh)
			}
		}
	}

	// Verify Program ID and Version match the embedded manifest and initialize handshake.
	var meta struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &meta); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	prog := Program()
	if prog.ID != meta.ID || prog.Version != meta.Version {
		t.Fatalf("Program identity (%q, %q) != manifest (%q, %q)", prog.ID, prog.Version, meta.ID, meta.Version)
	}
	host := exttest.StartWith(t, manifest, exttest.Serve(t, prog), nil)
	if host.Init.Version != meta.Version || host.Init.ID != meta.ID {
		t.Fatalf("initialize handshake returned (%q, %q), want (%q, %q)", host.Init.ID, host.Init.Version, meta.ID, meta.Version)
	}

	// Verify l10n catalog files cover every declared UI and configuration field.
	for lang, raw := range Locales {
		var l10n struct {
			Name          string `json:"name"`
			Description   string `json:"description"`
			Configuration struct {
				UsageMachine struct {
					Title       string `json:"title"`
					Description string `json:"description"`
				} `json:"usage_machine"`
			} `json:"configuration"`
			UI struct {
				Cache   string `json:"cache"`
				Summary string `json:"summary"`
			} `json:"ui"`
		}
		if err := json.Unmarshal(raw, &l10n); err != nil {
			t.Fatalf("unmarshal l10n/%s: %v", lang, err)
		}
		if l10n.Name == "" || l10n.Description == "" || l10n.Configuration.UsageMachine.Title == "" ||
			l10n.Configuration.UsageMachine.Description == "" || l10n.UI.Cache == "" || l10n.UI.Summary == "" {
			t.Fatalf("l10n/%s has missing field: %+v", lang, l10n)
		}
	}

	// Verify standalone binary answers `manifest` probe without blocking on open stdin.
	bin := t.TempDir() + "/cache-monitor"
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	probeCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, bin, "manifest")
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdinR.Close()
	defer stdinW.Close()
	cmd.Stdin = stdinR
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("manifest probe failed (ctx=%v): %v\nstderr: %s", probeCtx.Err(), err, stderr.String())
	}
	var probed struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &probed); err != nil {
		t.Fatalf("manifest probe output invalid JSON: %v\nout: %q", err, stdout.String())
	}
	if probed.ID != meta.ID || probed.Version != meta.Version {
		t.Fatalf("manifest probe (%q, %q) != expected (%q, %q)", probed.ID, probed.Version, meta.ID, meta.Version)
	}
}
