package cursor

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestPreCompactStoreParsePersistReloadAndCompactionCount(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run", PreCompactSnapshotsFile)
	conv := "d347d7ba-2fc0-455e-b4b4-cc1af2b96f96"

	// Non-preCompact events still parse as non-PreCompact (node rejects them when pane is empty).
	stopIn, ok := ParseHookInput(json.RawMessage(`{"event":"stop","conversation":"` + conv + `"}`))
	if !ok || stopIn.IsPreCompact() {
		t.Fatalf("stop hook parse = (%+v, %v), want non-PreCompact ok=true", stopIn, ok)
	}

	// PascalCase PreCompact payload parses, records, and persists.
	payload := `{"event":"PreCompact","conversation":"` + conv + `","trigger":"auto","context_usage_percent":90.2,` +
		`"context_tokens":180400,"context_window_size":200000,"message_count":40,"messages_to_compact":28,"is_first_compaction":true}`
	in, ok := ParseHookInput(json.RawMessage(payload))
	if !ok || !in.IsPreCompact() {
		t.Fatalf("PreCompact parse = (%+v, %v), want IsPreCompact=true", in, ok)
	}
	var store PreCompactStore
	snap := store.Record(path, in.Conversation(), in.PreCompactReport(), time.Now(), nil)
	if snap.trigger != "auto" || snap.contextTokens != 180400 || snap.contextWindowSize != 200000 ||
		snap.messageCount != 40 || snap.messagesToCompact != 28 || !snap.isFirstCompaction || snap.compactions != 1 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	// Fresh store reloads persisted snapshot from disk.
	var store2 PreCompactStore
	reloaded, ok := store2.Get(path, conv)
	if !ok || reloaded.contextTokens != 180400 || reloaded.contextWindowSize != 200000 || reloaded.compactions != 1 {
		t.Fatalf("reloaded snapshot = %+v (ok=%v)", reloaded, ok)
	}

	// Second compaction increments count and preserves history.
	payload2 := `{"event":"preCompact","conversation":"` + conv + `","trigger":"manual","context_tokens":175000,"context_window_size":200000,"is_first_compaction":false}`
	in2, ok := ParseHookInput(json.RawMessage(payload2))
	if !ok || !in2.IsPreCompact() {
		t.Fatalf("second preCompact parse failed")
	}
	snap2 := store2.Record(path, in2.Conversation(), in2.PreCompactReport(), time.Now(), nil)
	if snap2.compactions != 2 || snap2.trigger != "manual" || snap2.isFirstCompaction {
		t.Fatalf("second snapshot = %+v", snap2)
	}

	// LookupPreCompactSessionInfo populates context_tokens, compactions, and last_compaction.
	info := LookupPreCompactSessionInfo(&proto.Session{SessionID: IDPrefix + conv, ContextTokens: 150000}, path, &store2)
	if info.ContextTokens() != 150000 || info.Compactions() != 2 || !info.ClearUsageUnknown() {
		t.Fatalf("LookupPreCompactSessionInfo = %+v", info)
	}
	if info.LastCompaction() == nil {
		t.Fatalf("missing last_compaction in info: %+v", info)
	}
	rawLast, err := json.Marshal(info.LastCompaction())
	if err != nil {
		t.Fatalf("marshal LastCompaction: %v", err)
	}
	var lastWire struct {
		Trigger           string `json:"trigger"`
		ContextTokens     int    `json:"context_tokens"`
		ContextWindowSize int    `json:"context_window_size"`
		IsFirstCompaction bool   `json:"is_first_compaction"`
	}
	if err := json.Unmarshal(rawLast, &lastWire); err != nil {
		t.Fatalf("unmarshal LastCompaction: %v", err)
	}
	if lastWire.Trigger != "manual" || lastWire.ContextTokens != 175000 || lastWire.ContextWindowSize != 200000 || lastWire.IsFirstCompaction {
		t.Fatalf("LastCompaction JSON = %s", string(rawLast))
	}
}

func TestCursorContextConcurrentAccess(t *testing.T) {
	if proto.ContextNearlyFullShare != 0.85 {
		t.Fatalf("ContextNearlyFullShare = %v, want 0.85", proto.ContextNearlyFullShare)
	}
	if contextWarnShare != 0.75 {
		t.Fatalf("contextWarnShare = %v, want 0.75", contextWarnShare)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "run", PreCompactSnapshotsFile)
	conv := "55555555-6666-4777-8888-999999999999"
	var store PreCompactStore

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			payload := `{"event":"preCompact","conversation":"` + conv + `","trigger":"auto","context_tokens":180000,"context_window_size":200000}`
			if in, ok := ParseHookInput(json.RawMessage(payload)); ok {
				store.Record(path, in.Conversation(), in.PreCompactReport(), time.Now(), nil)
			}
			_, _ = store.Get(path, conv)
			store.setCalibration(path, conv, 1.25)
		}(i)
	}
	wg.Wait()

	snap, ok := store.Get(path, conv)
	if !ok || snap.compactions != 8 {
		t.Fatalf("concurrent compactions = %d (ok=%v), want 8", snap.compactions, ok)
	}
	var reloaded PreCompactStore
	diskSnap, diskOK := reloaded.Get(path, conv)
	if !diskOK || diskSnap.compactions != 8 || diskSnap.calibrationRatio != 1.25 {
		t.Fatalf("reloaded concurrent snapshot = (%+v, %v), want compactions=8 calibrationRatio=1.25", diskSnap, diskOK)
	}
}

func TestCursorContextWindowResolution(t *testing.T) {
	lookup1M := func(string, int, int) int { return 1_000_000 }
	lookupZero := func(string, int, int) int { return 0 }
	if w := resolveContextWindow(lookup1M, "claude-opus-4-6", "200k", 128_000, 0); w != 128_000 {
		t.Fatalf("preCompact window priority failed: got %d, want 128000", w)
	}
	if w := resolveContextWindow(nil, "auto", "256k", 0, 0); w != 256_000 {
		t.Fatalf("ACP config window priority failed: got %d, want 256000", w)
	}
	if w := resolveContextWindow(lookup1M, "claude-opus-4-6", "", 0, 0); w != 1_000_000 {
		t.Fatalf("model lookup priority failed: got %d, want 1000000", w)
	}
	if w := resolveContextWindow(lookupZero, "auto", "", 0, 0); w != defaultContextWindow {
		t.Fatalf("default fallback failed: got %d, want %d", w, defaultContextWindow)
	}
}

func TestCursorHooksIncludesPreCompactPreservesUserAndOptOut(t *testing.T) {
	home := t.TempDir()
	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	hooksPath := filepath.Join(cursorHome, "hooks.json")

	// Pre-populate a user-defined preCompact hook that Persona must preserve.
	existing := `{"version":1,"hooks":{"preCompact":[{"command":"/usr/local/bin/my-precompact.sh"}]}}`
	if err := os.WriteFile(hooksPath, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}

	wanted := HooksWanted("/usr/local/bin/personad", filepath.Join(home, ".persona"), home)
	if _, has := wanted["preCompact"]; !has {
		t.Fatalf("HooksWanted missing preCompact: %v", wanted)
	}
	changed, err := EditHooks(hooksPath, wanted)
	if err != nil || !changed {
		t.Fatalf("EditHooks = (%v, %v), want (true, nil)", changed, err)
	}

	raw, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks map[string][]struct {
			Command string `json:"command"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse hooks.json: %v", err)
	}
	pre := doc.Hooks["preCompact"]
	var sawUser, sawPersona bool
	for _, entry := range pre {
		if entry.Command == "/usr/local/bin/my-precompact.sh" {
			sawUser = true
		}
		if strings.Contains(entry.Command, "--cursor preCompact") {
			sawPersona = true
		}
	}
	if !sawUser || !sawPersona {
		t.Fatalf("preCompact hooks = %+v, want both user hook and Persona hook", pre)
	}
}

func TestCursorACPPreCompactRoutesToLiveSessionCalibratesAndResetsWarning(t *testing.T) {
	if proto.ContextNearlyFullShare != 0.85 {
		t.Fatalf("ContextNearlyFullShare = %v, want 0.85", proto.ContextNearlyFullShare)
	}
	if contextWarnShare != 0.75 {
		t.Fatalf("contextWarnShare = %v, want 0.75", contextWarnShare)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "run", PreCompactSnapshotsFile)
	conv := "a1b2c3d4-e5f6-4789-abcd-ef0123456789"
	sid := IDPrefix + conv
	windowLookup := func(model string, recorded, used int) int {
		if recorded > 0 {
			return recorded
		}
		return 200_000
	}

	bridge := newCursorBridgeForTest(dir, nil)
	bridge.contextWindowLookup = windowLookup
	s := newCursorSessionForTest(sid, conv, proto.StatusIdle, false, nil)
	s.model = "claude-opus-4-6"
	bridge.sessions[sid] = s

	// Below 75% of 200k (~50k tokens): no warning emitted.
	s.mu.Lock()
	s.appendItemLocked(proto.Item{Role: "user", Kind: proto.KindText, Text: strings.Repeat("a", 200_000)})
	if _, warned := s.maybeEmitContextWarningLocked(windowLookup); warned {
		s.mu.Unlock()
		t.Fatal("warned below 75% threshold")
	}
	if s.contextTokens < 45_000 || s.contextWindow != 200_000 {
		s.mu.Unlock()
		t.Fatalf("usage = %d / %d", s.contextTokens, s.contextWindow)
	}

	// Push over 75% (~160k / 200k = 80%, still below 85% Claude/Codex share).
	s.appendItemLocked(proto.Item{Role: "assistant", Kind: proto.KindText, Text: strings.Repeat("b", 440_000)})
	warn1, warned := s.maybeEmitContextWarningLocked(windowLookup)
	if !warned {
		s.mu.Unlock()
		t.Fatalf("expected 75%% early warning at %d/%d", s.contextTokens, s.contextWindow)
	}
	if warn1.Role != "system" || warn1.Kind != proto.KindNotice || !strings.Contains(warn1.Text, "90%") {
		s.mu.Unlock()
		t.Fatalf("unexpected warning notice: %+v", warn1)
	}
	// Deduplicated before compaction.
	if _, again := s.maybeEmitContextWarningLocked(windowLookup); again {
		s.mu.Unlock()
		t.Fatal("emitted duplicate 75% warning before compaction")
	}
	s.mu.Unlock()

	row := s.rowMap()
	if row["context_tokens"].(int) < 150_000 || row["context_window"].(int) != 200_000 {
		t.Fatalf("rowMap context = %v / %v", row["context_tokens"], row["context_window"])
	}

	// Deliver pane-less PreCompact ground truth (180k / 200k) through PreCompactStore.Record.
	payload := `{"event":"preCompact","conversation":"` + conv + `","trigger":"auto","context_usage_percent":90,` +
		`"context_tokens":180000,"context_window_size":200000,"message_count":20,"messages_to_compact":16,"is_first_compaction":true}`
	in, ok := ParseHookInput(json.RawMessage(payload))
	if !ok || !in.IsPreCompact() {
		t.Fatal("failed to parse preCompact hook input")
	}
	var store PreCompactStore
	store.Record(path, in.Conversation(), in.PreCompactReport(), time.Now(), bridge)

	s.mu.Lock()
	if s.compactions != 1 {
		s.mu.Unlock()
		t.Fatalf("compactions = %d, want 1", s.compactions)
	}
	if s.contextWarned {
		s.mu.Unlock()
		t.Fatal("contextWarned was not reset after PreCompact")
	}
	if s.calibrationRatio <= 1.0 || s.calibrationRatio > 1.3 {
		s.mu.Unlock()
		t.Fatalf("calibrationRatio = %v, expected ~1.125", s.calibrationRatio)
	}
	if s.contextTokens >= 150_000 {
		s.mu.Unlock()
		t.Fatalf("post-compaction contextTokens = %d, expected drop well below 75%%", s.contextTokens)
	}
	items := s.items
	lastItem := items[len(items)-1]
	if lastItem.Kind != proto.KindNotice || lastItem.Compact == nil || lastItem.Compact.PreTokens != 180000 || lastItem.Compact.Trigger != "auto" {
		s.mu.Unlock()
		t.Fatalf("expected compaction notice item, got %+v", lastItem)
	}

	// After compaction, crossing 75% again triggers a fresh calibrated warning.
	s.appendItemLocked(proto.Item{Role: "user", Kind: proto.KindText, Text: strings.Repeat("c", 500_000)})
	warn2, warned2 := s.maybeEmitContextWarningLocked(windowLookup)
	s.mu.Unlock()
	if !warned2 || !strings.Contains(warn2.Text, "90%") {
		t.Fatalf("expected fresh warning after compaction reset, got warned=%v item=%+v", warned2, warn2)
	}
}

func TestPreCompactStoreWindowCarryForwardAndNonFinitePercent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run", PreCompactSnapshotsFile)
	conv := "11111111-2222-4333-8444-555555555555"
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	var store PreCompactStore
	snap1 := store.Record(path, conv, newPreCompactReport("auto", nil, 180_000, 200_000, 30, 20, nil), now, nil)
	if snap1.contextUsagePercent != 90 || snap1.contextWindowSize != 200_000 || !snap1.isFirstCompaction {
		t.Fatalf("snap1 = %+v, want 90%% / 200000 / first=true", snap1)
	}

	// Second compaction omits context_window_size and context_usage_percent: must carry forward 200k AND derive 80%.
	snap2 := store.Record(path, conv, newPreCompactReport("manual", nil, 160_000, 0, 40, 25, nil), now.Add(time.Minute), nil)
	if snap2.contextWindowSize != 200_000 || snap2.contextUsagePercent != 80 || snap2.compactions != 2 || snap2.isFirstCompaction {
		t.Fatalf("snap2 = %+v, want 80%% / 200000 / compactions=2 / first=false", snap2)
	}

	// Non-finite explicit percent must not poison JSON persistence; falls back to derived percent.
	nan := math.NaN()
	snap3 := store.Record(path, conv, newPreCompactReport("auto", &nan, 100_000, 0, 50, 30, nil), now.Add(2*time.Minute), nil)
	if math.IsNaN(snap3.contextUsagePercent) || snap3.contextUsagePercent != 50 {
		t.Fatalf("snap3 = %+v, want derived 50%% on NaN input", snap3)
	}
	var reloaded PreCompactStore
	got, ok := reloaded.Get(path, conv)
	if !ok || got.compactions != 3 || got.contextUsagePercent != 50 || got.contextWindowSize != 200_000 {
		t.Fatalf("reloaded = (%+v, %v), want compactions=3 pct=50 win=200000", got, ok)
	}
}

func TestPreCompactStorePathSwitchIsolatesMemoryAndDisk(t *testing.T) {
	dir := t.TempDir()
	path1 := filepath.Join(dir, "node1", PreCompactSnapshotsFile)
	path2 := filepath.Join(dir, "node2", PreCompactSnapshotsFile)
	convA := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	convB := "11111111-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	// Pre-populate path2 with convA (tokens=50k) and convB.
	var seed PreCompactStore
	seed.Record(path2, convA, newPreCompactReport("auto", nil, 50_000, 200_000, 10, 5, nil), now, nil)
	seed.Record(path2, convB, newPreCompactReport("auto", nil, 70_000, 200_000, 12, 6, nil), now.Add(time.Second), nil)

	// Single store instance records convA on path1 (tokens=180k), then switches to path2.
	var store PreCompactStore
	store.Record(path1, convA, newPreCompactReport("auto", nil, 180_000, 200_000, 30, 20, nil), now.Add(time.Minute), nil)

	gotA, ok := store.Get(path2, convA)
	if !ok || gotA.contextTokens != 50_000 {
		t.Fatalf("path2 Get(convA) = (%+v, %v), want path2 record with 50000 tokens (not stale path1 180000)", gotA, ok)
	}

	// Switch to an empty path3: convA and convB must NOT leak into path3.
	path3 := filepath.Join(dir, "node3", PreCompactSnapshotsFile)
	if stale, ok := store.Get(path3, convA); ok {
		t.Fatalf("path3 leaked convA from earlier path: %+v", stale)
	}
	store.Record(path3, convB, newPreCompactReport("manual", nil, 90_000, 200_000, 15, 7, nil), now.Add(2*time.Minute), nil)
	var fresh3 PreCompactStore
	if _, leaked := fresh3.Get(path3, convA); leaked {
		t.Fatalf("path3 persisted leaked convA from earlier path")
	}
}

func TestPreCompactStoreRejectsInvalidConversationID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run", PreCompactSnapshotsFile)
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	var store PreCompactStore
	snap := store.Record(path, "not-a-uuid", newPreCompactReport("auto", nil, 100_000, 200_000, 10, 5, nil), now, nil)
	if snap.compactions != 0 || snap.conversationID != "" {
		t.Fatalf("invalid UUID Record returned %+v, want zero snapshot", snap)
	}
	store.mu.Lock()
	n := len(store.byConv)
	store.mu.Unlock()
	if n != 0 {
		t.Fatalf("invalid UUID polluted byConv with %d entries", n)
	}
	if store.setCalibration(path, "not-a-uuid", 1.25) {
		t.Fatal("setCalibration accepted invalid UUID")
	}
	validConv := "22222222-3333-4444-8555-666666666666"
	store.Record(path, validConv, newPreCompactReport("auto", nil, 100_000, 200_000, 10, 5, nil), now, nil)
	if store.setCalibration(path, validConv, 100.0) {
		t.Fatal("setCalibration accepted out-of-range ratio")
	}
	if !store.setCalibration(path, validConv, 1.25) {
		t.Fatal("setCalibration rejected valid ratio")
	}
}

func TestRapidPreCompactStoreOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		paths := []string{
			filepath.Join(dir, "p0", PreCompactSnapshotsFile),
			filepath.Join(dir, "p1", PreCompactSnapshotsFile),
		}
		convs := []string{
			"00000000-0000-4000-8000-000000000001",
			"00000000-0000-4000-8000-000000000002",
			"00000000-0000-4000-8000-000000000003",
			"not-a-uuid",
		}
		type modelRec struct {
			tokens      int
			window      int
			pct         float64
			compactions int
			first       bool
			ratio       float64
			observedAt  time.Time
		}
		models := []map[string]modelRec{{}, {}}
		var store PreCompactStore
		base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

		steps := rapid.IntRange(1, 30).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			pi := rapid.IntRange(0, 1).Draw(rt, "pathIdx")
			path := paths[pi]
			conv := rapid.SampledFrom(convs).Draw(rt, "conv")
			op := rapid.IntRange(0, 2).Draw(rt, "op")
			ts := base.Add(time.Duration(step) * time.Second)

			switch op {
			case 0: // Record
				tokens := rapid.IntRange(0, 250_000).Draw(rt, "tokens")
				win := rapid.SampledFrom([]int{0, 100_000, 200_000}).Draw(rt, "win")
				var pctPtr *float64
				switch rapid.IntRange(0, 2).Draw(rt, "pctMode") {
				case 1:
					v := float64(rapid.IntRange(0, 100).Draw(rt, "pct"))
					pctPtr = &v
				case 2:
					v := math.NaN()
					pctPtr = &v
				}
				got := store.Record(path, conv, newPreCompactReport("auto", pctPtr, tokens, win, 10, 5, nil), ts, nil)
				if !cursorUUID.MatchString(conv) {
					if got.compactions != 0 {
						rt.Fatalf("invalid conv %q returned compactions=%d", conv, got.compactions)
					}
					continue
				}
				prev := models[pi][conv]
				effWin := win
				if effWin <= 0 && prev.window > 0 {
					effWin = prev.window
				}
				var effPct float64
				if pctPtr != nil && !math.IsNaN(*pctPtr) && !math.IsInf(*pctPtr, 0) {
					effPct = *pctPtr
				} else if tokens > 0 && effWin > 0 {
					effPct = float64(tokens) * 100 / float64(effWin)
				}
				next := modelRec{
					tokens:      tokens,
					window:      effWin,
					pct:         effPct,
					compactions: prev.compactions + 1,
					first:       prev.compactions+1 == 1,
					ratio:       prev.ratio,
					observedAt:  ts,
				}
				models[pi][conv] = next
				if got.contextWindowSize != next.window || got.contextUsagePercent != next.pct || got.compactions != next.compactions || got.isFirstCompaction != next.first {
					rt.Fatalf("Record(%s) = %+v, want %+v", conv, got, next)
				}
			case 1: // setCalibration
				ratio := rapid.SampledFrom([]float64{0.1, 0.5, 1.25, 2.5, 5.0, math.NaN()}).Draw(rt, "ratio")
				store.setCalibration(path, conv, ratio)
				if cursorUUID.MatchString(conv) && ratio >= calibrationMinRatio && ratio <= calibrationMaxRatio && !math.IsNaN(ratio) && !math.IsInf(ratio, 0) {
					if rec, ok := models[pi][conv]; ok {
						rec.ratio = ratio
						models[pi][conv] = rec
					}
				}
			case 2: // Get + fresh disk reload check
				got, ok := store.Get(path, conv)
				want, wantOK := models[pi][conv]
				if ok != wantOK {
					rt.Fatalf("Get(p%d, %s) ok=%v, want %v", pi, conv, ok, wantOK)
				}
				if ok && (got.contextWindowSize != want.window || got.contextUsagePercent != want.pct || got.compactions != want.compactions || got.calibrationRatio != want.ratio) {
					rt.Fatalf("Get(p%d, %s) = %+v, want %+v", pi, conv, got, want)
				}
			}
		}

		// Verify fresh reload from disk for both paths matches model exactly.
		for pi, path := range paths {
			var fresh PreCompactStore
			keys := make([]string, 0, len(models[pi]))
			for k := range models[pi] {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, conv := range keys {
				want := models[pi][conv]
				got, ok := fresh.Get(path, conv)
				if !ok {
					rt.Fatalf("fresh reload missing p%d %s (want %+v)", pi, conv, want)
				}
				if got.contextWindowSize != want.window || got.contextUsagePercent != want.pct || got.compactions != want.compactions || got.calibrationRatio != want.ratio {
					rt.Fatalf("fresh reload p%d %s = %+v, want %+v", pi, conv, got, want)
				}
			}
			for _, conv := range convs {
				if _, exists := models[pi][conv]; !exists {
					if got, ok := fresh.Get(path, conv); ok {
						rt.Fatalf("fresh reload p%d unexpected %s = %+v", pi, conv, got)
					}
				}
			}
		}
	})
}
