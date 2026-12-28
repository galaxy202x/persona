package durablehistory

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// legacyTurnOriginScan is the pre-fix whole-batch accumulation algorithm. It is the equivalence oracle for the
// compacting implementation and lives only in tests.
func legacyTurnOriginScan(ctx context.Context, c *Component, st PageStore, h *db.ConversationHistory, items []proto.Item, pageFrom, requestedFrom, rowsRead, limit int) *proto.TurnOrigin {
	if len(items) == 0 {
		return nil
	}
	reachedStart := pageFrom <= requestedFrom && rowsRead < limit
	if origin := transcript.ExtractTurnOrigin(items, reachedStart); origin != nil && origin.Complete {
		return origin
	}
	if rowsRead < limit {
		return &proto.TurnOrigin{Complete: false}
	}
	if h == nil || h.History == "" || items[0].Seq <= requestedFrom+1 {
		return &proto.TurnOrigin{Complete: false}
	}
	read, cancel := c.DurableRead(logread.WithHistoryPageSource(ctx, logread.HistoryPageSourcePage()))
	defer cancel()

	var chunks [][]proto.Item
	chunks = append(chunks, items)
	through := items[0].Seq - 1
	for batch := 0; batch < durableTurnOriginMaxBatches && through > requestedFrom; batch++ {
		if !logread.Covers(h.Coverage, requestedFrom, through) {
			return &proto.TurnOrigin{Complete: false}
		}
		older, err := st.ConversationItems(read, h.MachineID, h.SessionID, h.History, requestedFrom, through, durableTurnOriginBatchRows, true)
		if err != nil {
			c.historyDurableReadFailed(ctx, read, h, "turn origin", err)
			return &proto.TurnOrigin{Complete: false}
		}
		if len(older) == 0 {
			break
		}
		olderItems := make([]proto.Item, 0, len(older))
		for _, row := range older {
			olderItems = append(olderItems, historyItem(row, h))
		}
		chunks = append(chunks, olderItems)
		atStart := len(older) < durableTurnOriginBatchRows || olderItems[0].Seq <= requestedFrom+1
		if origin := legacyExtractCombinedTurnOrigin(chunks, atStart); origin != nil && origin.Complete {
			return origin
		}
		if atStart {
			return &proto.TurnOrigin{Complete: false}
		}
		through = olderItems[0].Seq - 1
	}
	return &proto.TurnOrigin{Complete: false}
}

func legacyExtractCombinedTurnOrigin(newestFirst [][]proto.Item, reachedStart bool) *proto.TurnOrigin {
	total := 0
	for _, ch := range newestFirst {
		total += len(ch)
	}
	combined := make([]proto.Item, 0, total)
	for i := len(newestFirst) - 1; i >= 0; i-- {
		combined = append(combined, newestFirst[i]...)
	}
	if origin := transcript.ExtractTurnOrigin(combined, true); origin != nil && origin.Complete {
		return origin
	}
	if reachedStart {
		return &proto.TurnOrigin{Complete: false}
	}
	return nil
}

// turnOriginFakeStore emulates ConversationItems with whole-sequence-group widening, returning source order.
type turnOriginFakeStore struct {
	PageStore
	rows   []logwire.Item
	failAt int
	calls  int
	hook   func(call, n int)
}

func (s *turnOriginFakeStore) ConversationItems(_ context.Context, _, _, _ string, after, through, limit int, _ bool) ([]logwire.Item, error) {
	s.calls++
	if s.failAt == s.calls {
		return nil, errors.New("fake turn origin read failure")
	}
	var in []logwire.Item
	for _, r := range s.rows {
		if r.Item.Seq > after && r.Item.Seq <= through {
			in = append(in, r)
		}
	}
	if len(in) > limit {
		start := len(in) - limit
		boundarySeq := in[start].Item.Seq
		for start > 0 && in[start-1].Item.Seq == boundarySeq {
			start--
		}
		in = in[start:]
	}
	if s.hook != nil {
		s.hook(s.calls, len(in))
	}
	return in, nil
}

func turnOriginHistory(rows []logwire.Item) *db.ConversationHistory {
	tail := rows[len(rows)-1].Item.Seq
	return &db.ConversationHistory{
		MachineID: "box",
		SessionID: "chat-1",
		History:   "gen-1",
		Coverage:  []logwire.Range{{From: 0, Through: tail}},
		TailSeq:   &tail,
	}
}

// newestTurnOriginPage converts the newest whole-group page of rows into proto items, like historyPage does.
func newestTurnOriginPage(t *testing.T, h *db.ConversationHistory, rows []logwire.Item) []proto.Item {
	t.Helper()
	maxSeq := rows[len(rows)-1].Item.Seq
	store := &turnOriginFakeStore{rows: rows}
	got, err := store.ConversationItems(context.Background(), "", "", "", 0, maxSeq, durableTurnOriginBatchRows, true)
	if err != nil {
		t.Fatalf("page read: %v", err)
	}
	items := make([]proto.Item, 0, len(got))
	for _, row := range got {
		items = append(items, historyItem(row, h))
	}
	return items
}

func turnOriginItem(seq, block int, role, kind string, text string) proto.Item {
	return proto.Item{
		ID:   fmt.Sprintf("g%d#%d", seq, block),
		Seq:  seq,
		Role: role,
		Kind: kind,
		Text: text,
	}
}

func turnOriginRow(it proto.Item) logwire.Item {
	return logwire.Item{Complete: true, Item: it}
}

func turnOriginToolResult(seq, block int, text string) logwire.Item {
	it := turnOriginItem(seq, block, "user", proto.KindToolResult, text)
	it.ToolUseID = fmt.Sprintf("call-%d", seq)
	return turnOriginRow(it)
}

func turnOriginOpener(seq int, text string) logwire.Item {
	return turnOriginRow(turnOriginItem(seq, 0, "user", proto.KindText, text))
}

// runTurnOriginBoth runs the compacting implementation and the legacy oracle on the same data and compares results.
func runTurnOriginBoth(t *testing.T, rows []logwire.Item, requestedFrom int, coverage []logwire.Range) (*proto.TurnOrigin, *proto.TurnOrigin, *turnOriginFakeStore) {
	t.Helper()
	h := turnOriginHistory(rows)
	if coverage != nil {
		h.Coverage = coverage
	}
	items := newestTurnOriginPage(t, h, rows)
	c := New(fakeHost{platformtest.NewBase(t)})
	storeNew := &turnOriginFakeStore{rows: rows}
	got := c.durableTurnOrigin(t.Context(), storeNew, h, items, items[0].Seq-1, requestedFrom, len(items), durableTurnOriginBatchRows)
	storeLegacy := &turnOriginFakeStore{rows: rows}
	want := legacyTurnOriginScan(t.Context(), c, storeLegacy, h, items, items[0].Seq-1, requestedFrom, len(items), durableTurnOriginBatchRows)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("turn origin mismatch (-legacy +new):\n%s", diff)
	}
	return got, want, storeNew
}

// buildTurnOriginRows creates one block per sequence (plus an optional second block at boundarySeq) for totalSeq rows.
// openerAt places the opening text input at that sequence; openerText is empty for the no-opener case.
func buildTurnOriginRows(totalSeq, openerAt int, openerText string, boundarySeq int) []logwire.Item {
	rows := make([]logwire.Item, 0, totalSeq+1)
	for seq := 1; seq <= totalSeq; seq++ {
		if seq == boundarySeq {
			// A same-Seq group whose oldest block is a tool result and whose later block is the opening input.
			rows = append(rows, turnOriginToolResult(seq, 0, "tool output before the prompt"))
			rows = append(rows, turnOriginOpenerWithBlock(seq, 1, openerText))
			continue
		}
		if seq == openerAt {
			rows = append(rows, turnOriginOpener(seq, openerText))
			continue
		}
		rows = append(rows, turnOriginToolResult(seq, 0, fmt.Sprintf("tool output %d", seq)))
	}
	return rows
}

func turnOriginOpenerWithBlock(seq, block int, text string) logwire.Item {
	return turnOriginRow(turnOriginItem(seq, block, "user", proto.KindText, text))
}

func TestDurableTurnOriginEquivalenceAcrossBatchPositions(t *testing.T) {
	const batches = 4
	const perBatch = durableTurnOriginBatchRows
	totalSeq := (batches + 1) * perBatch
	pageFirst := batches*perBatch + 1

	cases := []struct {
		name       string
		openerAt   int
		boundary   int
		openerText string
	}{
		{name: "first read batch", openerAt: pageFirst - perBatch/4, openerText: "first batch prompt"},
		{name: "middle batch", openerAt: pageFirst - perBatch - perBatch/2, openerText: "middle batch prompt"},
		{name: "last batch", openerAt: perBatch / 4, openerText: "last batch prompt"},
		// The opening group starts the page (the boundary before the first older batch) and shares its Seq with a
		// preceding tool-result block; the compaction must keep that oldest block as Opening.
		{name: "page batch boundary same-seq group", openerAt: pageFirst, boundary: pageFirst, openerText: "boundary prompt"},
		{name: "not found", openerAt: -1, openerText: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rows := buildTurnOriginRows(totalSeq, tc.openerAt, tc.openerText, tc.boundary)
			got, want, _ := runTurnOriginBoth(t, rows, 0, nil)
			if tc.openerAt < 0 {
				if got == nil || got.Complete {
					t.Fatalf("want incomplete for missing opener, got %+v", got)
				}
				return
			}
			if !got.Complete || got.Opening == nil {
				t.Fatalf("want complete origin, got %+v (legacy %+v)", got, want)
			}
			if got.Opening.Seq != tc.openerAt {
				t.Fatalf("Opening seq = %d, want %d", got.Opening.Seq, tc.openerAt)
			}
			if got.Opening.Text == "" {
				t.Fatalf("Opening must retain the group's oldest block, got %+v", got.Opening)
			}
			if want.Opening == nil || want.Opening.Text != got.Opening.Text {
				t.Fatalf("Opening mismatch: new %+v legacy %+v", got.Opening, want.Opening)
			}
		})
	}
}

// TestDurableTurnOriginWakeOpenerWithManyUserItems pins the wake-opening path:
// the openIdx<0 wake fallback returns complete without applying the 128-user
// cap, even when the newer page carries more than 128 non-tool-result user
// items. The older batch holds only the wake (no ordinary user input), so a
// synthetic opener probe must not turn the surplus into a permanent cap.
func TestDurableTurnOriginWakeOpenerWithManyUserItems(t *testing.T) {
	const perBatch = durableTurnOriginBatchRows
	total := 2 * perBatch
	rows := make([]logwire.Item, 0, total)
	for seq := 1; seq <= total; seq++ {
		switch {
		case seq == 57:
			it := turnOriginToolResult(seq, 0, "background task result").Item
			it.Task = &proto.TaskNote{Kind: "agent", TaskID: "agent"}
			it.Wake = true
			rows = append(rows, turnOriginRow(it))
		case seq >= perBatch+1 && seq <= perBatch+140:
			// 140 queued owner items in the newest page (more than the transcript
			// 128-user cap). They are origin user items but not turn openers.
			it := turnOriginItem(seq, 0, "user", proto.KindText, fmt.Sprintf("queued %d", seq))
			it.Queued = true
			rows = append(rows, turnOriginRow(it))
		default:
			rows = append(rows, turnOriginToolResult(seq, 0, fmt.Sprintf("tool output %d", seq)))
		}
	}
	got, want, _ := runTurnOriginBoth(t, rows, 0, nil)
	if want == nil || !want.Complete || want.Opening == nil || !want.Opening.Wake {
		t.Fatalf("legacy oracle must complete via the wake opener, got %+v", want)
	}
	if got == nil || !got.Complete || got.Opening == nil || !got.Opening.Wake {
		t.Fatalf("compact scan must complete via the wake opener, got %+v", got)
	}
}

// randomTurnOriginItem builds one item from the origin-relevant predicate space. It deliberately includes every class
// ExtractTurnOrigin and extractBriefItems inspects.
func randomTurnOriginItem(rng *rand.Rand, seq, block int) proto.Item {
	it := turnOriginItem(seq, block, "assistant", proto.KindText, "assistant step")
	switch rng.Intn(12) {
	case 0: // plain owner prompt (possible opener)
		it = turnOriginItem(seq, block, "user", proto.KindText, fmt.Sprintf("prompt %d-%d", seq, block))
	case 1: // tool result: excluded from user/brief items
		it = turnOriginToolResult(seq, block, fmt.Sprintf("big tool output %d-%d %s", seq, block, strings.Repeat("x", rng.Intn(256)))).Item
	case 2: // queued owner input: origin user item, not an opener
		it = turnOriginItem(seq, block, "user", proto.KindText, fmt.Sprintf("queued %d-%d", seq, block))
		it.Queued = true
	case 3: // task notice
		it = turnOriginItem(seq, block, "user", "task", fmt.Sprintf("task notice %d-%d", seq, block))
		it.Task = &proto.TaskNote{Kind: "agent", TaskID: "agent"}
	case 4: // user image
		it = turnOriginItem(seq, block, "user", proto.KindImage, "")
	case 5: // non-user wake
		it = turnOriginItem(seq, block, "system", proto.KindNotice, fmt.Sprintf("wake %d-%d", seq, block))
		it.Wake = true
	case 6: // user wake (tool-result style, as markWake produces)
		it = turnOriginToolResult(seq, block, fmt.Sprintf("background task %d-%d", seq, block)).Item
		it.Task = &proto.TaskNote{Kind: "agent", TaskID: "agent"}
		it.Wake = true
	case 7: // assistant tool call
		it = turnOriginItem(seq, block, "assistant", proto.KindToolUse, "")
		it.ToolUseID = fmt.Sprintf("call-%d-%d", seq, block)
	case 8: // injected user text with source
		it = turnOriginItem(seq, block, "user", proto.KindText, fmt.Sprintf("injected %d-%d", seq, block))
		it.Source = &proto.MessageSource{Kind: proto.SourceConversation}
	case 9: // peer message
		it = turnOriginItem(seq, block, "user", proto.KindText, fmt.Sprintf("peer %d-%d", seq, block))
		it.From = "peer"
	case 10: // context-only text that brief selection skips when stripped empty
		it = turnOriginItem(seq, block, "user", proto.KindText, fmt.Sprintf("context %d-%d", seq, block))
	case 11: // auto-continue sourced text
		it = turnOriginItem(seq, block, "user", proto.KindText, fmt.Sprintf("continue %d-%d", seq, block))
		it.Source = &proto.MessageSource{Kind: proto.SourceAutoContinue}
	}
	return it
}

// turnOriginSparseKind classifies an item the way the sparse generator selects it.
func turnOriginSparseKind(it proto.Item) int {
	switch {
	case it.Wake && it.Role == "system":
		return 5
	case it.Wake:
		return 6
	case it.Kind == proto.KindToolResult:
		return 1
	case it.Kind == proto.KindImage:
		return 4
	case it.Queued:
		return 2
	case it.Task != nil:
		return 3
	case it.Kind == proto.KindToolUse:
		return 7
	case it.Source != nil && it.Source.Kind == proto.SourceConversation:
		return 8
	case it.Source != nil:
		return 11
	case it.From != "":
		return 9
	case it.Role == "user":
		return 0
	default:
		return 99
	}
}

// TestDurableTurnOriginEquivalenceSparseRows compares both implementations on sparse turns whose opener and wake
// entries sit in older batches (batch middles and boundaries), with dense queued/task user items that can exceed the
// 128-item cap. The newest page deliberately contains no ordinary opener, so every seed must read earlier batches;
// the read histogram proves the test is not vacuous.
func TestDurableTurnOriginEquivalenceSparseRows(t *testing.T) {
	const seeds = 25
	const maxUserItems = 128
	readHistogram := map[int]int{}
	capSeeds := 0
	maxNoiseUsers := 0
	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		batches := 1 + rng.Intn(4)
		totalSeq := (batches + 1) * durableTurnOriginBatchRows
		pageFirst := batches*durableTurnOriginBatchRows + 1
		noiseEvery := []int{20, 60, 400, 2000}[rng.Intn(4)]

		// Place 0-2 ordinary openers and 0-2 wakes in the older batches, at a batch middle or near its edge.
		special := map[int]int{}
		pickOlderSeq := func() int {
			batch := rng.Intn(batches) // 0 is the first (newest) read batch
			lo := (batches-batch-1)*durableTurnOriginBatchRows + 1
			hi := lo + durableTurnOriginBatchRows - 1
			if rng.Intn(3) == 0 { // within a few rows of the batch edge
				if rng.Intn(2) == 0 {
					return lo + rng.Intn(5)
				}
				return hi - rng.Intn(5)
			}
			return lo + durableTurnOriginBatchRows/4 + rng.Intn(durableTurnOriginBatchRows/2)
		}
		for i := 0; i < rng.Intn(3); i++ {
			special[pickOlderSeq()] = []int{0, 4, 8, 9, 11}[rng.Intn(5)]
		}
		for i := 0; i < rng.Intn(3); i++ {
			special[pickOlderSeq()] = 5 + rng.Intn(2)
		}

		rows := make([]logwire.Item, 0, totalSeq*2)
		noiseUsers := 0
		for seq := 1; seq <= totalSeq; seq++ {
			blocks := 1
			if rng.Intn(50) == 0 {
				blocks = 2 + rng.Intn(2)
			}
			kind, isSpecial := special[seq]
			specialBlock := rng.Intn(blocks)
			for block := 0; block < blocks; block++ {
				k := 1 // tool result by default
				if isSpecial && block == specialBlock {
					k = kind
				} else if rng.Intn(noiseEvery) == 0 {
					k = 2 + rng.Intn(2) // queued or task notice: user items, never openers
					noiseUsers++
				}
				var it proto.Item
				for try := 0; ; try++ {
					it = randomTurnOriginItem(rng, seq, block)
					if turnOriginSparseKind(it) == k {
						break
					}
				}
				rows = append(rows, turnOriginRow(it))
			}
		}
		if noiseUsers > maxNoiseUsers {
			maxNoiseUsers = noiseUsers
		}
		if noiseUsers > maxUserItems {
			capSeeds++
		}

		got, want, store := runTurnOriginBoth(t, rows, 0, nil)
		readHistogram[store.calls]++
		if store.calls == 0 {
			t.Fatalf("seed %d: no earlier batch was read; opener/wake placement is vacuous (pageFirst=%d)", seed, pageFirst)
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Fatalf("seed %d (batches=%d noiseUsers=%d special=%v): mismatch (-legacy +new):\n%s",
				seed, batches, noiseUsers, special, diff)
		}
	}
	t.Logf("older-batch reads histogram=%v; cap seeds (>%d user items)=%d; max noise users=%d",
		readHistogram, maxUserItems, capSeeds, maxNoiseUsers)
	if capSeeds == 0 {
		t.Fatalf("sparse dataset never exceeds %d user items", maxUserItems)
	}
}

// turnOriginMemoryStore generates fresh large tool-result rows per read so retained strings are not aliased to a
// store-wide dataset. It samples live heap after forcing GC inside the read.
type turnOriginMemoryStore struct {
	PageStore
	textSize int
	calls    int
	samples  map[int]uint64
}

func (s *turnOriginMemoryStore) ConversationItems(_ context.Context, _, _, _ string, after, through, limit int, _ bool) ([]logwire.Item, error) {
	s.calls++
	start := after + 1
	if through-start+1 > limit {
		start = through - limit + 1
	}
	in := make([]logwire.Item, 0, through-start+1)
	for seq := start; seq <= through; seq++ {
		if seq == 1 {
			in = append(in, turnOriginOpener(seq, "opening prompt"))
			continue
		}
		it := turnOriginToolResult(seq, 0, strings.Repeat("x", s.textSize))
		in = append(in, it)
	}
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	if s.samples == nil {
		s.samples = map[int]uint64{}
	}
	s.samples[s.calls] = ms.HeapAlloc
	return in, nil
}

func TestDurableTurnOriginReleasesBatchMemory(t *testing.T) {
	const batches = 9
	const perBatch = durableTurnOriginBatchRows
	const textSize = 4 << 10 // 4 KiB per tool result -> 8 MiB per batch
	totalSeq := (batches + 1) * perBatch
	rows := make([]logwire.Item, 0, perBatch)
	for seq := batches*perBatch + 1; seq <= totalSeq; seq++ {
		rows = append(rows, turnOriginToolResult(seq, 0, strings.Repeat("x", textSize)))
	}
	h := turnOriginHistory(rows)
	items := newestTurnOriginPage(t, h, rows)
	c := New(fakeHost{platformtest.NewBase(t)})
	store := &turnOriginMemoryStore{textSize: textSize}
	got := c.durableTurnOrigin(t.Context(), store, h, items, items[0].Seq-1, 0, len(items), durableTurnOriginBatchRows)
	if !got.Complete || got.Opening == nil || got.Opening.Seq != 1 {
		t.Fatalf("origin = %+v, want opener at seq 1", got)
	}
	if store.calls != batches {
		t.Fatalf("calls = %d, want %d", store.calls, batches)
	}
	first, ok1 := store.samples[2]
	last, ok2 := store.samples[batches]
	if !ok1 || !ok2 {
		t.Fatalf("missing memory samples: %+v", store.samples)
	}
	growth := int64(last) - int64(first)
	t.Logf("heap live at batch 2=%d bytes, batch %d=%d bytes, growth=%d", first, batches, last, growth)
	// The old algorithm retained every converted batch (~7 * 8 MiB between samples). The compacting one keeps only a
	// small user-entry tail, so live heap must stay near flat; allow a few MiB of runtime/GC noise.
	const maxGrowth = 4 << 20
	if growth > maxGrowth {
		t.Fatalf("live heap grew %d bytes between batch 2 and %d (limit %d): batches are retained", growth, batches, maxGrowth)
	}
}

func TestDurableTurnOriginIncompleteOnCoverageGapReadErrorAndCap(t *testing.T) {
	const perBatch = durableTurnOriginBatchRows
	rows := buildTurnOriginRows(3*perBatch, -1, "", -1)
	h := turnOriginHistory(rows)
	items := newestTurnOriginPage(t, h, rows)
	c := New(fakeHost{platformtest.NewBase(t)})

	t.Run("coverage gap", func(t *testing.T) {
		gapped := *h
		gapped.Coverage = []logwire.Range{{From: items[0].Seq + 1, Through: *h.TailSeq}}
		store := &turnOriginFakeStore{rows: rows}
		got := c.durableTurnOrigin(t.Context(), store, &gapped, items, items[0].Seq-1, 0, len(items), durableTurnOriginBatchRows)
		if got == nil || got.Complete {
			t.Fatalf("got %+v, want incomplete", got)
		}
		if store.calls != 0 {
			t.Fatalf("calls = %d, want 0 on coverage gap", store.calls)
		}
	})

	t.Run("read error", func(t *testing.T) {
		store := &turnOriginFakeStore{rows: rows, failAt: 1}
		got := c.durableTurnOrigin(t.Context(), store, h, items, items[0].Seq-1, 0, len(items), durableTurnOriginBatchRows)
		if got == nil || got.Complete {
			t.Fatalf("got %+v, want incomplete", got)
		}
		if store.calls != 1 {
			t.Fatalf("calls = %d, want 1", store.calls)
		}
	})

	t.Run("batch cap", func(t *testing.T) {
		moreRows := buildTurnOriginRows((durableTurnOriginMaxBatches+2)*perBatch, -1, "", -1)
		moreH := turnOriginHistory(moreRows)
		moreItems := newestTurnOriginPage(t, moreH, moreRows)
		store := &turnOriginFakeStore{rows: moreRows}
		got := c.durableTurnOrigin(t.Context(), store, moreH, moreItems, moreItems[0].Seq-1, 0, len(moreItems), durableTurnOriginBatchRows)
		if got == nil || got.Complete {
			t.Fatalf("got %+v, want incomplete at cap", got)
		}
		if store.calls != durableTurnOriginMaxBatches {
			t.Fatalf("calls = %d, want %d", store.calls, durableTurnOriginMaxBatches)
		}
	})
}
